package pipeline

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/transfer"
	"github.com/nuist-fy-lab/satellite-data/internal/earthcarearchive"
)

// Select in-place verification before a new EarthCARE task can claim a download.
func (r *Runtime) Enqueue(ctx context.Context, spec model.TaskSpec) (model.Task, bool, error) {
	if spec.SourceID == "earthcare" {
		dir, err := r.existingEarthCAREArchive(spec)
		if err != nil {
			return model.Task{}, false, err
		}
		if dir != "" {
			spec.RelativeDir = dir
			return r.store.EnqueueArchiveCheck(ctx, spec)
		}
	}
	return r.store.Enqueue(ctx, spec)
}

func (r *Runtime) existingEarthCAREArchive(spec model.TaskSpec) (string, error) {
	root, err := r.ArchiveRootFor(spec.SourceID)
	if err != nil {
		return "", err
	}
	if err := transfer.ValidateTaskPaths(spec.Name, spec.RelativeDir); err != nil {
		return "", err
	}
	for _, dir := range append([]string{spec.RelativeDir}, earthcarearchive.LegacyDayDirs(spec.RelativeDir, spec.Name)...) {
		_, err := os.Lstat(filepath.Join(root, dir, spec.Name))
		if err == nil {
			return dir, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return "", nil
}

// A publication can appear while a task waits in the queue or backs off.
func (r *Runtime) recheckEarthCAREClaim(ctx context.Context, task model.Task) (model.Task, error) {
	dir, err := r.existingEarthCAREArchive(task.TaskSpec)
	if err != nil || dir == "" {
		return task, err
	}
	return r.store.BeginEarthCAREArchiveCheck(ctx, task, dir)
}

func (r *Runtime) reconcileArchive(ctx context.Context, task model.Task) {
	result, err := r.checkArchive(ctx, task)
	if ctx.Err() != nil {
		return // Startup recovery will return the claim to the archive-check queue.
	}
	if err == nil {
		if err := r.store.CompleteArchiveCheck(ctx, task, result.Path, result.SHA256, result.Size, result.OfficialStatus); err != nil {
			slog.Warn("checkpoint reconciled archive", "task", task.ID, "error", err)
			_ = r.store.DeferArchiveCheck(ctx, task, err, time.Now().Add(time.Minute))
		} else {
			r.events.Notify(true)
		}
		return
	}
	var integrity *transfer.IntegrityError
	var due time.Time
	if !errors.As(err, &integrity) && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrPermission) {
		due = time.Now().Add(5 * time.Minute)
	}
	if err := r.store.DeferArchiveCheck(ctx, task, err, due); err != nil {
		slog.Warn("checkpoint archive check retry", "task", task.ID, "error", err)
	}
}

func (r *Runtime) checkArchive(ctx context.Context, task model.Task) (transfer.PromoteResult, error) {
	root, err := r.ArchiveRootFor(task.SourceID)
	if err != nil {
		return transfer.PromoteResult{}, err
	}
	if err := r.ValidateTask(task.TaskSpec); err != nil {
		return transfer.PromoteResult{}, &transfer.IntegrityError{Detail: err.Error()}
	}
	flow := r.flows[task.SourceID]
	return transfer.ReconcileArchive(ctx, task, root, transfer.ArchiveCheck{
		LookupSHA256: func(ctx context.Context, path string, mtimeNS int64) (string, error) {
			return r.access.EarthCAREArchiveSHA256(ctx, model.ArchiveProofQuery{
				Path: path, Size: task.Size, MtimeNS: mtimeNS, CollectionID: task.CollectionID,
				GranuleID: task.GranuleID, AssetID: task.AssetID, URL: task.URL,
			})
		},
		OnProgress: flow.addArchiveBytes,
	})
}

package pipeline

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/config"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/transfer"
)

func (r *Runtime) reconcileArchive(ctx context.Context, provider config.Provider, task model.Task) {
	result, err := r.checkArchive(ctx, provider, task)
	if ctx.Err() != nil {
		return // Startup recovery will return the claim to the archive-check queue.
	}
	if err == nil {
		if err := r.store.CompleteArchiveCheck(ctx, task, result.Path, result.SHA256, result.Size); err != nil {
			slog.Warn("checkpoint verified archive", "task", task.ID, "error", err)
			_ = r.store.DeferArchiveCheck(ctx, task, err, time.Now().Add(time.Minute))
		} else {
			r.events.Notify(true)
		}
		return
	}
	var integrity *transfer.IntegrityError
	var upstream *transfer.HTTPError
	var due time.Time
	if !errors.As(err, &integrity) && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrPermission) {
		due = time.Now().Add(5 * time.Minute)
		if errors.As(err, &upstream) {
			switch upstream.Status {
			case http.StatusNotFound, http.StatusGone:
				due = time.Time{}
			case http.StatusTooManyRequests, http.StatusServiceUnavailable:
				r.flows[provider.SourceID].cooldown(upstream.RetryAfter)
				due = time.Now().Add(max(5*time.Minute, upstream.RetryAfter))
			}
		}
	}
	if err := r.store.DeferArchiveCheck(ctx, task, err, due); err != nil {
		slog.Warn("checkpoint archive check retry", "task", task.ID, "error", err)
	}
}

func (r *Runtime) checkArchive(ctx context.Context, provider config.Provider, task model.Task) (transfer.PromoteResult, error) {
	root, err := r.ArchiveRootFor(task.SourceID)
	if err != nil {
		return transfer.PromoteResult{}, err
	}
	if err := r.ValidateTask(task.TaskSpec); err != nil {
		return transfer.PromoteResult{}, &transfer.IntegrityError{Detail: err.Error()}
	}
	route, err := r.access.Resolve(ctx, provider.SourceID, provider.AuthRef, min(provider.RequestTimeout, time.Minute))
	if err != nil {
		return transfer.PromoteResult{}, err
	}
	if err := r.flows[provider.SourceID].pace(ctx); err != nil {
		return transfer.PromoteResult{}, err
	}
	return route.Transfer.ReconcileArchive(ctx, task, root, route.Authorizer)
}

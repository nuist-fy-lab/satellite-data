package downloadcoord

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/downloader"
	"github.com/nuist-fy-lab/satellite-data/internal/era5daily"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

type OnDemandOrders interface {
	Process(context.Context, string) (copernicus.Process, error)
	Submit(context.Context, copernicus.Submission) (copernicus.Job, error)
	Job(context.Context, string, string) (copernicus.Job, error)
	Result(context.Context, string, string) (model.Asset, error)
}

func (c *Coordinator) advanceOnDemand(ctx context.Context, request state.DownloadRequest) error {
	source := request.SourceID
	if c.onDemand == nil {
		return errors.New("central Copernicus scheduling is unavailable")
	}
	base, err := c.store.OnDemandInputs(ctx, request.ID)
	if err != nil {
		return err
	}
	if era5daily.Enabled(base) {
		return c.advanceERA5Daily(ctx, request, base)
	}
	part, partErr := c.store.OnDemandOrderPart(ctx, request)
	if errors.Is(partErr, sql.ErrNoRows) {
		// Check the deployed transfer worker before creating an upstream job.
		providers, err := c.downloader.Providers(ctx)
		if err != nil {
			return err
		}
		ready := false
		for _, p := range providers {
			if p.SourceID == source && p.Enabled {
				ready = true
			}
		}
		if !ready {
			return fmt.Errorf("%s transfer worker is not enabled", source)
		}
		process, err := c.onDemand.Process(ctx, request.CollectionID)
		if err != nil {
			return err
		}
		submission, end, err := copernicus.PlanOrderPart(source, request.CollectionID, request.Cursor, request.End, base, process)
		if err != nil {
			return err
		}
		if err := c.store.PrepareOnDemandPart(ctx, request, submission, end); err != nil {
			return err
		}
		part, partErr = c.store.OnDemandOrderPart(ctx, request)
	}
	if partErr != nil {
		return partErr
	}
	task, err := c.onDemandTransfer(ctx, request, part)
	if err != nil || task.ID == 0 {
		return err
	}
	return c.store.AdvanceDownloadRequest(ctx, request.ID, part.End, 1, []state.DownloaderTaskRef{{ID: task.ID, Key: task.Key, Filename: task.Name}}, !part.End.Before(request.End))
}

func (c *Coordinator) onDemandTransfer(ctx context.Context, request state.DownloadRequest, part state.OnDemandPart) (downloader.Task, error) {
	source := request.SourceID
	if part.Stage == "submitting" && part.JobID == "" {
		return downloader.Task{}, copernicus.ErrSubmissionUncertain
	}
	if part.JobID == "" {
		// A durable pre-POST checkpoint prevents duplicate upstream submissions after a crash.
		if err := c.store.SetOnDemandPartStage(ctx, request.ID, "submitting", ""); err != nil {
			return downloader.Task{}, err
		}
		job, submitErr := c.onDemand.Submit(ctx, part.Submission)
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if job.ID != "" {
			if err := c.store.SetOnDemandPartStage(persistCtx, request.ID, "submitted", job.ID); err != nil {
				return downloader.Task{}, fmt.Errorf("%w: job checkpoint failed", copernicus.ErrSubmissionUncertain)
			}
			part.JobID, part.Stage = job.ID, "submitted"
		}
		if submitErr != nil {
			if !errors.Is(submitErr, copernicus.ErrSubmissionUncertain) && job.ID == "" {
				if err := c.store.SetOnDemandPartStage(persistCtx, request.ID, "pending", ""); err != nil {
					return downloader.Task{}, err
				}
			}
			return downloader.Task{}, submitErr
		}
		if job.ID == "" {
			return downloader.Task{}, copernicus.ErrSubmissionUncertain
		}
		return downloader.Task{}, c.store.DeferDownloadOrder(persistCtx, request.ID, 15*time.Second)
	}
	job, err := c.onDemand.Job(ctx, source, part.JobID)
	if err != nil {
		return downloader.Task{}, err
	}
	switch job.Status {
	case "successful":
		if part.Stage != "result_ready" {
			if err := c.store.SetOnDemandPartStage(ctx, request.ID, "result_ready", part.JobID); err != nil {
				return downloader.Task{}, err
			}
		}
	case "failed", "dismissed", "cancelled":
		return downloader.Task{}, c.store.FailDownloadOrder(ctx, request.ID, fmt.Errorf("%s job %s ended with status %s", source, part.JobID, job.Status))
	default:
		stage := "submitted"
		switch job.Status {
		case "accepted", "queued":
			stage = "upstream_queued"
		case "running":
			stage = "upstream_running"
		}
		if stage != part.Stage {
			if err := c.store.SetOnDemandPartStage(ctx, request.ID, stage, part.JobID); err != nil {
				return downloader.Task{}, err
			}
		}
		return downloader.Task{}, c.store.DeferDownloadOrder(ctx, request.ID, 15*time.Second)
	}
	return c.enqueueOnDemandResult(ctx, request, part)
}

func (c *Coordinator) enqueueOnDemandResult(ctx context.Context, request state.DownloadRequest, part state.OnDemandPart) (downloader.Task, error) {
	source := request.SourceID
	asset, err := c.onDemand.Result(ctx, source, part.JobID)
	if err != nil {
		return downloader.Task{}, err
	}
	_, product, err := c.store.ProductSource(ctx, request.CollectionID)
	if err != nil {
		return downloader.Task{}, err
	}
	relative := path.Join(archiveRelativeDir(source, product, part.Start), safeComponent(part.JobID))
	if part.ID > 0 && source == copernicus.ERA5 && string(part.Submission.Inputs["data_format"]) == `"grib"` {
		relative = path.Join(".cds-staging", safeComponent(part.JobID))
	}
	// The downloader receives a stable centre-resolved URL, never an expiring signed URL.
	access, _ := sourceaccess.ForRoute(source)
	task, _, err := c.downloader.Enqueue(ctx, downloader.TaskSpec{
		SourceID: source, CollectionID: request.CollectionID, GranuleID: source + ":" + part.JobID,
		AssetID: asset.ID, Name: asset.Name, AuthRef: access.DefaultCredentialKind(), URL: "https://" + copernicus.APIHost(source) + "/api/retrieve/v1/jobs/" + part.JobID + "/download",
		RelativeDir: relative, Size: asset.Size, ETag: asset.ETag, MediaType: asset.MediaType,
	})
	if err != nil {
		return downloader.Task{}, err
	}
	if err := c.store.RecordOnDemandResult(ctx, request.ID, task.ID, part.JobID, request.CollectionID, asset.ID, asset.Name, asset.Size, part); err != nil {
		return downloader.Task{}, fmt.Errorf("persist official job result: %w", err)
	}
	return task, nil
}

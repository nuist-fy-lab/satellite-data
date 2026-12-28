package downloadcoord

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/downloader"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
	"github.com/nuist-fy-lab/satellite-data/internal/worknotify"
)

const era5CDSPollInterval = 15 * time.Second

type era5BatchStep func(context.Context, *state.ERA5Batch) (time.Duration, error)

func (c *Coordinator) runERA5Batches(ctx context.Context) {
	for _, phase := range []struct {
		name    string
		workers int
		step    era5BatchStep
	}{
		{"gee", 8, c.fetchERA5BatchWithGEE},
		{"submit", 1, c.submitERA5Batch},
		{"cancel", 1, c.cancelERA5Batch},
		{"poll", 3, c.pollERA5Batch},
		{"result", state.ERA5TransferLimit, c.queueERA5Transfer},
		{"transfer", state.ERA5TransferLimit, c.pollERA5Transfer},
		{"archive", state.ERA5ArchiveLimit, c.archiveERA5Batch},
		{"cleanup", 1, c.cleanupERA5Batch},
	} {
		for range phase.workers {
			c.wg.Go(func() { c.era5BatchLoop(ctx, phase.name, phase.step) })
		}
	}
}

func (c *Coordinator) era5BatchLoop(ctx context.Context, phase string, step era5BatchStep) {
	timer := worknotify.NewWaiter(c.store.ERA5Work(phase))
	defer timer.Stop()
	for timer.Wait(ctx) {
		batch, ok, err := c.store.ClaimERA5Batch(ctx, phase)
		if err != nil && ctx.Err() == nil {
			slog.Warn("claim ERA5 batch", "phase", phase, "error", err)
		}
		if err != nil {
			timer.Reset(500 * time.Millisecond)
			continue
		}
		if !ok {
			timer.Idle(2 * time.Second)
			continue
		}
		delay, err := step(ctx, &batch)
		var pause time.Duration
		if err != nil {
			delay = discoveryRetryDelay(batch.Failures + 1)
			batch.Failures++
			batch.LastError = err.Error()
			var response *copernicus.HTTPError
			switch {
			case phase == "cancel":
				// Keep the original job bound until the upstream outcome is known.
			case errors.Is(err, copernicus.ErrSubmissionUncertain),
				errors.Is(err, copernicus.ErrInvalidRequest),
				errors.As(err, &response) && (response.Status == 400 || response.Status == 422):
				batch.Stage = "failed"
			case ctx.Err() != nil:
				return // Startup releases claims other than ambiguous submissions.
			}
			if phase == "submit" && errors.As(err, &response) && response.Status == 429 {
				pause = 30 * time.Second
			}
			slog.Warn("advance ERA5 batch", "order", batch.Order.ID, "batch", batch.ID, "phase", phase, "error", err)
		} else {
			batch.Failures, batch.LastError = 0, ""
		}
		// Persist accepted CDS job IDs even if shutdown interrupted the worker.
		for {
			persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			err = c.store.UpdateERA5Batch(persist, batch, delay)
			cancel()
			if errors.Is(err, state.ErrERA5Transition) {
				// A stale or malformed worker result must release its claim. Marking
				// the batch failed keeps the durable queue moving and preserves the
				// offending stage for inspection.
				batch.Stage = "failed"
				batch.Failures++
				batch.LastError = state.ErrERA5Transition.Error()
				if failErr := c.store.UpdateERA5Batch(context.WithoutCancel(ctx), batch, 0); failErr != nil {
					slog.Error("release invalid ERA5 worker claim", "phase", phase, "batch", batch.ID, "error", failErr)
				}
				slog.Error("invalid ERA5 worker result", "phase", phase, "batch", batch.ID, "stage", batch.Stage)
				break
			}
			if err == nil || errors.Is(err, sql.ErrNoRows) {
				break
			}
			slog.Error("persist ERA5 batch", "batch", batch.ID, "error", err)
			timer.Reset(time.Second)
			if !timer.Wait(ctx) {
				return
			}
		}
		timer.Reset(pause)
	}
}

func (c *Coordinator) fetchERA5BatchWithGEE(ctx context.Context, part *state.ERA5Batch) (time.Duration, error) {
	batch, err := era5BatchSelection(part.Order.CollectionID, part.OnDemandPart)
	if err != nil {
		return 0, err
	}
	hours, err := c.daily.MissingHours(ctx, &batch)
	if err != nil {
		return 0, err
	}
	if len(hours) == 0 {
		part.Stage = "done"
		return 0, nil
	}
	batch.Hours = hours
	source, ok := c.onDemand.(era5GEESource)
	if ok {
		missing, err := c.archiveERA5GEE(ctx, source, part.Order.ID, part.ID, batch)
		if err != nil {
			return 0, err
		}
		if len(missing) == 0 {
			part.Stage = "done"
			return 0, nil
		}
		batch.Hours = missing
	}
	part.Stage = "cds_wait"
	part.Submission.Inputs = era5CDSInputs(batch)
	return 0, nil
}

func (c *Coordinator) submitERA5Batch(ctx context.Context, part *state.ERA5Batch) (time.Duration, error) {
	if part.Stage == "submitting" {
		return 0, copernicus.ErrSubmissionUncertain
	}
	providers, err := c.downloader.Providers(ctx)
	if err != nil {
		return 0, err
	}
	if !slices.ContainsFunc(providers, func(p downloader.ProviderStatus) bool {
		return p.SourceID == copernicus.ERA5 && p.Enabled
	}) {
		return 0, errors.New("ERA5 CDS transfer worker is disabled")
	}
	// Upgrade unsubmitted legacy daily slices. Bound jobs keep their original format.
	original := part.Submission
	if string(part.Submission.Inputs["data_format"]) != `"grib"` {
		batch, err := era5BatchSelection(part.Order.CollectionID, part.OnDemandPart)
		if err != nil {
			return 0, err
		}
		part.Submission.Inputs = era5CDSInputs(batch)
	}
	end := part.End
	if _, normalized := part.Submission.Inputs["day"]; !normalized {
		process, err := c.onDemand.Process(ctx, part.Order.CollectionID)
		if err != nil {
			return 0, err
		}
		submission, next, err := copernicus.PlanERA5Archive(part.Order.CollectionID, part.Start, part.End, part.Submission.Inputs, process)
		if err != nil {
			return 0, err
		}
		end = next
		part.Submission = submission
	}
	// Repeated oversized requests can suspend a CDS account. Size this one first.
	planned := *part
	planned.End = end
	tooLarge, err := c.era5TooLarge(ctx, &planned)
	if err != nil {
		part.Submission = original
		return 0, err
	}
	if err := c.store.CheckpointERA5Submission(ctx, part, end); err != nil {
		part.Submission = original
		if errors.Is(err, state.ErrERA5AdmissionFull) {
			return 2 * time.Second, nil
		}
		return 0, err
	}
	if tooLarge && c.splittableERA5(part) {
		return time.Second, c.store.SplitOversizedERA5Batch(ctx, part)
	}
	job, err := c.onDemand.Submit(ctx, part.Submission)
	if job.ID != "" {
		part.Stage, part.JobID = "submitted", job.ID
		part.ERA5Timing = state.ERA5Timing{SubmittedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		observeCDSTimes(part, job)
		if job.Status == "successful" {
			part.Stage = "result_ready"
			return 0, nil
		}
		if job.Status == "running" {
			part.Stage = "upstream_running"
		}
		return era5CDSPollInterval, nil
	}
	var rejection *copernicus.HTTPError
	if errors.As(err, &rejection) && rejection.Status == 429 {
		// Rate limiting rejects the submission before it creates a job.
		part.Stage = "pending"
		return 0, err
	}
	if errors.As(err, &rejection) && rejection.RequestTooLarge {
		if !c.splittableERA5(part) {
			return 0, fmt.Errorf("%w: %v", copernicus.ErrInvalidRequest, err)
		}
		if splitErr := c.store.SplitRejectedERA5Batch(ctx, part); splitErr != nil {
			return 0, splitErr
		}
		return time.Second, nil
	}
	if err == nil {
		err = copernicus.ErrSubmissionUncertain
	}
	return 0, err
}

func (c *Coordinator) splittableERA5(part *state.ERA5Batch) bool {
	batch, err := era5BatchSelection(part.Order.CollectionID, part.OnDemandPart)
	return err == nil && (len(batch.Fields()) > 1 || part.Start.AddDate(0, 0, 1).Before(part.End))
}

// CDS also emits timezone-less UTC timestamps. Never infer a running time
// from completion when a short job skipped the running poll.
func cdsTime(raw string) string {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, raw); err == nil && !t.IsZero() {
			return t.UTC().Format(time.RFC3339Nano)
		}
	}
	return ""
}

func observeCDSTimes(part *state.ERA5Batch, job copernicus.Job) {
	if created := cdsTime(job.Created); created != "" {
		part.SubmittedAt = created
	}
	if started := cdsTime(job.Started); started != "" {
		part.RunningAt = started
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if job.Status == "running" && part.RunningAt == "" {
		part.RunningAt = now
	}
	if job.Status == "successful" && part.ReadyAt == "" {
		part.ReadyAt = cdsTime(job.Finished)
		if part.ReadyAt == "" {
			part.ReadyAt = now
		}
	}
}

func (c *Coordinator) cancelERA5Batch(ctx context.Context, part *state.ERA5Batch) (time.Duration, error) {
	source, ok := c.onDemand.(interface {
		CancelERA5Job(context.Context, string) (copernicus.Job, error)
	})
	if !ok || part.Order.SourceID != copernicus.ERA5 || part.JobID == "" {
		return 0, errors.New("cannot cancel unbound ERA5 job")
	}
	job, err := c.onDemand.Job(ctx, part.Order.SourceID, part.JobID)
	if err != nil {
		return 0, err
	}
	switch job.Status {
	case "accepted", "running", "queued":
		job, err = source.CancelERA5Job(ctx, part.JobID)
		if err != nil {
			return 0, err
		}
	}
	observeCDSTimes(part, job)
	switch job.Status {
	case "successful":
		part.Stage = "result_ready"
	case "failed", "rejected", "dismissed", "cancelled":
		for _, key := range []string{"year", "month", "day"} {
			delete(part.Submission.Inputs, key)
		}
		slog.Info("retired ERA5 CDS job", "batch", part.ID, "status", job.Status)
		part.JobID, part.Stage = "", "cds_wait"
		part.ERA5Timing = state.ERA5Timing{}
	default:
		return 0, fmt.Errorf("unconfirmed CDS cancellation: %q", job.Status)
	}
	return 0, nil
}

func (c *Coordinator) pollERA5Batch(ctx context.Context, part *state.ERA5Batch) (time.Duration, error) {
	job, err := c.onDemand.Job(ctx, part.Order.SourceID, part.JobID)
	if err != nil {
		return 0, err
	}
	observeCDSTimes(part, job)
	switch job.Status {
	case "successful":
		part.Stage = "result_ready"
		return 0, nil
	case "failed", "rejected", "dismissed", "cancelled":
		part.Stage = "failed"
		return 0, fmt.Errorf("CDS job %s ended with status %s", part.JobID, job.Status)
	case "accepted", "queued":
		part.Stage = "upstream_queued"
	case "running":
		part.Stage = "upstream_running"
	}
	return era5CDSPollInterval, nil
}

func (c *Coordinator) queueERA5Transfer(ctx context.Context, part *state.ERA5Batch) (time.Duration, error) {
	// The manifest is committed before advancing this stage. Reuse it after
	// a restart or a failed checkpoint, even if the signed result expired.
	_, err := c.store.ERA5ResultTask(ctx, part.Order.ID, part.JobID)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = c.enqueueOnDemandResult(ctx, part.Order, part.OnDemandPart)
	}
	if err == nil {
		part.Stage = "transfer_queued"
	}
	return 0, err
}

func (c *Coordinator) era5TransferTask(ctx context.Context, part *state.ERA5Batch) (downloader.Task, error) {
	id, err := c.store.ERA5ResultTask(ctx, part.Order.ID, part.JobID)
	if err != nil {
		return downloader.Task{}, err
	}
	task, err := c.downloader.Task(ctx, id)
	if err == nil {
		if !task.DownloadStartedAt.IsZero() {
			part.DownloadStartedAt = task.DownloadStartedAt.UTC().Format(time.RFC3339Nano)
		}
		if !task.DownloadFinishedAt.IsZero() {
			part.DownloadFinishedAt = task.DownloadFinishedAt.UTC().Format(time.RFC3339Nano)
		} else if task.State != "done" {
			part.DownloadFinishedAt = ""
		}
	}
	return task, err
}

func (c *Coordinator) pollERA5Transfer(ctx context.Context, part *state.ERA5Batch) (time.Duration, error) {
	task, err := c.era5TransferTask(ctx, part)
	if err != nil {
		return 0, err
	}
	switch task.State {
	case "done":
		part.Stage = "archiving"
		return 0, nil
	case "failed", "cancelled", "canceled":
		part.Stage = "failed"
		return 0, fmt.Errorf("CDS download %d ended with status %s", task.ID, task.State)
	case "downloading":
		part.Stage = "downloading"
	case "verifying", "verify_wait", "promoting":
		part.Stage = "verifying"
	case "waiting_auth":
		part.Stage = "waiting_auth"
	default:
		part.Stage = "transfer_queued"
	}
	return 5 * time.Second, nil
}

func (c *Coordinator) archiveERA5Batch(ctx context.Context, part *state.ERA5Batch) (time.Duration, error) {
	task, err := c.era5TransferTask(ctx, part)
	if err != nil {
		return 0, err
	}
	if task.State != "done" || task.SourceID != part.Order.SourceID ||
		task.GranuleID != part.Order.SourceID+":"+part.JobID || !filepath.IsAbs(task.ArchivePath) {
		return 0, fmt.Errorf("%w: CDS result does not identify the correct archived file", copernicus.ErrInvalidRequest)
	}
	batch, err := era5BatchSelection(part.Order.CollectionID, part.OnDemandPart)
	if err != nil {
		return 0, err
	}
	if _, err := c.daily.MergeCDS(ctx, batch, task.ArchivePath); err != nil {
		if ctx.Err() == nil && part.Failures >= 4 {
			part.Stage = "failed"
		}
		return 0, err
	}
	part.ArchivedAt = time.Now().UTC().Format(time.RFC3339Nano)
	part.Stage = "done"
	if batch.GRIB {
		part.Stage = "cleanup"
	}
	return 0, nil
}

// Cleanup is a separate durable stage so a restart never has to decode a
// deleted file. Restrict removal to this job's private staging directory.
func (c *Coordinator) cleanupERA5Batch(ctx context.Context, part *state.ERA5Batch) (time.Duration, error) {
	task, err := c.era5TransferTask(ctx, part)
	if err != nil {
		return 0, err
	}
	if part.ArchivedAt == "" || part.Order.SourceID != copernicus.ERA5 || !copernicus.ValidJobID(part.JobID) ||
		string(part.Submission.Inputs["data_format"]) != `"grib"` || task.State != "done" || task.SourceID != copernicus.ERA5 ||
		task.GranuleID != "era5:"+part.JobID || !filepath.IsLocal(task.Name) || filepath.Base(task.Name) != task.Name || task.Name == "." {
		return 0, errors.New("invalid ERA5 cleanup identity")
	}
	dir := filepath.Join(".cds-staging", part.JobID)
	name := filepath.Join(dir, task.Name)
	if task.ArchivePath != filepath.Join(c.daily.Root, name) {
		return 0, errors.New("unexpected ERA5 staging path")
	}
	root, err := os.OpenRoot(c.daily.Root)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	if err = root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	_ = root.Remove(dir)
	part.Stage = "done"
	return 0, nil
}

package downloadcoord

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/downloader"
	"github.com/nuist-fy-lab/satellite-data/internal/era5daily"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

type era5GEESource interface {
	FetchDailyERA5(context.Context, era5daily.Batch, string, *era5daily.GEEProgress) (map[int]string, error)
}

func (c *Coordinator) advanceERA5Daily(ctx context.Context, request state.DownloadRequest, inputs map[string]json.RawMessage) error {
	if c.daily == nil {
		return errors.New("the daily ERA5 archive is unavailable")
	}
	part, err := c.store.OnDemandOrderPart(ctx, request)
	if err == nil {
		if part.JobID == "" && part.Stage != "submitting" {
			ready, err := c.store.ERA5DailyCDSSlot(ctx, request)
			if err != nil {
				return err
			}
			if !ready {
				if request.CollectionID == era5daily.SingleCollection && (part.Stage == "pending" || part.Stage == "awaiting_cds") {
					return c.retryERA5GEEWhileWaiting(ctx, request, part)
				}
				return c.store.DeferDownloadOrder(ctx, request.ID, 15*time.Second)
			}
		}
		return c.mergeERA5CDSPart(ctx, request, part)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	selection, err := era5daily.Parse(request.CollectionID, inputs)
	if err != nil {
		return fmt.Errorf("%w: %v", copernicus.ErrInvalidRequest, err)
	}
	nextMonth := time.Date(request.Cursor.Year(), request.Cursor.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	if nextMonth.After(request.End) {
		nextMonth = request.End
	}
	batch, err := c.daily.Plan(ctx, request.Cursor, nextMonth, selection)
	if err != nil {
		return err
	}
	start, err := time.Parse(time.DateOnly, batch.Start)
	if err != nil || start.Before(request.Cursor) || start.After(nextMonth) {
		return errors.New("daily archive returned an invalid cursor")
	}
	if start.After(request.Cursor) {
		files := int(start.Sub(request.Cursor)/(24*time.Hour)) * len(selection.Variables)
		return c.store.AdvanceERA5DailyOrder(ctx, request, start, files)
	}
	end, err := time.Parse(time.DateOnly, batch.End)
	if err != nil || !end.After(start) || end.After(nextMonth) || len(batch.Hours) == 0 || len(batch.Levels) == 0 {
		return errors.New("daily archive returned an invalid download batch")
	}
	gee, canUseGEE := c.onDemand.(era5GEESource)
	if canUseGEE && batch.Variable.Band != "" && !slices.ContainsFunc(batch.Levels, func(level int) bool {
		return level != 0 && level != 500 && level != 850
	}) {
		// GEE returns one raster per hour. Publish a day before going to the next
		// date, and submit only its missing hours if an upstream request fails.
		end = start.AddDate(0, 0, 1)
		batch.End = end.Format(time.DateOnly)
		missing, err := c.archiveERA5GEE(ctx, gee, request.ID, batch)
		if err != nil {
			return err
		}
		if len(missing) == 0 {
			return c.store.DeferDownloadOrder(ctx, request.ID, 0)
		}
		batch.Hours = missing
	}
	return c.prepareERA5CDSPart(ctx, request, batch, end)
}

func (c *Coordinator) retryERA5GEEWhileWaiting(ctx context.Context, request state.DownloadRequest, part state.OnDemandPart) error {
	gee, ok := c.onDemand.(era5GEESource)
	if !ok {
		return c.store.DeferDownloadOrder(ctx, request.ID, 15*time.Second)
	}
	selection, err := era5daily.Parse(request.CollectionID, part.Submission.Inputs)
	if err != nil {
		return err
	}
	if len(selection.Variables) != 1 || selection.Variables[0].Band == "" || !part.Start.AddDate(0, 0, 1).Equal(part.End) {
		return c.store.DeferDownloadOrder(ctx, request.ID, 15*time.Second)
	}
	batch, err := c.daily.Plan(ctx, part.Start, part.End, selection)
	if err != nil {
		return err
	}
	var missing []int
	switch batch.Start {
	case part.End.Format(time.DateOnly):
	case part.Start.Format(time.DateOnly):
		if batch.End != part.End.Format(time.DateOnly) || len(batch.Hours) == 0 || len(batch.Levels) != 1 {
			return errors.New("invalid ERA5 GEE retry batch")
		}
		missing, err = c.archiveERA5GEE(ctx, gee, request.ID, batch)
		if err != nil {
			return err
		}
	default:
		return errors.New("invalid ERA5 GEE retry date")
	}
	if len(missing) == 0 {
		if err := c.store.CompleteERA5DailyPart(ctx, request, ""); err != nil {
			return err
		}
		return c.store.DeferDownloadOrder(ctx, request.ID, 0)
	}
	part.Submission.Inputs["time"] = era5CDSHours(missing)
	if err := c.store.RecordERA5DailyGEERetry(ctx, request, part.Submission.Inputs); err != nil {
		return err
	}
	return c.store.DeferDownloadOrder(ctx, request.ID, time.Minute)
}

func (c *Coordinator) archiveERA5GEE(ctx context.Context, source era5GEESource, id int64, batch era5daily.Batch) ([]int, error) {
	staging, err := os.MkdirTemp(c.daily.Root, ".gee-era5-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(staging)
	fetchCtx, cancel := context.WithTimeout(ctx, 14*time.Minute)
	defer cancel()
	progress, finish := c.daily.StartGEE(id, batch)
	defer finish()
	result, fetchErr := source.FetchDailyERA5(fetchCtx, batch, staging, progress)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if len(result) > 0 {
		progress.Archive()
		if _, err := c.daily.MergeGEE(ctx, batch, result); err != nil {
			return nil, err
		}
	}
	var missing []int
	for _, hour := range batch.Hours {
		if _, found := result[hour]; !found {
			missing = append(missing, hour)
		}
	}
	if len(missing) > 0 {
		slog.Info("ERA5 daily GEE fallback to CDS", "request", id, "day", batch.Start, "variable", batch.Variable.ID, "hours", len(missing), "error", fetchErr)
	}
	return missing, nil
}

func (c *Coordinator) prepareERA5CDSPart(ctx context.Context, request state.DownloadRequest, batch era5daily.Batch, end time.Time) error {
	providers, err := c.downloader.Providers(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(providers, func(p downloader.ProviderStatus) bool { return p.SourceID == copernicus.ERA5 && p.Enabled }) {
		return errors.New("ERA5 CDS transfer worker is disabled")
	}
	inputs := map[string]json.RawMessage{
		"data_format":     json.RawMessage(`"netcdf"`),
		"download_format": json.RawMessage(`"unarchived"`),
		"product_type":    json.RawMessage(`["reanalysis"]`),
	}
	inputs["variable"], _ = json.Marshal([]string{batch.Variable.ID})
	inputs["area"], _ = json.Marshal(era5daily.Area)
	inputs["time"] = era5CDSHours(batch.Hours)
	if batch.Variable.Pressure {
		levels := make([]string, len(batch.Levels))
		for i, level := range batch.Levels {
			levels[i] = strconv.Itoa(level)
		}
		inputs["pressure_level"], _ = json.Marshal(levels)
	}
	process, err := c.onDemand.Process(ctx, request.CollectionID)
	if err != nil {
		return err
	}
	submit, next, err := copernicus.PlanOrderPart(copernicus.ERA5, request.CollectionID, request.Cursor, end, inputs, process)
	if err != nil {
		return err
	}
	if err := c.store.PrepareOnDemandPart(ctx, request, submit, next); err != nil {
		return err
	}
	return c.store.DeferDownloadOrder(ctx, request.ID, 0)
}

func era5CDSHours(hours []int) json.RawMessage {
	values := make([]string, len(hours))
	for i, hour := range hours {
		values[i] = fmt.Sprintf("%02d:00", hour)
	}
	raw, _ := json.Marshal(values)
	return raw
}

func (c *Coordinator) mergeERA5CDSPart(ctx context.Context, request state.DownloadRequest, part state.OnDemandPart) error {
	id, err := c.store.ERA5ResultTask(ctx, request.ID, part.JobID)
	if errors.Is(err, sql.ErrNoRows) {
		submitted, err := c.onDemandTransfer(ctx, request, part)
		if err != nil || submitted.ID == 0 {
			return err
		}
		id = submitted.ID
	} else if err != nil {
		return err
	}
	task, err := c.downloader.Task(ctx, id)
	if err != nil {
		return err
	}
	switch task.State {
	case "done":
	case "failed":
		return c.store.FailDownloadOrder(ctx, request.ID, fmt.Errorf("CDS download %d failed", id))
	default:
		stage := "transfer_queued"
		switch task.State {
		case "downloading":
			stage = "downloading"
		case "verifying", "verify_wait", "promoting":
			stage = "verifying"
		case "waiting_auth":
			stage = "waiting_auth"
		}
		if stage != part.Stage {
			if err := c.store.SetOnDemandPartStage(ctx, request.ID, stage, part.JobID); err != nil {
				return err
			}
		}
		return c.store.DeferDownloadOrder(ctx, request.ID, 10*time.Second)
	}
	if task.SourceID != request.SourceID || task.GranuleID != request.SourceID+":"+part.JobID || !filepath.IsAbs(task.ArchivePath) {
		return errors.New("CDS result does not identify the correct archived file")
	}
	selection, err := era5daily.Parse(request.CollectionID, part.Submission.Inputs)
	if err != nil || len(selection.Variables) != 1 {
		return errors.New("invalid persisted ERA5 daily CDS selection")
	}
	batch := era5daily.Batch{Start: part.Start.Format(time.DateOnly), End: part.End.Format(time.DateOnly),
		Variable: selection.Variables[0], Hours: selection.Hours, Levels: selection.Levels}
	if part.Stage != "archiving" {
		if err := c.store.SetOnDemandPartStage(ctx, request.ID, "archiving", part.JobID); err != nil {
			return err
		}
	}
	if _, err := c.daily.MergeCDS(ctx, batch, task.ArchivePath); err != nil {
		return err
	}
	if err := c.store.CompleteERA5DailyPart(ctx, request, part.JobID); err != nil {
		return err
	}
	return c.store.DeferDownloadOrder(ctx, request.ID, 0)
}

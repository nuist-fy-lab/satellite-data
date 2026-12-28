package downloadcoord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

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
	selection, err := era5daily.Parse(request.CollectionID, inputs)
	if err != nil {
		return fmt.Errorf("%w: %v", copernicus.ErrInvalidRequest, err)
	}
	plan, err := c.store.ERA5Plan(ctx, request)
	if err != nil {
		return err
	}
	if _, ok := c.onDemand.(era5GEESource); !ok {
		for i := range selection.Variables {
			selection.Variables[i].Band = ""
		}
		plan.GEEThrough = request.End
	}
	cds, gee := plan.CDSThrough, plan.GEEThrough
	delay := 2 * time.Second
	var planErr error
	for _, lane := range []struct {
		provider  string
		cursor    *time.Time
		available bool
	}{
		{"gee", &gee, plan.GEEActive < state.ERA5GEEBatchLimit},
		{"cds", &cds, plan.CDSAvailable && !plan.CDSWaiting},
	} {
		if !lane.available || !lane.cursor.Before(request.End) {
			continue
		}
		next, reserved, err := c.planERA5Lane(ctx, request, *lane.cursor, selection, plan.Parts, lane.provider)
		if err != nil {
			planErr = errors.Join(planErr, err)
			continue
		}
		if reserved || next.After(*lane.cursor) {
			delay = 0
		}
		*lane.cursor = next
	}
	if err := c.store.AdvanceERA5Plan(ctx, request, cds, gee, len(selection.Variables), delay); err != nil {
		return err
	}
	if planErr != nil {
		slog.Warn("plan ERA5 archive batches", "order", request.ID, "error", planErr)
	}
	return nil
}

func (c *Coordinator) planERA5Lane(ctx context.Context, request state.DownloadRequest, start time.Time, selection era5daily.Selection, parts []state.ERA5Batch, provider string) (time.Time, bool, error) {
	end := time.Date(start.Year(), start.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	if request.End.Before(end) {
		end = request.End
	}
	until, fieldLimit := end, 0
	if provider == "cds" {
		until = request.End
		var err error
		if fieldLimit, err = c.era5FieldLimit(ctx, request.CollectionID, selection, start); err != nil {
			return start, false, err
		}
	}
	overlapping, err := c.store.ERA5OverlappingBatches(ctx, request, start, until)
	if err != nil {
		return start, false, err
	}
	var reserved []era5daily.ReservedBatch
	for _, group := range []struct {
		batches  []state.ERA5Batch
		external bool
	}{{parts, false}, {overlapping, true}} {
		for _, part := range group.batches {
			if !part.End.After(start) || !part.Start.Before(until) {
				continue
			}
			batch, err := era5BatchSelection(request.CollectionID, part.OnDemandPart)
			if err != nil {
				return start, false, err
			}
			for _, v := range batch.Fields() {
				reserved = append(reserved, era5daily.ReservedBatch{
					Start: batch.Start, End: batch.End, Variable: v.ID, Hours: batch.Hours, Levels: batch.Levels, External: group.external,
				})
			}
		}
	}
	batch, err := c.daily.Plan(ctx, start, end, until, selection, reserved, provider, fieldLimit)
	if err != nil {
		return start, false, err
	}
	first, err := time.Parse(time.DateOnly, batch.Start)
	if err != nil || first.Before(start) || first.After(end) {
		return start, false, errors.New("daily archive returned an invalid planning date")
	}
	through := first
	if batch.Through != "" {
		through, err = time.Parse(time.DateOnly, batch.Through)
		if err != nil || through.Before(start) || through.After(first) {
			return start, false, errors.New("daily archive returned an invalid coverage date")
		}
	}
	if first.Equal(end) {
		return through, false, nil
	}
	last, err := time.Parse(time.DateOnly, batch.End)
	if err != nil || !last.After(first) || last.After(until) || len(batch.Hours) == 0 || len(batch.Levels) == 0 {
		return start, false, errors.New("daily archive returned an invalid download batch")
	}
	inputs := era5CDSInputs(batch)
	stage := "gee_pending"
	if provider == "cds" {
		stage = "pending"
		last, err = copernicus.ERA5ArchivePartEnd(request.CollectionID, first, last, inputs)
		if err != nil {
			return start, false, err
		}
	}
	admitted, err := c.store.ReserveERA5Batch(ctx, request, state.OnDemandPart{
		Start: first, End: last, Stage: stage,
		Submission: copernicus.Submission{CollectionID: request.CollectionID, Inputs: inputs},
	})
	return through, admitted, err
}

func era5BatchSelection(collection string, part state.OnDemandPart) (era5daily.Batch, error) {
	selection, err := era5daily.Parse(collection, part.Submission.Inputs)
	grib := string(part.Submission.Inputs["data_format"]) == `"grib"`
	if err != nil || len(selection.Variables) == 0 || (len(selection.Variables) > 1 && (!grib || strings.HasPrefix(part.Stage, "gee_"))) {
		return era5daily.Batch{}, fmt.Errorf("%w: invalid persisted ERA5 batch", copernicus.ErrInvalidRequest)
	}
	return era5daily.Batch{Start: part.Start.Format(time.DateOnly), End: part.End.Format(time.DateOnly),
		GRIB: grib, Variables: selection.Variables, Variable: selection.Variables[0], Hours: selection.Hours, Levels: selection.Levels}, nil
}

func (c *Coordinator) archiveERA5GEE(ctx context.Context, source era5GEESource, orderID, batchID int64, batch era5daily.Batch) ([]int, error) {
	progress, finish := c.daily.StartGEE(orderID, batchID, batch)
	defer finish()
	staging, err := os.MkdirTemp(c.daily.Root, ".gee-era5-")
	if err != nil {
		progress.RecordFailure(era5daily.GEEFailure{Reason: "staging_directory", Outcome: "batch_retry"})
		return nil, err
	}
	defer os.RemoveAll(staging)
	fetchCtx, cancel := context.WithTimeout(ctx, 14*time.Minute)
	defer cancel()
	result, fetchErr := source.FetchDailyERA5(fetchCtx, batch, staging, progress)
	if ctx.Err() != nil {
		progress.RecordFailure(era5daily.GEEFailure{Reason: "interrupted", Outcome: "batch_retry"})
		return nil, ctx.Err()
	}
	if len(result) > 0 {
		progress.Archive()
		if _, err := c.daily.MergeGEE(ctx, batch, result); err != nil {
			progress.RecordFailure(era5daily.GEEFailure{Reason: "archive_merge", Outcome: "batch_retry"})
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
		reason := "missing_hours"
		if fetchErr != nil {
			reason = "fetch_error"
		}
		if errors.Is(fetchCtx.Err(), context.DeadlineExceeded) {
			reason = "batch_timeout"
		}
		progress.RecordFailure(era5daily.GEEFailure{Reason: reason, Hours: missing, Outcome: "cds_fallback"})
		slog.Warn("ERA5 daily GEE fallback to CDS", "request", orderID, "batch", batchID, "day", batch.Start, "variable", batch.Variable.ID, "hours", missing, "reason", reason)
	}
	return missing, nil
}

func era5CDSInputs(batch era5daily.Batch) map[string]json.RawMessage {
	inputs := map[string]json.RawMessage{
		"data_format":     json.RawMessage(`"grib"`),
		"download_format": json.RawMessage(`"unarchived"`),
		"product_type":    json.RawMessage(`["reanalysis"]`),
	}
	var ids []string
	for _, v := range batch.Fields() {
		ids = append(ids, v.ID)
	}
	inputs["variable"], _ = json.Marshal(ids)
	inputs["area"], _ = json.Marshal(era5daily.Area)
	inputs["time"] = era5CDSHours(batch.Hours)
	if batch.Variable.Pressure {
		levels := make([]string, len(batch.Levels))
		for i, level := range batch.Levels {
			levels[i] = strconv.Itoa(level)
		}
		inputs["pressure_level"], _ = json.Marshal(levels)
	}
	return inputs
}

func era5CDSHours(hours []int) json.RawMessage {
	values := make([]string, len(hours))
	for i, hour := range hours {
		values[i] = fmt.Sprintf("%02d:00", hour)
	}
	raw, _ := json.Marshal(values)
	return raw
}

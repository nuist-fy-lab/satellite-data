package downloadcoord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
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
	if plan.Through.Equal(request.End) || plan.Active >= state.ERA5BatchLimit {
		return c.store.AdvanceERA5Plan(ctx, request, plan.Through, len(selection.Variables), 2*time.Second)
	}
	start := plan.Through
	end := time.Date(start.Year(), start.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	if request.End.Before(end) {
		end = request.End
	}
	var reserved []era5daily.ReservedBatch
	for _, part := range plan.Parts {
		if !part.End.After(start) || !part.Start.Before(end) {
			continue
		}
		batch, err := era5BatchSelection(request.CollectionID, part.OnDemandPart)
		if err != nil {
			return err
		}
		reserved = append(reserved, era5daily.ReservedBatch{
			Start: batch.Start, End: batch.End, Variable: batch.Variable.ID, Hours: batch.Hours, Levels: batch.Levels,
		})
	}
	batch, err := c.daily.Plan(ctx, start, end, selection, reserved)
	if err != nil {
		return err
	}
	first, err := time.Parse(time.DateOnly, batch.Start)
	if err != nil || first.Before(start) || first.After(end) {
		return errors.New("daily archive returned an invalid planning date")
	}
	if first.After(start) {
		return c.store.AdvanceERA5Plan(ctx, request, first, len(selection.Variables), 0)
	}
	last, err := time.Parse(time.DateOnly, batch.End)
	if err != nil || !last.After(first) || last.After(end) || len(batch.Hours) == 0 || len(batch.Levels) == 0 {
		return errors.New("daily archive returned an invalid download batch")
	}
	stage := "pending"
	if _, ok := c.onDemand.(era5GEESource); ok && batch.Variable.Band != "" &&
		!slices.ContainsFunc(batch.Levels, func(level int) bool { return level != 0 && level != 500 && level != 850 }) {
		stage, last = "gee_pending", first.AddDate(0, 0, 1)
	}
	submission := copernicus.Submission{CollectionID: request.CollectionID, Inputs: era5CDSInputs(batch)}
	if stage == "pending" {
		process, err := c.onDemand.Process(ctx, request.CollectionID)
		if err != nil {
			return err
		}
		submission, last, err = copernicus.PlanOrderPart(copernicus.ERA5, request.CollectionID, first, last, submission.Inputs, process)
		if err != nil {
			return err
		}
	}
	reservedPart, err := c.store.ReserveERA5Batch(ctx, request, state.OnDemandPart{
		Start: first, End: last, Stage: stage, Submission: submission,
	})
	if err != nil {
		return err
	}
	var delay time.Duration
	if !reservedPart {
		delay = 2 * time.Second
	}
	// Replan this date: other variables or a different combination of
	// missing levels may still need a batch.
	return c.store.AdvanceERA5Plan(ctx, request, first, len(selection.Variables), delay)
}

func era5BatchSelection(collection string, part state.OnDemandPart) (era5daily.Batch, error) {
	selection, err := era5daily.Parse(collection, part.Submission.Inputs)
	if err != nil || len(selection.Variables) != 1 {
		return era5daily.Batch{}, fmt.Errorf("%w: invalid persisted ERA5 batch", copernicus.ErrInvalidRequest)
	}
	return era5daily.Batch{Start: part.Start.Format(time.DateOnly), End: part.End.Format(time.DateOnly),
		Variable: selection.Variables[0], Hours: selection.Hours, Levels: selection.Levels}, nil
}

func (c *Coordinator) archiveERA5GEE(ctx context.Context, source era5GEESource, orderID, batchID int64, batch era5daily.Batch) ([]int, error) {
	staging, err := os.MkdirTemp(c.daily.Root, ".gee-era5-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(staging)
	fetchCtx, cancel := context.WithTimeout(ctx, 14*time.Minute)
	defer cancel()
	progress, finish := c.daily.StartGEE(orderID, batchID, batch)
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
		slog.Info("ERA5 daily GEE fallback to CDS", "request", orderID, "batch", batchID, "day", batch.Start, "variable", batch.Variable.ID, "hours", len(missing), "error", fetchErr)
	}
	return missing, nil
}

func era5CDSInputs(batch era5daily.Batch) map[string]json.RawMessage {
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

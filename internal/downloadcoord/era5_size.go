package downloadcoord

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/era5daily"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

type era5Estimator interface {
	EstimateERA5(context.Context, copernicus.Submission) (copernicus.Estimate, error)
}

type era5SizeCache struct {
	mu     sync.Mutex
	limits map[string]era5OfficialLimit
}

type era5OfficialLimit struct {
	fields int
	until  time.Time
}

// era5FieldLimit is the largest request to plan: the largest size CDS has
// accepted, or more where the official estimate allows it and CDS has not
// contradicted that estimate. A rejected size is not planned again.
func (c *Coordinator) era5FieldLimit(ctx context.Context, collection string, selection era5daily.Selection, month time.Time) (int, error) {
	sizes, err := c.store.ERA5RequestSizes(ctx, collection)
	if err != nil {
		return 0, err
	}
	limit := max(sizes.Accepted, era5daily.AcceptedFields)
	official := c.officialERA5Limit(ctx, collection, selection, month)
	if sizes.Rejected == 0 || official < sizes.Rejected {
		limit = max(limit, official)
	}
	if sizes.Rejected > 0 {
		limit = min(limit, sizes.Rejected-1)
	}
	return max(1, min(limit, copernicus.ERA5FieldLimit)), nil
}

// officialERA5Limit converts the data store's cost scale to fields with one
// variable-month. Zero means no estimate is available.
func (c *Coordinator) officialERA5Limit(ctx context.Context, collection string, selection era5daily.Selection, month time.Time) int {
	estimator, ok := c.onDemand.(era5Estimator)
	if !ok || len(selection.Variables) == 0 {
		return 0
	}
	c.sizes.mu.Lock()
	defer c.sizes.mu.Unlock()
	if known, ok := c.sizes.limits[collection]; ok && time.Now().Before(known.until) {
		return known.fields
	}
	fields, keep := 0, 10*time.Minute
	start := time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 1, 0)
	inputs := era5CDSInputs(era5daily.Batch{Variable: selection.Variables[0], Hours: selection.Hours, Levels: selection.Levels})
	process, err := c.onDemand.Process(ctx, collection)
	if err == nil {
		var submission copernicus.Submission
		if submission, _, err = copernicus.PlanERA5Archive(collection, start, end, inputs, process); err == nil {
			var estimate copernicus.Estimate
			if estimate, err = estimator.EstimateERA5(ctx, submission); err == nil {
				sample := int(end.Sub(start)/(24*time.Hour)) * len(selection.Hours) * len(selection.Levels)
				fields, keep = int(estimate.Limit/estimate.Cost*float64(sample)), time.Hour
			}
		}
	}
	if err != nil {
		slog.Warn("estimate ERA5 CDS request size", "collection", collection, "error", err)
	}
	if c.sizes.limits == nil {
		c.sizes.limits = make(map[string]era5OfficialLimit)
	}
	c.sizes.limits[collection] = era5OfficialLimit{fields, time.Now().Add(keep)}
	return fields
}

// era5TooLarge finds an oversized request before CDS has to reject it. Sizes
// CDS has already accepted need no estimate.
func (c *Coordinator) era5TooLarge(ctx context.Context, part *state.ERA5Batch) (bool, error) {
	sizes, err := c.store.ERA5RequestSizes(ctx, part.Order.CollectionID)
	if err != nil {
		return false, err
	}
	fields := part.Fields()
	if sizes.Rejected > 0 && fields >= sizes.Rejected {
		return true, nil
	}
	estimator, ok := c.onDemand.(era5Estimator)
	if !ok || fields <= max(sizes.Accepted, era5daily.AcceptedFields) {
		return false, nil
	}
	estimate, err := estimator.EstimateERA5(ctx, part.Submission)
	if err != nil {
		slog.Warn("estimate ERA5 CDS request size", "batch", part.ID, "error", err)
		return false, nil
	}
	return estimate.Cost > estimate.Limit, nil
}

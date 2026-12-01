package provider

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

const MaxInteractiveSearchWindow = 7 * 24 * time.Hour

// CMRGranuleSize converts the CMR JSON granule_size field to bytes.
func CMRGranuleSize(value string) int64 {
	const mib = 1024 * 1024
	size, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil || math.IsNaN(size) || size <= 0 || size >= float64(math.MaxInt64)/mib {
		return 0
	}
	return int64(math.Round(size * mib))
}

func ValidateQuery(q model.Query) error {
	if strings.TrimSpace(q.CollectionID) == "" {
		return fmt.Errorf("collection id is required")
	}
	if q.Start.IsZero() || q.End.IsZero() {
		return fmt.Errorf("start and end are required")
	}
	if !q.End.After(q.Start) {
		return fmt.Errorf("end must be after start")
	}
	if q.End.Sub(q.Start) > MaxInteractiveSearchWindow {
		return fmt.Errorf("interactive search window exceeds %s; use a backfill job for larger ranges", MaxInteractiveSearchWindow)
	}
	return nil
}

func ProductMetadata(product string) (instrument, level string) {
	parts := strings.Split(product, "-")
	if len(parts) > 0 {
		instrument = parts[0]
	}
	for _, part := range parts {
		upper := strings.ToUpper(part)
		if strings.HasPrefix(upper, "L") && processingLevel.MatchString(part) {
			level = part
			break
		}
	}
	return instrument, level
}

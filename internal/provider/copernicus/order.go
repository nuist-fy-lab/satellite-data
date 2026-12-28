package copernicus

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/era5daily"
)

// Only CAMS uses a local uncompressed grid-volume target.
const camsTargetBatchBytes int64 = 2 << 30

type orderSelection struct {
	variables, pressure, model, times, types []string
	area                                     []float64
}

func ValidateOrder(source, collection string, start, end time.Time, inputs map[string]json.RawMessage) error {
	if _, daily := inputs[era5daily.Mode]; daily {
		if !era5daily.Enabled(inputs) || source != ERA5 {
			return fmt.Errorf("%w: invalid daily archive mode", ErrInvalidRequest)
		}
		if _, err := era5daily.Parse(collection, inputs); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidRequest, err)
		}
		inputs = maps.Clone(inputs)
		delete(inputs, era5daily.Mode)
	}
	_, _, err := parseOrder(source, collection, start, end, inputs)
	return err
}

func parseOrder(source, collection string, start, end time.Time, inputs map[string]json.RawMessage) (dataset, orderSelection, error) {
	var s orderSelection
	actual, item, err := lookupDataset(collection)
	if err != nil {
		return item, s, err
	}
	if source != actual {
		return item, s, fmt.Errorf("%w: collection does not belong to source", ErrInvalidRequest)
	}
	start, end = start.UTC(), end.UTC()
	if !end.After(start) || !start.Equal(start.Truncate(24*time.Hour)) || !end.Equal(end.Truncate(24*time.Hour)) {
		return item, s, fmt.Errorf("%w: orders require whole UTC dates", ErrInvalidRequest)
	}
	if item.cadence == "monthly" && (start.Day() != 1 || end.Day() != 1) {
		return item, s, fmt.Errorf("%w: monthly products require complete UTC months", ErrInvalidRequest)
	}
	for key, raw := range inputs {
		switch key {
		case "variable", "pressure_level", "time", "area", "data_format":
		case "product_type", "download_format":
			if source == CAMS {
				return item, s, fmt.Errorf("%w: CAMS does not use %s", ErrInvalidRequest, key)
			}
		case "model_level":
			if source != CAMS {
				return item, s, fmt.Errorf("%w: model levels are unavailable for this dataset", ErrInvalidRequest)
			}
		default:
			return item, s, fmt.Errorf("%w: unsupported order input; pass dates with start/end", ErrInvalidRequest)
		}
		if !json.Valid(raw) || string(raw) == "null" {
			return item, s, fmt.Errorf("%w: %s is invalid", ErrInvalidRequest, key)
		}
	}
	for key, target := range map[string]*[]string{
		"variable": &s.variables, "pressure_level": &s.pressure, "model_level": &s.model,
		"time": &s.times, "product_type": &s.types,
	} {
		if raw, ok := inputs[key]; ok {
			err := json.Unmarshal(raw, target)
			if err != nil && (key == "time" || key == "product_type") {
				var value string
				if err = json.Unmarshal(raw, &value); err == nil {
					*target = []string{value}
				}
			}
			if err != nil || len(*target) == 0 || slices.ContainsFunc(*target, func(value string) bool { return strings.TrimSpace(value) == "" }) {
				return item, s, fmt.Errorf("%w: %s must be a nonempty list of strings", ErrInvalidRequest, key)
			}
		}
	}
	if len(s.variables) == 0 {
		return item, s, fmt.Errorf("%w: at least one variable is required", ErrInvalidRequest)
	}
	if item.level == "pressure-levels" && len(s.pressure) == 0 {
		return item, s, fmt.Errorf("%w: pressure levels are required", ErrInvalidRequest)
	}
	if source == ERA5 && item.level != "pressure-levels" && len(s.pressure) > 0 {
		return item, s, fmt.Errorf("%w: pressure levels are unavailable for this dataset", ErrInvalidRequest)
	}
	if len(s.pressure) > 0 && len(s.model) > 0 {
		return item, s, fmt.Errorf("%w: select either pressure levels or model levels", ErrInvalidRequest)
	}
	if raw, ok := inputs["area"]; ok {
		var coords []*float64
		if json.Unmarshal(raw, &coords) != nil || len(coords) != 4 || slices.Contains(coords, nil) {
			return item, s, fmt.Errorf("%w: area must be [north,west,south,east]", ErrInvalidRequest)
		}
		for _, coord := range coords {
			s.area = append(s.area, *coord)
		}
		a := s.area
		if a[0] < a[2] || a[1] > a[3] || a[0] > 90 || a[2] < -90 || a[1] < -180 || a[3] > 180 {
			return item, s, fmt.Errorf("%w: invalid area bounds", ErrInvalidRequest)
		}
	}
	for _, value := range s.times {
		at, err := time.Parse("15:04", value)
		if err != nil || at.Format("15:04") != value || at.Minute() != 0 || (source == CAMS && at.Hour()%3 != 0) {
			return item, s, fmt.Errorf("%w: time does not match the dataset's UTC hours", ErrInvalidRequest)
		}
	}
	return item, s, nil
}

type inputSchema struct {
	Type  string   `json:"type"`
	Enum  []string `json:"enum"`
	Items struct {
		Enum []string `json:"enum"`
	} `json:"items"`
}

func schemaFor(process Process, key string) inputSchema {
	var field struct {
		Schema inputSchema `json:"schema"`
	}
	_ = json.Unmarshal(process.Inputs[key], &field)
	return field.Schema
}

func validateAllowedValues(process Process, key string, values []string) error {
	field := schemaFor(process, key)
	allowed := field.Enum
	if field.Type == "array" {
		allowed = field.Items.Enum
	}
	for _, value := range values {
		if len(allowed) > 0 && !slices.Contains(allowed, value) {
			return fmt.Errorf("%w: unsupported %s value for this dataset", ErrInvalidRequest, key)
		}
	}
	return nil
}

func defaultOrderTimes(source string, monthly bool) []string {
	if monthly {
		return []string{"00:00"}
	}
	step := 1
	if source == CAMS {
		step = 3
	}
	var times []string
	for hour := 0; hour < 24; hour += step {
		times = append(times, fmt.Sprintf("%02d:00", hour))
	}
	return times
}

func PlanOrderPart(source, collection string, start, end time.Time, base map[string]json.RawMessage, process Process) (Submission, time.Time, error) {
	return planOrderPart(source, collection, start, end, base, process, false)
}

// PlanERA5Archive keeps a daily archive batch of whole months in one request.
func PlanERA5Archive(collection string, start, end time.Time, base map[string]json.RawMessage, process Process) (Submission, time.Time, error) {
	return planOrderPart(ERA5, collection, start, end, base, process, schemaFor(process, "month").Type != "string")
}

func planOrderPart(source, collection string, start, end time.Time, base map[string]json.RawMessage, process Process, months bool) (Submission, time.Time, error) {
	item, selection, err := parseOrder(source, collection, start, end, base)
	if err != nil {
		return Submission{}, time.Time{}, err
	}
	start, end = start.UTC(), end.UTC()
	inputs := make(map[string]json.RawMessage, len(base)+7)
	maps.Copy(inputs, base)
	for key := range inputs {
		if _, ok := process.Inputs[key]; !ok {
			return Submission{}, time.Time{}, fmt.Errorf("%w: %s is unavailable for this dataset", ErrInvalidRequest, key)
		}
	}
	for key, values := range map[string][]string{
		"variable": selection.variables, "pressure_level": selection.pressure, "model_level": selection.model,
		"time": selection.times, "product_type": selection.types,
	} {
		if err := validateAllowedValues(process, key, values); err != nil {
			return Submission{}, time.Time{}, err
		}
		if len(values) > 0 {
			inputs[key], _ = json.Marshal(values)
		}
	}
	if source == CAMS {
		if err := validateEAC4Variables(process, selection.variables, selection.pressure, selection.model); err != nil {
			return Submission{}, time.Time{}, err
		}
	}
	put := func(key string, value any) { inputs[key], _ = json.Marshal(value) }
	monthly := item.cadence == "monthly"
	if len(selection.times) == 0 {
		selection.times = defaultOrderTimes(source, monthly)
		put("time", selection.times)
	}
	if _, ok := process.Inputs["product_type"]; ok && len(selection.types) == 0 {
		value := "reanalysis"
		if monthly {
			value = "monthly_averaged_reanalysis"
		}
		put("product_type", []string{value})
	}
	for key, defaultValue := range map[string]string{"data_format": "netcdf", "download_format": "unarchived"} {
		if _, ok := process.Inputs[key]; !ok {
			continue
		}
		value := defaultValue
		if raw, ok := inputs[key]; ok && (json.Unmarshal(raw, &value) != nil || value == "") {
			return Submission{}, time.Time{}, fmt.Errorf("%w: %s requires a format name", ErrInvalidRequest, key)
		}
		if source == CAMS && key == "data_format" && value == "netcdf" {
			value = "netcdf_zip"
		}
		if err := validateAllowedValues(process, key, []string{value}); err != nil {
			return Submission{}, time.Time{}, err
		}
		put(key, value)
	}

	next, err := orderPartEnd(item, selection, start, end, source == ERA5 && schemaFor(process, "day").Type == "string", months)
	if err != nil {
		return Submission{}, time.Time{}, err
	}
	if source == CAMS {
		put("date", []string{start.Format(time.DateOnly) + "/" + next.AddDate(0, 0, -1).Format(time.DateOnly)})
	} else {
		putDate := func(key string, values []string) {
			if schemaFor(process, key).Type == "string" {
				put(key, values[0])
			} else {
				put(key, values)
			}
		}
		year, months, days := ERA5Dates(start, next)
		putDate("year", year)
		putDate("month", months)
		if !monthly {
			putDate("day", days)
		}
	}
	return Submission{CollectionID: collection, Inputs: inputs}, next, nil
}

// ERA5Dates lists the year, months and days CDS expands into a date range. CDS
// drops dates that do not exist, so whole months can share days 1 to 31.
func ERA5Dates(start, end time.Time) (year, months, days []string) {
	for day := start; day.Before(end); day = day.AddDate(0, 0, 1) {
		if month := day.Format("01"); !slices.Contains(months, month) {
			months = append(months, month)
		}
		if value := day.Format("02"); !slices.Contains(days, value) {
			days = append(days, value)
		}
	}
	slices.Sort(days)
	return []string{start.Format("2006")}, months, days
}

// ERA5WholeMonths counts complete calendar months in a range within one year.
// It returns zero for any other range.
func ERA5WholeMonths(start, end time.Time) int {
	if start.Day() != 1 || end.Day() != 1 || !end.After(start) || end.After(time.Date(start.Year()+1, 1, 1, 0, 0, 0, 0, time.UTC)) {
		return 0
	}
	return 12*(end.Year()-start.Year()) + int(end.Month()-start.Month())
}

// ERA5ArchivePartEnd sizes a CDS batch without waiting for the live process schema.
// Whole months chosen by the archive planner stay together.
// The submitter still validates the schema before sending the request.
func ERA5ArchivePartEnd(collection string, start, end time.Time, inputs map[string]json.RawMessage) (time.Time, error) {
	item, selection, err := parseOrder(ERA5, collection, start, end, inputs)
	if err != nil {
		return time.Time{}, err
	}
	if len(selection.times) == 0 {
		selection.times = defaultOrderTimes(ERA5, item.cadence == "monthly")
	}
	return orderPartEnd(item, selection, start, end, false, true)
}

func orderPartEnd(item dataset, selection orderSelection, start, end time.Time, singleDay, wholeMonths bool) (time.Time, error) {
	next := minDate(end, time.Date(start.Year(), start.Month()+1, 1, 0, 0, 0, 0, time.UTC))
	if item.cadence != "monthly" {
		fields := selection.fieldsPerDay(item.fieldsPerJob)
		if fields > item.fieldsPerJob {
			return time.Time{}, fmt.Errorf("%w: %s allows at most %d fields per request; reduce variables, levels or times", ErrInvalidRequest, item.id, item.fieldsPerJob)
		}
		days := item.fieldsPerJob / fields
		if months := ERA5WholeMonths(start, end); wholeMonths && !singleDay && months > 1 && 31*months <= days {
			return end, nil
		}
		if item.id == EAC4 {
			volumeDays := int(camsTargetBatchBytes / 4 / int64(item.gridPoints(selection.area)) / int64(fields))
			days = max(1, min(days, volumeDays))
		}
		if singleDay {
			days = 1
		}
		next = minDate(next, start.AddDate(0, 0, days))
	}
	return next, nil
}

func (s orderSelection) fieldsPerDay(limit int) int {
	types := 0
	for _, value := range distinct(s.types) {
		if value == "ensemble_members" {
			types += 10
		} else {
			types++
		}
	}
	fields := len(distinct(s.variables))
	for _, count := range []int{max(1, len(distinct(s.pressure)), len(distinct(s.model))), len(distinct(s.times)), max(1, types)} {
		if fields > limit/count {
			return limit + 1
		}
		fields *= count
	}
	return fields
}

func distinct(values []string) []string {
	copyOfValues := slices.Clone(values)
	slices.Sort(copyOfValues)
	return slices.Compact(copyOfValues)
}

func (d dataset) gridPoints(area []float64) int {
	height, width := 180.0, 360.0
	if len(area) == 4 {
		height, width = area[0]-area[2], area[3]-area[1]
	}
	lat := int(math.Ceil(height/d.gridDegrees)) + 1
	lon := min(int(math.Ceil(width/d.gridDegrees))+1, int(360/d.gridDegrees))
	return lat * lon
}

func minDate(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

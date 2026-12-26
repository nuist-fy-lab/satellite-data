package state

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/downloadfilter"
)

// calendarDownloadIntent describes active download requests, not index jobs.
// A selected UTC time is marked as processing only while its file is absent.
type calendarDownloadIntent struct {
	allBands     map[int]struct{}
	times        map[string]map[int]struct{}
	transferring bool
}

func (i *calendarDownloadIntent) matches(at time.Time, band int) bool {
	if i == nil {
		return false
	}
	if _, ok := i.allBands[0]; ok {
		return true
	}
	if _, ok := i.allBands[band]; ok {
		return true
	}
	for _, selected := range i.bandsAt(at) {
		if _, ok := selected[0]; ok {
			return true
		}
		if _, ok := selected[band]; ok {
			return true
		}
	}
	return false
}

func (i *calendarDownloadIntent) count() int {
	if i == nil {
		return 0
	}
	return len(i.times)
}

func (i *calendarDownloadIntent) hasSelection() bool {
	return i != nil && (len(i.allBands) > 0 || len(i.times) > 0)
}

func (i *calendarDownloadIntent) matchesAny(at time.Time) bool {
	if i == nil {
		return false
	}
	if len(i.allBands) > 0 {
		return true
	}
	for _, bands := range i.bandsAt(at) {
		if len(bands) > 0 {
			return true
		}
	}
	return false
}

func (i *calendarDownloadIntent) bandsAt(at time.Time) []map[int]struct{} {
	at = at.UTC()
	bands := []map[int]struct{}{i.times[at.Format("15:04")]}
	if at.Second() != 0 && at.Nanosecond() == 0 {
		bands = append(bands, i.times[at.Format("15:04:05")])
	}
	return bands
}

// Stable request selection signature for the coverage cache. Rebuilding a
// multi-year index every SSE tick would otherwise repeat expensive official
// and local-file joins for every active day.
func (i *calendarDownloadIntent) revision() string {
	if i == nil {
		return ""
	}
	var b strings.Builder
	appendBands := func(bands map[int]struct{}) {
		values := make([]int, 0, len(bands))
		for band := range bands {
			values = append(values, band)
		}
		sort.Ints(values)
		for _, band := range values {
			b.WriteString(strconv.Itoa(band))
			b.WriteByte(',')
		}
	}
	appendBands(i.allBands)
	clocks := make([]string, 0, len(i.times))
	for clock := range i.times {
		clocks = append(clocks, clock)
	}
	sort.Strings(clocks)
	for _, clock := range clocks {
		b.WriteByte('|')
		b.WriteString(clock)
		b.WriteByte('=')
		appendBands(i.times[clock])
	}
	return b.String()
}

// Active orders are separate from official indexing and local file scanning.
// Keep this as a read-only overlay so an order cannot turn unselected slots
// yellow, and a completed/failed/cancelled order cannot remain processing.
func (s *Store) activeCalendarDownloads(ctx context.Context, product string, start, end time.Time) (map[string]*calendarDownloadIntent, error) {
	return s.activeCalendarDownloadsForRevision(ctx, product, "", "", start, end)
}

func (s *Store) activeCalendarDownloadsForRevision(ctx context.Context, product, baseline, version string, start, end time.Time) (map[string]*calendarDownloadIntent, error) {
	products, err := s.calendarDownloadIntents(ctx, `collection_id=?`, []any{product}, baseline, version, start, end)
	return products[product], err
}

func (s *Store) activeCalendarDownloadsForBaseline(ctx context.Context, product, baseline string, start, end time.Time) (map[string]*calendarDownloadIntent, error) {
	return s.activeCalendarDownloadsForRevision(ctx, product, baseline, "", start, end)
}

func (s *Store) calendarDownloadIntents(ctx context.Context, scope string, args []any, baseline, version string, start, end time.Time) (map[string]map[string]*calendarDownloadIntent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT collection_id,start_ts,end_ts,selection_json,state FROM download_requests
		WHERE `+scope+` AND state IN ('pending','discovering','retry_wait','transferring','waiting_auth')
		AND start_ts<? AND end_ts>?`, append(args, formatTime(end), formatTime(start))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]map[string]*calendarDownloadIntent)
	for rows.Next() {
		var product, first, last, encoded, state string
		if err := rows.Scan(&product, &first, &last, &encoded, &state); err != nil {
			return nil, err
		}
		from, err := time.Parse(time.RFC3339Nano, first)
		if err != nil {
			return nil, err
		}
		until, err := time.Parse(time.RFC3339Nano, last)
		if err != nil {
			return nil, err
		}
		var selection downloadfilter.Selection
		if err := json.Unmarshal([]byte(encoded), &selection); err != nil {
			return nil, err
		}
		if baseline != "" && !slices.ContainsFunc(strings.Split(baseline, ","), func(code string) bool {
			return code == selection.ProcessingBaseline || slices.Contains(selection.AllowedBaselines, code)
		}) {
			continue
		}
		if version != "" && !slices.Contains(strings.Split(version, ","), strings.TrimSpace(selection.ProcessingVersion)) {
			continue
		}
		// Granule IDs have no reliable time mapping in the request record.
		// Actual file states are overlaid separately by the calendar.
		if len(selection.GranuleIDs) > 0 {
			continue
		}
		if from.Before(start) {
			from = start
		}
		if until.After(end) {
			until = end
		}
		if result[product] == nil {
			result[product] = make(map[string]*calendarDownloadIntent)
		}
		mergeCalendarDownloadDays(result[product], selection, from, until, state == "transferring")
	}
	return result, rows.Err()
}

func mergeCalendarDownloadDays(result map[string]*calendarDownloadIntent, selection downloadfilter.Selection, from, until time.Time, transferring bool) {
	for day := dayFloor(from); day.Before(until); day = day.AddDate(0, 0, 1) {
		key := day.Format(time.DateOnly)
		clocks := selection.Times
		if len(selection.Scenes) > 0 {
			clocks = selection.Scenes[key]
			if len(clocks) == 0 {
				continue
			}
		}
		intent := result[key]
		if intent == nil {
			intent = &calendarDownloadIntent{allBands: make(map[int]struct{}), times: make(map[string]map[int]struct{})}
			result[key] = intent
		}
		if len(clocks) == 0 {
			intent.allBands[selection.Band] = struct{}{}
			intent.transferring = intent.transferring || transferring
			continue
		}
		for _, clock := range clocks {
			clockTime, parseErr := time.Parse("15:04", clock)
			if parseErr != nil {
				clockTime, parseErr = time.Parse("15:04:05", clock)
			}
			if parseErr != nil {
				continue
			}
			at := day.Add(time.Duration(clockTime.Hour())*time.Hour + time.Duration(clockTime.Minute())*time.Minute + time.Duration(clockTime.Second())*time.Second)
			if !at.Before(from) && at.Before(until) {
				if clockTime.Second() == 0 {
					clock = clockTime.Format("15:04")
				}
				if intent.times[clock] == nil {
					intent.times[clock] = make(map[int]struct{})
				}
				intent.times[clock][selection.Band] = struct{}{}
				intent.transferring = intent.transferring || transferring
			}
		}
	}
}

func (s *Store) calendarIntentForDay(ctx context.Context, product, day string) (*calendarDownloadIntent, error) {
	return s.calendarIntentForDayWithBaseline(ctx, product, day, "")
}

func (s *Store) calendarIntentForDayWithRevision(ctx context.Context, product, day, baseline, version string) (*calendarDownloadIntent, error) {
	at, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return nil, err
	}
	items, err := s.activeCalendarDownloadsForRevision(ctx, product, baseline, version, at, at.AddDate(0, 0, 1))
	return items[day], err
}

func (s *Store) calendarIntentForDayWithBaseline(ctx context.Context, product, day, baseline string) (*calendarDownloadIntent, error) {
	return s.calendarIntentForDayWithRevision(ctx, product, day, baseline, "")
}

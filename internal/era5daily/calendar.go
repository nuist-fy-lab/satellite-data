package era5daily

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"math/bits"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type archiveDay struct {
	File  string         `json:"file"`
	Stamp string         `json:"stamp"`
	Masks map[int]uint32 `json:"masks"` // One bit per UTC hour, keyed by hPa (0 for single-level fields).
}

// CalendarSnapshot is immutable after publication. HTTP requests only read it.
type CalendarSnapshot struct {
	Global    bool                             `json:"global"`
	Root      string                           `json:"root"`
	Levels    []int                            `json:"levels"`
	Files     map[string]map[string]archiveDay `json:"files"`
	summaries map[string]map[int]map[string]DaySummary
}

type CalendarSummary struct {
	Year  int                              `json:"year"`
	Years []int                            `json:"years"`
	Days  map[string]map[string]DaySummary `json:"days"`
}

type DaySummary struct {
	Hours  int         `json:"hours"`
	Levels map[int]int `json:"levels"`
}

type DayDetail struct {
	Day   string        `json:"day"`
	Hours map[int][]int `json:"hours"`
	File  string        `json:"file,omitempty"`
}

func (r *Runtime) Calendar() *CalendarSnapshot { return r.calendar.Load() }

func (r *Runtime) StartCalendarIndex(ctx context.Context, path string) {
	previous := r.loadCalendar(path)
	r.calendar.Store(previous)
	go func() {
		timer := time.NewTimer(0)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			if err := r.refreshCalendar(ctx, path, previous); err != nil && ctx.Err() == nil {
				slog.Warn("refresh ERA5 archive calendar", "error", err)
			} else {
				previous = r.Calendar()
			}
			timer.Reset(2 * time.Minute)
		}
	}()
}

func (r *Runtime) loadCalendar(path string) *CalendarSnapshot {
	if data, err := os.ReadFile(path); err == nil {
		var saved CalendarSnapshot
		if err := json.Unmarshal(data, &saved); err != nil {
			slog.Warn("load ERA5 archive calendar", "error", err)
		} else if saved.Global && saved.Root == r.Root && saved.Files != nil && slices.Equal(saved.Levels, PressureLevels) {
			saved.summarize()
			return &saved
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		slog.Warn("load ERA5 archive calendar", "error", err)
	}
	return nil
}

func (r *Runtime) refreshCalendar(ctx context.Context, path string, persisted *CalendarSnapshot) error {
	var previous map[string]map[string]archiveDay
	if snapshot := r.Calendar(); snapshot != nil {
		previous = snapshot.Files
	}
	var result struct {
		Files   map[string]map[string]archiveDay `json:"files"`
		Skipped int                              `json:"skipped"`
	}
	if err := r.run(ctx, "calendar", struct {
		Variables []Variable                       `json:"variables"`
		Previous  map[string]map[string]archiveDay `json:"previous"`
	}{Variables, previous}, &result); err != nil {
		return err
	}
	if result.Skipped > 0 {
		slog.Warn("ERA5 archive calendar skipped unreadable or changing files", "files", result.Skipped)
	}
	snapshot := r.Calendar()
	if snapshot == nil || !sameCalendarFiles(previous, result.Files) {
		snapshot = &CalendarSnapshot{Global: true, Root: r.Root, Levels: PressureLevels, Files: result.Files}
		snapshot.summarize()
		r.calendar.Store(snapshot)
	}
	if snapshot == persisted {
		return nil
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".era5-calendar-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := errors.Join(json.NewEncoder(file).Encode(snapshot), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func sameCalendarFiles(previous, current map[string]map[string]archiveDay) bool {
	return maps.EqualFunc(previous, current, func(old, fresh map[string]archiveDay) bool {
		return maps.EqualFunc(old, fresh, func(old, fresh archiveDay) bool {
			return old.Stamp == fresh.Stamp && old.File == fresh.File
		})
	})
}

func (s *CalendarSnapshot) summarize() {
	s.summaries = make(map[string]map[int]map[string]DaySummary, len(s.Files))
	for id, entries := range s.Files {
		byYear := make(map[int]map[string]DaySummary)
		for day, entry := range entries {
			rawYear, _, _ := strings.Cut(day, "-")
			year, err := strconv.Atoi(rawYear)
			if err != nil {
				continue
			}
			if byYear[year] == nil {
				byYear[year] = make(map[string]DaySummary)
			}
			if len(entry.Masks) == 0 {
				continue
			}
			var hours uint32
			levels := make(map[int]int, len(entry.Masks))
			for level, mask := range entry.Masks {
				levels[level] = bits.OnesCount32(mask)
				hours |= mask
			}
			byYear[year][day] = DaySummary{Hours: bits.OnesCount32(hours), Levels: levels}
		}
		s.summaries[id] = byYear
	}
}

func (s *CalendarSnapshot) Years(variables []Variable) []int {
	years := make(map[int]bool)
	for _, variable := range variables {
		for year := range s.summaries[variable.ID] {
			years[year] = true
		}
	}
	result := make([]int, 0, len(years))
	for year := range years {
		result = append(result, year)
	}
	slices.Sort(result)
	return result
}

func (s *CalendarSnapshot) Summary(variables []Variable, year, month int) CalendarSummary {
	years := s.Years(variables)
	if year == 0 {
		year = time.Now().UTC().Year() - 1
		if len(years) != 0 {
			year = years[len(years)-1]
		}
	}
	prefix := calendarPrefix(year, month)
	days := make(map[string]map[string]DaySummary)
	for _, variable := range variables {
		for day, coverage := range s.summaries[variable.ID][year] {
			if !strings.HasPrefix(day, prefix) {
				continue
			}
			if days[day] == nil {
				days[day] = make(map[string]DaySummary)
			}
			days[day][variable.ID] = coverage
		}
	}
	return CalendarSummary{Year: year, Years: years, Days: days}
}

func (s *CalendarSnapshot) Day(variable Variable, day string) DayDetail {
	entry := s.Files[variable.ID][day]
	hours := make(map[int][]int)
	for level, mask := range entry.Masks {
		for hour := range 24 {
			if mask&(1<<hour) != 0 {
				hours[hour] = append(hours[hour], level)
			}
		}
	}
	for _, levels := range hours {
		slices.Sort(levels)
	}
	return DayDetail{Day: day, Hours: hours, File: entry.File}
}

func (s *CalendarSnapshot) Days(variable Variable, year, month int) []DayDetail {
	prefix := calendarPrefix(year, month)
	days := make([]DayDetail, 0)
	for day := range s.Files[variable.ID] {
		if strings.HasPrefix(day, prefix) {
			days = append(days, s.Day(variable, day))
		}
	}
	slices.SortFunc(days, func(left, right DayDetail) int { return strings.Compare(left.Day, right.Day) })
	return days
}

func calendarPrefix(year, month int) string {
	date := time.Date(year, time.Month(max(month, 1)), 1, 0, 0, 0, 0, time.UTC)
	if month == 0 {
		return date.Format("2006-")
	}
	return date.Format("2006-01-")
}

package era5daily

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

type calendarFiles = map[string]map[string]archiveDay

type archiveDay struct {
	File  string         `json:"file"`
	Stamp string         `json:"stamp"`
	Masks map[int]uint32 `json:"masks"` // One bit per UTC hour, keyed by hPa (0 for single-level fields).
}

// CalendarSnapshot is immutable after publication. HTTP requests only read it.
type CalendarSnapshot struct {
	Building  bool                             `json:"building,omitempty"`
	Global    bool                             `json:"global"`
	Root      string                           `json:"root"`
	Levels    []int                            `json:"levels"`
	Files     map[string]map[string]archiveDay `json:"files"`
	summaries map[string]map[int]map[string]DaySummary
}

type CalendarSummary struct {
	Building bool                             `json:"building,omitempty"`
	Year     int                              `json:"year"`
	Years    []int                            `json:"years"`
	Days     map[string]map[string]DaySummary `json:"days"`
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
	r.indexPath = path
	previous := r.loadCalendar(path)
	if previous == nil {
		previous = &CalendarSnapshot{Root: r.Root, Global: true, Building: true, Levels: PressureLevels, Files: calendarFiles{}}
		previous.summarize()
	}
	r.loadShards(previous)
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
			if err := r.refreshCalendar(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("refresh ERA5 archive calendar", "error", err)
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

// Per-variable checkpoints are tied to the root and grid. A successful full
// reconciliation compacts them into the existing portable snapshot format.
func (r *Runtime) shard(id string) string { return r.indexPath + "." + id }
func (r *Runtime) loadShards(s *CalendarSnapshot) {
	for _, v := range Variables {
		if part := r.loadCalendar(r.shard(v.ID)); part != nil {
			if days, ok := part.Files[v.ID]; ok {
				s.Files[v.ID] = days
				s.summarizeVariable(v.ID)
			}
		}
	}
}

func (r *Runtime) publishVariable(id string, days map[string]archiveDay) {
	current := r.Calendar()
	next := *current
	next.Files = maps.Clone(current.Files)
	next.summaries = maps.Clone(current.summaries)
	next.Files[id] = days
	next.summarizeVariable(id)
	r.calendar.Store(&next)
	part := CalendarSnapshot{Global: true, Root: r.Root, Levels: PressureLevels, Files: calendarFiles{id: days}}
	if err := saveCalendar(r.shard(id), &part); err != nil {
		slog.Warn("persist ERA5 calendar variable", "variable", id, "error", err)
	}
}

// A process can flush an older event after another writer has replaced the day.
func (r *Runtime) applyDays(updates calendarFiles) {
	r.indexMu.Lock()
	defer r.indexMu.Unlock()
	for _, v := range Variables {
		for day, entry := range updates[v.ID] {
			if !filepath.IsLocal(entry.File) {
				continue
			}
			info, err := os.Stat(filepath.Join(r.Root, entry.File))
			if err != nil {
				continue
			}
			fields := strings.Split(entry.Stamp, ":")
			if len(fields) != 5 || fields[2] != strconv.FormatInt(info.Size(), 10) || fields[3] != strconv.FormatInt(info.ModTime().UnixNano(), 10) {
				continue
			}
			days := maps.Clone(r.Calendar().Files[v.ID])
			if days == nil {
				days = map[string]archiveDay{}
			}
			days[day] = entry
			r.publishVariable(v.ID, days)
		}
	}
}

// Merge only changes not superseded by a committed day during this scan.
func (r *Runtime) reconcileVariable(id string, base, fresh map[string]archiveDay) {
	r.indexMu.Lock()
	defer r.indexMu.Unlock()
	current := r.Calendar().Files[id]
	if fresh == nil {
		fresh = map[string]archiveDay{}
	}
	for day, entry := range current {
		if old, ok := base[day]; !ok || old.Stamp != entry.Stamp {
			fresh[day] = entry
		}
	}
	if !sameCalendarFiles(calendarFiles{id: current}, calendarFiles{id: fresh}) {
		r.publishVariable(id, fresh)
	}
}

func (r *Runtime) refreshCalendar(ctx context.Context) error {
	for _, v := range Variables {
		if err := ctx.Err(); err != nil {
			return err
		}
		base := r.Calendar().Files[v.ID]
		var result struct {
			Files   calendarFiles
			Skipped int
		}
		if err := r.run(ctx, "calendar", map[string]any{"variables": []Variable{v}, "previous": calendarFiles{v.ID: base}}, &result); err != nil {
			return fmt.Errorf("%s: %w", v.ID, err)
		}
		if result.Skipped > 0 {
			slog.Warn("ERA5 calendar skipped files", "variable", v.ID, "count", result.Skipped)
		}
		r.reconcileVariable(v.ID, base, result.Files[v.ID])
	}
	r.indexMu.Lock()
	defer r.indexMu.Unlock()
	next := *r.Calendar()
	next.Building = false
	if err := saveCalendar(r.indexPath, &next); err != nil {
		return err
	}
	r.calendar.Store(&next)
	for _, v := range Variables {
		if err := os.Remove(r.shard(v.ID)); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("remove ERA5 checkpoint", "error", err)
		}
	}
	return nil
}

func saveCalendar(path string, snapshot *CalendarSnapshot) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".era5-calendar-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := errors.Join(json.NewEncoder(file).Encode(snapshot), file.Sync(), file.Close()); err != nil {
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
	for id := range s.Files {
		s.summarizeVariable(id)
	}
}
func (s *CalendarSnapshot) summarizeVariable(id string) {
	entries := s.Files[id]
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
	return CalendarSummary{Building: s.Building, Year: year, Years: years, Days: days}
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

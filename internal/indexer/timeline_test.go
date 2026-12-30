package indexer

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/daylist"
	"github.com/nuist-fy-lab/satellite-data/internal/maapbaseline"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

type fakeDays struct {
	runs  daylist.Runs
	err   error
	first []int
}

func (f *fakeDays) Days(_ context.Context, _ model.Product, first, _ int) (daylist.Runs, error) {
	f.first = append(f.first, first)
	return f.runs, f.err
}

func TestTimelinesListOnceThenFollowRecentDays(t *testing.T) {
	ctx := t.Context()
	store, err := state.Open(filepath.Join(t.TempDir(), "timeline.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const key = "goes18:ABI-L1b-RadF"
	if err := store.UpsertProducts(ctx, "goes18", []model.Product{{ProductKey: key, SourceID: "goes18"}}); err != nil {
		t.Fatal(err)
	}
	upstream := &fakeDays{runs: daylist.Runs{{19000, 19005}}}
	i := New(provider.NewRegistry(), store, t.TempDir())
	i.DayLister = upstream
	failed := &timelineFailures{at: map[string]time.Time{}}
	now := time.Now().UTC().Truncate(time.Second)
	refresh := func(at time.Time, want int, first ...int) {
		t.Helper()
		upstream.first = nil
		got, err := i.refreshTimelines(ctx, daylist.NOAA, failed, at)
		if got != want || (err != nil) != (upstream.err != nil && len(first) > 0) || !slices.Equal(upstream.first, first) {
			t.Fatalf("updated %d from %v: %v", got, upstream.first, err)
		}
	}
	refresh(now, 1, 0)
	refresh(now.Add(time.Hour), 0)
	// The next day only looks at recent days and keeps the older ones.
	next := now.Add(timelineCheck)
	recent := daylist.Day(next) - timelineRecentDays
	upstream.runs = daylist.Runs{{recent, recent + 3}}
	refresh(next, 1, recent)
	saved, err := store.Timelines(ctx)
	if err != nil || !slices.Equal(saved[key].Days[""], daylist.Runs{{19000, 19005}, {recent, recent + 3}}) || !saved[key].ListedAt.Equal(now) {
		t.Fatalf("saved %+v: %v", saved[key], err)
	}
	// A failure keeps the last listing and waits before the next try.
	upstream.err = errors.New("unavailable")
	late := now.Add(timelineRelist)
	refresh(late, 0, 0)
	refresh(late.Add(10*time.Minute), 0)
	upstream.err = nil
	refresh(late.Add(timelineRetry), 1, 0)
}

func TestEarthCARETimelinesUseTheLocalListing(t *testing.T) {
	ctx := t.Context()
	store, err := state.Open(filepath.Join(t.TempDir(), "timeline.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const collection = "EarthCAREL2Validated_MAAP"
	const key = "earthcare:" + collection + ":ACM_CAP_2B"
	if err := store.UpsertProducts(ctx, "earthcare", []model.Product{{ProductKey: key, SourceID: "earthcare"}}); err != nil {
		t.Fatal(err)
	}
	i := New(provider.NewRegistry(), store, t.TempDir())
	i.DayLister = &fakeDays{err: errors.New("the official catalogue must not be asked")}
	now := time.Date(2024, 7, 5, 0, 0, 0, 0, time.UTC)
	refresh := func(want int) {
		t.Helper()
		got, err := i.refreshTimelines(ctx, daylist.MAAP, &timelineFailures{at: map[string]time.Time{}}, now)
		if err != nil || got != want {
			t.Fatalf("updated %d: %v", got, err)
		}
	}
	item := func(day time.Time, code string) maapbaseline.Item {
		return maapbaseline.Item{Product: "ACM_CAP_2B", Code: code, Observation: maapbaseline.Observation(day, "x_12055C")}
	}
	save := func(month time.Time, items ...maapbaseline.Item) {
		t.Helper()
		if err := store.SaveMAAPMonth(ctx, state.MAAPMonth{Collection: collection, Month: month, Matched: len(items), CheckedAt: now}, items); err != nil {
			t.Fatal(err)
		}
	}
	save(maapFirstMonth)
	save(maapFirstMonth.AddDate(0, 1, 0), item(time.Date(2024, 6, 1, 3, 0, 0, 0, time.UTC), "BA"), item(time.Date(2024, 6, 2, 3, 0, 0, 0, time.UTC), "BA"))
	refresh(0) // July has not been listed yet.
	save(maapFirstMonth.AddDate(0, 2, 0), item(time.Date(2024, 7, 1, 3, 0, 0, 0, time.UTC), "BC"))
	refresh(1)
	saved, err := store.Timelines(ctx)
	june := daylist.Day(time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || !slices.Equal(saved[key].Days["BA"], daylist.Runs{{june, june + 1}}) || !slices.Equal(saved[key].Days["BC"], daylist.Runs{{june + 30, june + 30}}) {
		t.Fatalf("saved %+v: %v", saved[key], err)
	}
}

package indexer

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/maapbaseline"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

type fakeMAAP struct {
	mu     sync.Mutex
	counts map[string]int // by month
	days   int
	calls  int
	down   bool
}

func (f *fakeMAAP) MAAPCollections(context.Context) ([]string, error) {
	return []string{"EarthCAREL2Products_MAAP", "EarthCAREL2Validated_MAAP"}, nil
}

func (f *fakeMAAP) CountMAAP(_ context.Context, _ string, from, _ time.Time) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.down {
		return 0, errors.New("unavailable")
	}
	return f.counts[from.Format("2006-01")], nil
}

func (f *fakeMAAP) ListMAAPDay(_ context.Context, _ string, day time.Time) ([]maapbaseline.Item, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.days++
	return []maapbaseline.Item{{Product: "ACM_CAP_2B", Observation: maapbaseline.Observation(day, "x_12055C"), Code: "BA"}}, nil
}

func TestMAAPListingRelistsOnlyChangedMonths(t *testing.T) {
	store, err := state.Open(filepath.Join(t.TempDir(), "listing.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	i := New(provider.NewRegistry(), store, t.TempDir())
	upstream := &fakeMAAP{counts: map[string]int{"2024-07": 5, "2024-08": 7}}
	refresh := func(now time.Time, wantMonths, wantDays int) {
		t.Helper()
		upstream.days = 0
		got, err := i.refreshMAAPListing(t.Context(), upstream, now)
		if err != nil || got != wantMonths || upstream.days != wantDays {
			t.Fatalf("listed %d months and %d days, want %d and %d: %v", got, upstream.days, wantMonths, wantDays, err)
		}
	}
	now := time.Now().UTC()
	all := len(maapListingJobs([]string{"a", "b"}, nil, now))
	refresh(now, all, 2*(31+31))
	refresh(now.Add(time.Hour), 0, 0)
	// ESA reprocessed July 2024.
	upstream.counts["2024-07"] = 9
	refresh(now.Add(25*time.Hour), 2, 2*31)

	upstream.down, upstream.calls = true, 0
	if _, err := i.refreshMAAPListing(t.Context(), upstream, now.Add(60*time.Hour)); err == nil || upstream.calls > 3*maapListingWorkers {
		t.Fatalf("an outage must end the pass early: %d calls, %v", upstream.calls, err)
	}
}

func TestMAAPListingOrder(t *testing.T) {
	now := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	month := func(m time.Month) time.Time { return time.Date(2026, m, 1, 0, 0, 0, 0, time.UTC) }
	checked := func(m time.Month, ago time.Duration) state.MAAPMonth {
		return state.MAAPMonth{Collection: "L2Products", Month: month(m), Matched: 1, CheckedAt: now.Add(-ago)}
	}
	known := map[string]map[string]state.MAAPMonth{"L2Products": {
		"2026-03": checked(3, 7*time.Hour), "2026-02": checked(2, 7*time.Hour), "2026-01": checked(1, 7*time.Hour),
	}}
	jobs := maapListingJobs([]string{"L2Products", "L2Validated"}, known, now)
	want := []struct {
		collection string
		month      time.Time
	}{{"L2Products", month(3)}, {"L2Products", month(2)}, {"L2Validated", month(3)}, {"L2Validated", month(2)}}
	for n, w := range want {
		if jobs[n].Collection != w.collection || !jobs[n].Month.Equal(w.month) {
			t.Fatalf("job %d is %s %s", n, jobs[n].Collection, jobs[n].Month.Format("2006-01"))
		}
	}
	if last := jobs[len(jobs)-1]; last.Collection != "L2Products" || !last.Month.Equal(maapFirstMonth) {
		t.Fatalf("last job %+v", last)
	}
}

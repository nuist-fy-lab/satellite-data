package indexer

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/maapbaseline"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

const (
	maapListingWorkers = 3
	// The current month grows all day. ESA also reprocesses or removes older
	// files, which shows up as a different item count.
	maapCurrentCheck = 6 * time.Hour
	maapPastCheck    = 24 * time.Hour
)

var maapFirstMonth = time.Date(2024, 5, 1, 0, 0, 0, 0, time.UTC)

type maapLister interface {
	MAAPCollections(context.Context) ([]string, error)
	CountMAAP(ctx context.Context, collection string, from, until time.Time) (int, error)
	ListMAAPDay(ctx context.Context, collection string, day time.Time) ([]maapbaseline.Item, error)
}

// maapListingLoop keeps the catalogue listing behind baseline previews ready.
func (i *Indexer) maapListingLoop(ctx context.Context) {
	p, err := i.registry.Provider("earthcare")
	if err != nil {
		return
	}
	lister, ok := provider.Underlying(p).(maapLister)
	if !ok {
		return
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		started := time.Now()
		listed, err := i.refreshMAAPListing(ctx, lister, started.UTC())
		if err != nil && ctx.Err() == nil {
			slog.Warn("refresh EarthCARE listing", "error", err)
		}
		if listed > 0 {
			slog.Info("EarthCARE listing refreshed", "months", listed, "elapsed", time.Since(started).Round(time.Second))
		}
		timer.Reset(10 * time.Minute)
	}
}

func (i *Indexer) refreshMAAPListing(ctx context.Context, lister maapLister, now time.Time) (int, error) {
	collections, err := lister.MAAPCollections(ctx)
	if err != nil {
		return 0, err
	}
	known, err := i.store.MAAPListingMonths(ctx)
	if err != nil {
		return 0, err
	}
	jobs := maapListingJobs(collections, known, now)
	queue := make(chan state.MAAPMonth, len(jobs))
	for _, job := range jobs {
		queue <- job
	}
	close(queue)
	// A long run of failures means that the catalogue is down.
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var listed, streak atomic.Int32
	var mu sync.Mutex
	var lastErr error
	var wg sync.WaitGroup
	for range maapListingWorkers {
		wg.Go(func() {
			for job := range queue {
				if ctx.Err() != nil {
					return
				}
				changed, err := i.refreshMAAPMonth(ctx, lister, job)
				if err != nil {
					if !errors.Is(err, context.Canceled) {
						mu.Lock()
						lastErr = err
						mu.Unlock()
					}
					if streak.Add(1) >= 2*maapListingWorkers {
						stop()
					}
					continue
				}
				streak.Store(0)
				if changed {
					listed.Add(1)
				}
			}
		})
	}
	wg.Wait()
	return int(listed.Load()), lastErr
}

// Due rechecks run first. New months follow, validated collections and recent
// months before the rest.
func maapListingJobs(collections []string, known map[string]map[string]state.MAAPMonth, now time.Time) []state.MAAPMonth {
	var jobs []state.MAAPMonth
	for month := maapFirstMonth; !month.After(now); month = month.AddDate(0, 1, 0) {
		for _, collection := range collections {
			job, ok := known[collection][month.Format("2006-01")]
			if !ok {
				job = state.MAAPMonth{Collection: collection, Month: month, Matched: -1}
			}
			interval := maapPastCheck
			// Files of the last days of a month still arrive after it ends.
			if now.Before(month.AddDate(0, 1, 3)) {
				interval = maapCurrentCheck
			}
			if now.Sub(job.CheckedAt) >= interval {
				jobs = append(jobs, job)
			}
		}
	}
	rank := func(m state.MAAPMonth) int {
		switch {
		case m.Matched >= 0:
			return 0
		case strings.Contains(m.Collection, "Validated"):
			return 1
		}
		return 2
	}
	slices.SortStableFunc(jobs, func(a, b state.MAAPMonth) int {
		if d := rank(a) - rank(b); d != 0 {
			return d
		}
		return b.Month.Compare(a.Month)
	})
	return jobs
}

func (i *Indexer) refreshMAAPMonth(ctx context.Context, lister maapLister, job state.MAAPMonth) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	// Counting first means that files added meanwhile trigger another pass.
	job.CheckedAt = time.Now().UTC()
	until := job.Month.AddDate(0, 1, 0)
	matched, err := lister.CountMAAP(ctx, job.Collection, job.Month, until)
	if err != nil {
		return false, err
	}
	if matched == job.Matched {
		return false, i.store.ConfirmMAAPMonth(ctx, job)
	}
	job.Matched = matched
	var items []maapbaseline.Item
	for day := job.Month; matched > 0 && day.Before(until) && !day.After(job.CheckedAt); day = day.AddDate(0, 0, 1) {
		found, err := lister.ListMAAPDay(ctx, job.Collection, day)
		if err != nil {
			return false, err
		}
		items = append(items, found...)
	}
	return true, i.store.SaveMAAPMonth(ctx, job, items)
}

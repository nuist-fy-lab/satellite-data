package indexer

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/daylist"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

const (
	timelineCheck  = 24 * time.Hour
	timelineRelist = 30 * 24 * time.Hour
	// New files and late reprocessing mostly land in the last weeks. The
	// monthly pass catches the rest.
	timelineRecentDays = 45
	timelineRetry      = time.Hour
)

// Each archive has its own queue, so a slow one does not hold up the others.
var timelineWorkers = map[string]int{
	daylist.NOAA: 6, daylist.EUMETSAT: 4, daylist.CDSE: 3, daylist.NASA: 2, daylist.DPC: 2, daylist.MAAP: 1,
}

type dayLister interface {
	Days(ctx context.Context, p model.Product, first, last int) (daylist.Runs, error)
}

func (i *Indexer) timelineLoops(ctx context.Context) {
	if i.DayLister == nil {
		return
	}
	for archive := range timelineWorkers {
		go func() {
			failed := &timelineFailures{at: map[string]time.Time{}}
			timer := time.NewTimer(0)
			defer timer.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-timer.C:
				}
				started := time.Now()
				updated, err := i.refreshTimelines(ctx, archive, failed, started.UTC())
				if err != nil && ctx.Err() == nil {
					slog.Warn("refresh product timelines", "archive", archive, "error", err)
				}
				if updated > 0 {
					slog.Info("product timelines refreshed", "archive", archive, "products", updated, "elapsed", time.Since(started).Round(time.Second))
				}
				timer.Reset(10 * time.Minute)
			}
		}()
	}
}

type timelineFailures struct {
	mu sync.Mutex
	at map[string]time.Time
}

func (i *Indexer) refreshTimelines(ctx context.Context, archive string, failed *timelineFailures, now time.Time) (int, error) {
	products, err := i.store.Products(ctx, "")
	if err != nil {
		return 0, err
	}
	known, err := i.store.Timelines(ctx)
	if err != nil {
		return 0, err
	}
	var due []model.Product
	for _, p := range products {
		if daylist.Archive(p) == archive && now.Sub(known[p.ProductKey].CheckedAt) >= timelineCheck && now.Sub(failed.at[p.ProductKey]) >= timelineRetry {
			due = append(due, p)
		}
	}
	// Short updates run before full listings.
	slices.SortStableFunc(due, func(a, b model.Product) int {
		return known[b.ProductKey].ListedAt.Compare(known[a.ProductKey].ListedAt)
	})
	queue := make(chan model.Product, len(due))
	for _, p := range due {
		queue <- p
	}
	close(queue)
	// A long run of failures means that the archive is down.
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var updated, streak atomic.Int32
	var lastErr error
	var wg sync.WaitGroup
	for range timelineWorkers[archive] {
		wg.Go(func() {
			for p := range queue {
				if ctx.Err() != nil {
					return
				}
				saved, err := i.refreshTimeline(ctx, p, known[p.ProductKey], now)
				if err != nil {
					if ctx.Err() == nil {
						failed.mu.Lock()
						failed.at[p.ProductKey] = now
						lastErr = fmt.Errorf("%s: %w", p.ProductKey, err)
						failed.mu.Unlock()
					}
					if streak.Add(1) >= int32(2*timelineWorkers[archive]) {
						stop()
					}
					continue
				}
				streak.Store(0)
				if saved {
					updated.Add(1)
				}
			}
		})
	}
	wg.Wait()
	return int(updated.Load()), lastErr
}

func (i *Indexer) refreshTimeline(ctx context.Context, p model.Product, old state.Timeline, now time.Time) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Hour)
	defer cancel()
	next := state.Timeline{CheckedAt: now, ListedAt: now}
	if daylist.Archive(p) == daylist.MAAP {
		days, ready, err := i.store.MAAPDays(ctx, p.ProductKey, maapFirstMonth, now)
		if err != nil || !ready {
			return false, err
		}
		next.Days = days
		return true, i.store.SaveTimeline(ctx, p.ProductKey, next)
	}
	first, today := 0, daylist.Day(now)
	if now.Sub(old.ListedAt) < timelineRelist {
		first, next.ListedAt = today-timelineRecentDays, old.ListedAt
	}
	runs, err := i.DayLister.Days(ctx, p, first, today)
	if err != nil {
		return false, err
	}
	next.Days = map[string]daylist.Runs{"": old.Days[""].Update(first, runs)}
	return true, i.store.SaveTimeline(ctx, p.ProductKey, next)
}

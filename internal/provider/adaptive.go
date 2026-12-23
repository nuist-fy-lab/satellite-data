package provider

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

const (
	minQueryGap = 50 * time.Millisecond
	maxQueryGap = 5 * time.Second
	maxQueries  = 20
)

type queryFlow struct {
	mu       sync.Mutex
	wake     chan struct{}
	limit    int
	active   int
	gap      time.Duration
	floor    time.Duration
	last     time.Time
	next     time.Time
	rate     float64
	streak   int
	maxLimit int
}

func newQueryFlow() *queryFlow {
	return &queryFlow{wake: make(chan struct{}), limit: maxQueries, maxLimit: maxQueries, gap: minQueryGap, floor: minQueryGap}
}

func (f *queryFlow) acquire(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		f.mu.Lock()
		wait := time.Until(f.next)
		if f.active < f.limit && wait <= 0 {
			f.active++
			f.last = time.Now()
			f.next = f.last.Add(f.gap)
			f.mu.Unlock()
			return nil
		}
		wake := f.wake
		f.mu.Unlock()
		if wait <= 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-wake:
			}
			continue
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (f *queryFlow) finish(success, count bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active--
	if count {
		f.rate = f.rate * 0.8
		if !success {
			f.rate += 0.2
			f.streak = 0
			if f.rate >= 0.2 {
				f.limit = max(1, f.limit/2)
				f.gap = min(maxQueryGap, max(minQueryGap, f.gap*2))
				if next := time.Now().Add(f.gap); next.After(f.next) {
					f.next = next
				}
			}
		} else {
			f.streak++
			if f.streak >= 8 && f.rate < 0.1 {
				f.limit = min(f.maxLimit, f.limit+1)
				f.gap = max(f.floor, f.gap/2)
				f.streak = 0
			}
		}
	}
	close(f.wake)
	f.wake = make(chan struct{})
}

func (f *queryFlow) reload(maxLimit int, gap time.Duration) {
	maxLimit = max(1, maxLimit)
	gap = max(0, min(maxQueryGap, gap))
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.maxLimit == maxLimit && f.floor == gap {
		return
	}
	// Preserve an active error cooldown when changing unrelated settings.
	if f.limit == f.maxLimit {
		f.limit = maxLimit
	} else {
		f.limit = min(f.limit, maxLimit)
	}
	f.maxLimit = maxLimit
	if f.gap == f.floor {
		f.gap = gap
		f.next = f.last.Add(gap)
	} else {
		f.gap = max(f.gap, gap)
		if next := f.last.Add(gap); next.After(f.next) {
			f.next = next
		}
	}
	f.floor = gap
	close(f.wake)
	f.wake = make(chan struct{})
}

type adaptiveProvider struct {
	Provider
	flow *queryFlow
}

func (p *adaptiveProvider) Collections(ctx context.Context) (items []model.Collection, err error) {
	if err := p.flow.acquire(ctx); err != nil {
		return nil, err
	}
	finished := false
	defer func() {
		if !finished {
			p.flow.finish(false, true)
		}
	}()
	items, err = p.Provider.Collections(ctx)
	finished = true
	p.flow.finish(err == nil, ctx.Err() == nil && !errors.Is(err, ErrUnsupportedCollection))
	if err == nil {
		items = append([]model.Collection(nil), items...)
		for i := range items {
			items[i] = NormalizeCollection(items[i])
		}
	}
	return items, err
}

func (p *adaptiveProvider) Search(ctx context.Context, q model.Query) (items []model.Granule, err error) {
	if err := p.flow.acquire(ctx); err != nil {
		return nil, err
	}
	finished := false
	defer func() {
		if !finished {
			p.flow.finish(false, true)
		}
	}()
	items, err = p.Provider.Search(ctx, q)
	finished = true
	p.flow.finish(err == nil, ctx.Err() == nil && !errors.Is(err, ErrUnsupportedCollection) && !errors.Is(err, ErrOnDemand))
	return items, err
}

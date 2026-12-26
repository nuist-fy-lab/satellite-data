package indexer

import (
	"context"
	"sync"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
)

// Only the fallback search uses this cache. Always consult official_assets
// first so a refreshed local catalogue takes effect immediately.
type archiveDayKey struct {
	collection string
	day        time.Time
}

type archiveDay struct {
	ready   chan struct{}
	expires time.Time
	assets  map[string][]model.Asset
	err     error
}

type archiveDayCache struct {
	mu      sync.Mutex
	entries map[archiveDayKey]*archiveDay
}

func (c *archiveDayCache) lookup(ctx context.Context, p provider.Provider, collection string, day time.Time) (map[string][]model.Asset, error) {
	key := archiveDayKey{collection, day}
	c.mu.Lock()
	now := time.Now()
	if e := c.entries[key]; e != nil && (e.expires.IsZero() || now.Before(e.expires)) {
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-e.ready:
			return e.assets, e.err
		}
	}
	if c.entries == nil {
		c.entries = make(map[archiveDayKey]*archiveDay)
	}
	e := &archiveDay{ready: make(chan struct{})}
	c.entries[key] = e
	c.mu.Unlock()

	queryCtx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	granules, err := p.Search(queryCtx, model.Query{CollectionID: collection, Start: day, End: day.AddDate(0, 0, 1)})
	if err == nil {
		e.assets = make(map[string][]model.Asset, len(granules))
		for _, g := range granules {
			for _, a := range g.Assets {
				e.assets[g.ID] = append(e.assets[g.ID], model.Asset{ID: a.ID, Name: a.Name, URL: a.URL, Size: a.Size})
			}
		}
	}
	e.err = err
	c.mu.Lock()
	defer c.mu.Unlock()
	defer close(e.ready)
	if err != nil {
		delete(c.entries, key)
		return nil, err
	}
	// Expire before the five-minute outbox retry. Never evict an in-flight search.
	e.expires = time.Now().Add(2 * time.Minute)
	if len(c.entries) > 8 {
		oldest := key
		for k, v := range c.entries {
			if !v.expires.IsZero() && v.expires.Before(c.entries[oldest].expires) {
				oldest = k
			}
		}
		delete(c.entries, oldest)
	}
	return e.assets, nil
}

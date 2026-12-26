package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type calendarCapacityResult struct {
	RevisionBytes  map[string]int64 `json:"revision_bytes,omitempty"`
	ArchivedBytes  *int64           `json:"archived_bytes"`
	ArchivePending bool             `json:"archive_pending,omitempty"`
	InFlightBytes  *int64           `json:"in_flight_bytes"`
	InFlightFiles  *int64           `json:"in_flight_files,omitempty"`
	InFlightScope  string           `json:"in_flight_scope,omitempty"`
	Unestimated    int64            `json:"unestimated_files"`
}

type calendarCapacityKey struct {
	product string
	year    int
}

type calendarCapacityRead struct {
	done    chan struct{}
	expires time.Time
	result  calendarCapacityResult
}

type yearCapacityCache struct {
	mu      sync.Mutex
	entries map[calendarCapacityKey]*calendarCapacityRead
	running int
}

func (c *yearCapacityCache) read(ctx context.Context, key calendarCapacityKey, load func(context.Context) calendarCapacityResult) (calendarCapacityResult, bool) {
	c.mu.Lock()
	now := time.Now()
	if entry, ok := c.entries[key]; ok && (entry.expires.IsZero() || entry.expires.After(now)) {
		c.mu.Unlock()
		select {
		case <-entry.done:
			return entry.result, true
		case <-ctx.Done():
			return calendarCapacityResult{}, false
		}
	}
	if c.running >= 2 {
		c.mu.Unlock()
		return calendarCapacityResult{}, false
	}
	if c.entries == nil {
		c.entries = make(map[calendarCapacityKey]*calendarCapacityRead)
	}
	if len(c.entries) >= 512 {
		for k, entry := range c.entries {
			if !entry.expires.IsZero() {
				delete(c.entries, k)
				break
			}
		}
	}
	entry := &calendarCapacityRead{done: make(chan struct{})}
	c.entries[key] = entry
	c.running++
	c.mu.Unlock()

	// Keep a shared read alive if one viewer navigates away.
	loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	entry.result = load(loadCtx)
	cancel()

	c.mu.Lock()
	c.running--
	ttl := time.Minute
	if entry.result.InFlightBytes == nil {
		ttl = 10 * time.Second
	}
	entry.expires = time.Now().Add(ttl)
	close(entry.done)
	c.mu.Unlock()
	return entry.result, true
}

func (c *yearCapacityCache) peek(key calendarCapacityKey) (calendarCapacityResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || entry.expires.IsZero() || !entry.expires.After(time.Now()) {
		return calendarCapacityResult{}, false
	}
	return entry.result, true
}

func (s *Server) panelCapacity(ctx context.Context, product string, year int, allowFetch bool) (*calendarCapacityResult, bool) {
	result := calendarCapacityResult{
		RevisionBytes: s.store.CachedRevisionBytes(product, year),
	}
	result.ArchivedBytes, result.ArchivePending = s.store.CachedCalendarArchiveBytes(product, year)
	deferred := false
	if s.downloader != nil {
		key := calendarCapacityKey{product, year}
		if cached, ok := s.yearCapacity.peek(key); ok {
			result.InFlightBytes = cached.InFlightBytes
			result.InFlightFiles = cached.InFlightFiles
			result.InFlightScope = cached.InFlightScope
			result.Unestimated = cached.Unestimated
		} else if allowFetch {
			fetched, ok := s.yearCapacity.read(ctx, key, func(ctx context.Context) calendarCapacityResult {
				var out calendarCapacityResult
				reserved, err := s.downloader.ReservedCapacity(ctx, product, year)
				if err == nil {
					out.InFlightBytes, out.Unestimated = s.store.EstimateReservedCapacity(product, reserved.KnownBytes, reserved.UnsizedFiles)
					out.InFlightFiles = &reserved.Files
					out.InFlightScope = "product_year_tasks"
				}
				return out
			})
			if ok {
				result.InFlightBytes = fetched.InFlightBytes
				result.InFlightFiles = fetched.InFlightFiles
				result.InFlightScope = fetched.InFlightScope
				result.Unestimated = fetched.Unestimated
			} else {
				deferred = true
			}
		} else {
			deferred = true
		}
	}
	return &result, deferred
}

func (s *Server) calendarCapacity(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	product := strings.TrimSpace(r.URL.Query().Get("product"))
	year, err := strconv.Atoi(r.URL.Query().Get("year"))
	if err != nil || year < 1970 || year > 2100 || product == "" {
		writeError(w, http.StatusBadRequest, errors.New("invalid capacity selection"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if products, err := s.store.DownloadTaskProductsByKey(ctx, []string{product}); err != nil || len(products) == 0 {
		writeError(w, http.StatusNotFound, errors.New("unknown product"))
		return
	}
	key := calendarCapacityKey{product, year}
	result, ok := s.yearCapacity.read(ctx, key, func(ctx context.Context) calendarCapacityResult {
		var out calendarCapacityResult
		reserved, err := s.downloader.ReservedCapacity(ctx, product, year)
		if err == nil {
			out.InFlightBytes, out.Unestimated = s.store.EstimateReservedCapacity(product, reserved.KnownBytes, reserved.UnsizedFiles)
			out.InFlightFiles = &reserved.Files
			out.InFlightScope = "product_year_tasks"
		}
		return out
	})
	if !ok {
		result = calendarCapacityResult{}
	}
	result.RevisionBytes = s.store.CachedRevisionBytes(product, year)
	result.ArchivedBytes, result.ArchivePending = s.store.CachedCalendarArchiveBytes(product, year)
	writeJSON(w, http.StatusOK, result)
}

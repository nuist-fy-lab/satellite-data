package state

import (
	"context"
	"fmt"
	"strings"
	"time"
)

type archiveCapacityYear struct {
	product string
	year    int
}

type archiveCapacityTotal struct {
	byRevision map[string]int64
	bytes      int64
	revision   string
	checkedAt  time.Time
}

// CachedCalendarArchiveBytes serves a snapshot without reading the archive
// index or scheduling work. A nil value means the first total is pending.
func (s *Store) CachedCalendarArchiveBytes(product string, year int) (*int64, bool) {
	s.archiveCapacityMu.RLock()
	defer s.archiveCapacityMu.RUnlock()
	if s.archiveCapacityYears == nil {
		return nil, true
	}
	key := archiveCapacityYear{product, year}
	if _, tracked := s.archiveCapacityYears[key]; !tracked {
		var zero int64
		return &zero, false
	}
	total, ready := s.archiveCapacity[key]
	if !ready {
		return nil, true
	}
	return &total.bytes, false
}

// CachedRevisionBytes returns an immutable per-edition snapshot for one product year.
func (s *Store) CachedRevisionBytes(product string, year int) map[string]int64 {
	s.archiveCapacityMu.RLock()
	defer s.archiveCapacityMu.RUnlock()
	return s.archiveCapacity[archiveCapacityYear{product, year}].byRevision
}

func (s *Store) calendarCapacityTotal(ctx context.Context, key archiveCapacityYear) (archiveCapacityTotal, error) {
	if !strings.HasPrefix(key.product, "earthcare:") {
		bytes, err := s.CalendarArchivedBytes(ctx, key.product, key.year)
		return archiveCapacityTotal{bytes: bytes}, err
	}
	start := time.Date(key.year, 1, 1, 0, 0, 0, 0, time.UTC)
	rows, err := s.db.QueryContext(ctx, `WITH local AS (`+archivedEarthCAREItems+`
     AND l.product_key=? AND l.slot_ts>=? AND l.slot_ts<? AND l.size>0),
     files AS (SELECT path,max(size) AS bytes,max(`+archivedEarthCARECode+`) AS code
               FROM local GROUP BY path)
     SELECT code,sum(bytes) FROM files GROUP BY code`, key.product, start.Format(time.DateOnly), start.AddDate(1, 0, 0).Format(time.DateOnly))
	if err != nil {
		return archiveCapacityTotal{}, err
	}
	defer rows.Close()
	total := archiveCapacityTotal{byRevision: make(map[string]int64)}
	for rows.Next() {
		var code string
		var size int64
		if err := rows.Scan(&code, &size); err != nil {
			return archiveCapacityTotal{}, err
		}
		total.bytes += size
		if code != "" {
			total.byRevision[code] = size
		}
	}
	return total, rows.Err()
}

// RefreshCalendarArchiveCapacity is called by the indexer independently of
// viewers. Discovery seeks to the next year for each product. The day-summary
// revision changes in the same transaction as archive-slot reconciliation.
func (s *Store) RefreshCalendarArchiveCapacity(ctx context.Context) (int, error) {
	if !s.archiveCapacityRefreshing.CompareAndSwap(false, true) {
		return 0, nil
	}
	defer s.archiveCapacityRefreshing.Store(false)
	readCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	work, err := s.calendarArchiveCapacityYears(readCtx)
	cancel()
	if err != nil {
		return 0, err
	}
	tracked := make(map[archiveCapacityYear]struct{}, len(work))
	for _, item := range work {
		tracked[item.key] = struct{}{}
	}
	s.archiveCapacityMu.Lock()
	s.archiveCapacityYears = tracked
	if s.archiveCapacity == nil {
		s.archiveCapacity = make(map[archiveCapacityYear]archiveCapacityTotal, len(work))
	}
	for key := range s.archiveCapacity {
		if _, exists := tracked[key]; !exists {
			delete(s.archiveCapacity, key)
		}
	}
	s.archiveCapacityMu.Unlock()

	updated := 0
	var refreshErr error
	for _, item := range work {
		if ctx.Err() != nil {
			return updated, ctx.Err()
		}
		s.archiveCapacityMu.RLock()
		total, ready := s.archiveCapacity[item.key]
		s.archiveCapacityMu.RUnlock()
		if ready && total.revision == item.revision && time.Since(total.checkedAt) < 12*time.Hour {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		total, err := s.calendarCapacityTotal(readCtx, item.key)
		cancel()
		if err != nil {
			refreshErr = fmt.Errorf("%s/%d: %w", item.key.product, item.key.year, err)
			continue
		}
		s.archiveCapacityMu.Lock()
		total.revision, total.checkedAt = item.revision, time.Now()
		s.archiveCapacity[item.key] = total
		s.archiveCapacityMu.Unlock()
		updated++
	}
	return updated, refreshErr
}

type archiveCapacityWork struct {
	key      archiveCapacityYear
	revision string
}

func (s *Store) calendarArchiveCapacityYears(ctx context.Context) ([]archiveCapacityWork, error) {
	rows, err := s.db.QueryContext(ctx, `
		WITH RECURSIVE archived(product_key, slot_ts) AS (
			SELECT p.product_key, (SELECT l.slot_ts FROM local_slots l
				WHERE l.product_key=p.product_key AND l.state='ok' AND l.slot_ts>='1970-01-01'
				  AND l.slot_ts<'2101-01-01' ORDER BY l.slot_ts LIMIT 1)
			FROM products p
			UNION ALL
			SELECT a.product_key, (SELECT l.slot_ts FROM local_slots l
				WHERE l.product_key=a.product_key AND l.state='ok' AND l.slot_ts<'2101-01-01'
				  AND l.slot_ts>=CAST(CAST(substr(a.slot_ts,1,4) AS INTEGER)+1 AS TEXT)||'-01-01'
				ORDER BY l.slot_ts LIMIT 1)
			FROM archived a WHERE a.slot_ts IS NOT NULL
		)
		SELECT a.product_key, CAST(substr(a.slot_ts,1,4) AS INTEGER) AS year,
		       COALESCE((SELECT MAX(d.updated_at) FROM day_summary d
		         WHERE d.product_key=a.product_key
		           AND d.day>=substr(a.slot_ts,1,4)||'-01-01'
		           AND d.day<CAST(CAST(substr(a.slot_ts,1,4) AS INTEGER)+1 AS TEXT)||'-01-01'), '') AS revision
		FROM archived a WHERE a.slot_ts IS NOT NULL ORDER BY year DESC, revision DESC, a.product_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var work []archiveCapacityWork
	for rows.Next() {
		var item archiveCapacityWork
		if err := rows.Scan(&item.key.product, &item.key.year, &item.revision); err != nil {
			return nil, err
		}
		work = append(work, item)
	}
	return work, rows.Err()
}

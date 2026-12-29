package state

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/maapbaseline"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/earthcare"
)

// Someone is waiting on these days. ClaimBatch serves this level first.
const previewIndexPriority = 250

// EarthCARE launched on 2024-05-28. No catalogue search is useful before it.
const earthcareFirstDay = "2024-05-28"

// maapKeys lists the collections consulted by one preview.
func (s *Store) maapKeys(ctx context.Context, key string, related bool) ([]string, error) {
	keys := []string{key}
	if !related {
		return keys, nil
	}
	family := earthcare.CollectionFamily(key)
	if family == "" {
		return nil, errors.New("此产品不支持关联集合")
	}
	products, err := s.DownloadTaskProducts(ctx)
	if err != nil {
		return nil, err
	}
	for _, product := range products {
		if product.ProductKey != key && earthcare.CollectionFamily(product.ProductKey) == family {
			keys = append(keys, product.ProductKey)
		}
	}
	return keys, nil
}

// QueueMAAPPreview asks the official indexer for the days a preview cannot
// answer yet. The catalogue listing normally answers all of them, so this only
// matters until a month is listed. Background indexing only follows the local archive range, so
// any other date is filled on demand. Days indexed within a month of their
// observation are rechecked daily because products are published late.
// Existing work keeps its state and failure backoff.
func (s *Store) QueueMAAPPreview(ctx context.Context, key string, related bool, from, until, now time.Time) (maapbaseline.Indexing, error) {
	var progress maapbaseline.Indexing
	if maapType(key) == "" {
		return progress, nil
	}
	first, _ := time.Parse(time.DateOnly, earthcareFirstDay)
	if from = dayFloor(from); from.Before(first) {
		from = first
	}
	if ceiling := dayFloor(now).AddDate(0, 0, 1); until.After(ceiling) {
		until = ceiling
	}
	if !from.Before(until) {
		return progress, nil
	}
	keys, err := s.maapKeys(ctx, key, related)
	if err != nil {
		return progress, err
	}
	listed, err := s.maapCoverage(ctx, now)
	if err != nil {
		return progress, err
	}
	pending, failed := map[string]bool{}, map[string]bool{}
	for _, product := range keys {
		if err := s.queueMAAPDays(ctx, product, from, until, now, listed, pending, failed); err != nil {
			return progress, err
		}
	}
	for day := range failed {
		if !pending[day] {
			progress.Failed++
		}
	}
	progress.Pending = len(pending)
	return progress, nil
}

func (s *Store) queueMAAPDays(ctx context.Context, product string, from, until, now time.Time, listed maapCoverage, pending, failed map[string]bool) error {
	last := dayFloor(until.Add(-time.Nanosecond)).AddDate(0, 0, 1)
	bounds := []any{product, from.Format(time.DateOnly), last.Format(time.DateOnly)}
	settled := map[string]bool{}
	open := false
	for at := from; at.Before(last); at = at.AddDate(0, 0, 1) {
		covered := listed.has(product, at)
		settled[at.Format(time.DateOnly)] = covered
		open = open || !covered
	}
	if !open {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT day,refreshed_at FROM official_days WHERE product_key=? AND day>=? AND day<?`, bounds...)
	if err != nil {
		return err
	}
	if err := scanRows(rows, func() error {
		var day, refreshed string
		if err := rows.Scan(&day, &refreshed); err != nil {
			return err
		}
		observed, dayErr := time.Parse(time.DateOnly, day)
		stamp, stampErr := time.Parse(time.RFC3339Nano, refreshed)
		settled[day] = settled[day] || dayErr == nil && stampErr == nil &&
			(now.Sub(stamp) < 24*time.Hour || !stamp.Before(observed.AddDate(0, 0, 30)))
		return nil
	}); err != nil {
		return err
	}
	queued := map[string]bool{}
	rows, err = s.db.QueryContext(ctx, `SELECT day,state,priority,failure_count,next_attempt_ns FROM official_work WHERE product_key=? AND day>=? AND day<?`, bounds...)
	if err != nil {
		return err
	}
	if err := scanRows(rows, func() error {
		var day, state string
		var priority, failures int
		var next int64
		if err := rows.Scan(&day, &state, &priority, &failures, &next); err != nil {
			return err
		}
		if settled[day] {
			return nil
		}
		if state != "running" && failures > 0 && next > now.UnixNano() {
			failed[day] = true
			queued[day] = true
			return nil
		}
		pending[day] = true
		queued[day] = state == "running" || priority >= previewIndexPriority
		return nil
	}); err != nil {
		return err
	}
	stamp := now.UTC().Format(time.RFC3339Nano)
	var values []string
	var args []any
	flush := func() error {
		if len(values) == 0 {
			return nil
		}
		_, err := s.writer.ExecContext(ctx, `INSERT INTO official_work(product_key,day,state,priority,requested_at,updated_at) VALUES `+
			strings.Join(values, ",")+` ON CONFLICT(product_key,day) DO UPDATE SET priority=excluded.priority
			WHERE official_work.priority<excluded.priority`, args...)
		values, args = values[:0], args[:0]
		return err
	}
	for at := from; at.Before(last); at = at.AddDate(0, 0, 1) {
		day := at.Format(time.DateOnly)
		if settled[day] || queued[day] {
			continue
		}
		pending[day] = true
		values = append(values, "(?,?,'pending',?,?,?)")
		args = append(args, product, day, previewIndexPriority, stamp, stamp)
		if len(values) == 200 {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}

func scanRows(rows *sql.Rows, each func() error) error {
	defer rows.Close()
	for rows.Next() {
		if err := each(); err != nil {
			return err
		}
	}
	return rows.Err()
}

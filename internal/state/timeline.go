package state

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/daylist"
)

// One row per product holds the days its official archive has, by processing
// baseline for EarthCARE and under "" for everything else.
const timelineSchema = `
CREATE TABLE IF NOT EXISTS product_timelines (
  product_key TEXT PRIMARY KEY,
  days TEXT NOT NULL,
  checked_at TEXT NOT NULL,
  listed_at TEXT NOT NULL
);
`

type Timeline struct {
	Days map[string]daylist.Runs
	// CheckedAt is the last look at the recent days, ListedAt the last look at
	// the whole archive.
	CheckedAt, ListedAt time.Time
}

func (s *Store) Timelines(ctx context.Context) (map[string]Timeline, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT product_key,days,checked_at,listed_at FROM product_timelines`)
	if err != nil {
		return nil, err
	}
	out := map[string]Timeline{}
	return out, scanRows(rows, func() error {
		var product, days, checked, listed string
		if err := rows.Scan(&product, &days, &checked, &listed); err != nil {
			return err
		}
		var packed map[string][]int
		t := Timeline{Days: map[string]daylist.Runs{}}
		err := json.Unmarshal([]byte(days), &packed)
		for code, runs := range packed {
			t.Days[code] = daylist.Unpack(runs)
		}
		var checkErr, listErr error
		t.CheckedAt, checkErr = time.Parse(time.RFC3339, checked)
		t.ListedAt, listErr = time.Parse(time.RFC3339, listed)
		out[product] = t
		return errors.Join(err, checkErr, listErr)
	})
}

func (s *Store) SaveTimeline(ctx context.Context, product string, t Timeline) error {
	packed := map[string][]int{}
	for code, runs := range t.Days {
		packed[code] = runs.Pack()
	}
	days, err := json.Marshal(packed)
	if err != nil {
		return err
	}
	_, err = s.writer.ExecContext(ctx, `INSERT INTO product_timelines(product_key,days,checked_at,listed_at) VALUES(?,?,?,?)
		ON CONFLICT(product_key) DO UPDATE SET days=excluded.days,checked_at=excluded.checked_at,listed_at=excluded.listed_at`,
		product, string(days), t.CheckedAt.UTC().Format(time.RFC3339), t.ListedAt.UTC().Format(time.RFC3339))
	return err
}

// MAAPDays summarises the EarthCARE listing of one product. It reports false
// until every month of the collection has been listed.
func (s *Store) MAAPDays(ctx context.Context, product string, first, now time.Time) (map[string]daylist.Runs, bool, error) {
	months, err := s.MAAPListingMonths(ctx)
	if err != nil {
		return nil, false, err
	}
	collection, _, _ := strings.Cut(strings.TrimPrefix(product, "earthcare:"), ":")
	for month := first; !month.After(now); month = month.AddDate(0, 1, 0) {
		if _, ok := months[collection][month.Format(monthLayout)]; !ok {
			return nil, false, nil
		}
	}
	byCode := map[string]map[int]bool{}
	if err := s.maapListed(ctx, product, first, now, func(observation, code string) {
		at, err := time.Parse(time.DateOnly, observation[:min(len(observation), len(time.DateOnly))])
		if err != nil {
			return
		}
		if byCode[code] == nil {
			byCode[code] = map[int]bool{}
		}
		byCode[code][daylist.Day(at)] = true
	}); err != nil {
		return nil, false, err
	}
	out := map[string]daylist.Runs{}
	for code, days := range byCode {
		out[code] = daylist.FromDays(days)
	}
	return out, true, nil
}

// ArchivedDays returns the days with local files, by product and, for
// EarthCARE, processing baseline.
func (s *Store) ArchivedDays(ctx context.Context) (map[string]map[string]daylist.Runs, error) {
	rows, err := s.db.QueryContext(ctx, `WITH local AS (`+archivedEarthCAREItems+`)
		SELECT DISTINCT product_key,`+archivedEarthCARECode+`,day FROM local
		UNION ALL
		SELECT d.product_key,'',d.day FROM day_summary d JOIN products p ON p.product_key=d.product_key
		WHERE d.local_ok_count>0 AND p.source_id<>'earthcare'`)
	if err != nil {
		return nil, err
	}
	days := map[string]map[string]map[int]bool{}
	if err := scanRows(rows, func() error {
		var product, code, day string
		if err := rows.Scan(&product, &code, &day); err != nil {
			return err
		}
		at, err := time.Parse(time.DateOnly, day)
		if err != nil {
			return nil
		}
		if days[product] == nil {
			days[product] = map[string]map[int]bool{}
		}
		if days[product][code] == nil {
			days[product][code] = map[int]bool{}
		}
		days[product][code][daylist.Day(at)] = true
		return nil
	}); err != nil {
		return nil, err
	}
	out := map[string]map[string]daylist.Runs{}
	for product, codes := range days {
		out[product] = map[string]daylist.Runs{}
		for code, set := range codes {
			out[product][code] = daylist.FromDays(set)
		}
	}
	return out, nil
}

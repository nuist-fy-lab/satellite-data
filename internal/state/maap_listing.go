package state

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/maapbaseline"
)

// The listing holds the start time, orbit frame and baseline of every item in
// the MAAP collections, one compressed row per product and month. It answers
// baseline previews without waiting for the per-day asset index.
const maapListingSchema = `
CREATE TABLE IF NOT EXISTS maap_listings (
  product_key TEXT NOT NULL,
  month TEXT NOT NULL,
  items BLOB NOT NULL,
  PRIMARY KEY(product_key,month)
);
CREATE TABLE IF NOT EXISTS maap_listing_months (
  collection TEXT NOT NULL,
  month TEXT NOT NULL,
  matched INTEGER NOT NULL,
  checked_at TEXT NOT NULL,
  PRIMARY KEY(collection,month)
);
`

const monthLayout = "2006-01"

// A checked month also answers for the day after the check. New files take
// over an hour to appear, and the next check is due well before that.
const maapListingValid = 24 * time.Hour

type MAAPMonth struct {
	Collection string
	Month      time.Time
	Matched    int
	CheckedAt  time.Time
}

// MAAPListingMonths returns the listed months by collection and "2006-01".
func (s *Store) MAAPListingMonths(ctx context.Context) (map[string]map[string]MAAPMonth, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT collection,month,matched,checked_at FROM maap_listing_months`)
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]MAAPMonth{}
	return out, scanRows(rows, func() error {
		var m MAAPMonth
		var month, checked string
		if err := rows.Scan(&m.Collection, &month, &m.Matched, &checked); err != nil {
			return err
		}
		var monthErr, checkErr error
		m.Month, monthErr = time.Parse(monthLayout, month)
		m.CheckedAt, checkErr = time.Parse(time.RFC3339Nano, checked)
		if err := errors.Join(monthErr, checkErr); err != nil {
			return err
		}
		if out[m.Collection] == nil {
			out[m.Collection] = map[string]MAAPMonth{}
		}
		out[m.Collection][month] = m
		return nil
	})
}

// ConfirmMAAPMonth records that a listed month is unchanged.
func (s *Store) ConfirmMAAPMonth(ctx context.Context, m MAAPMonth) error {
	_, err := s.writer.ExecContext(ctx, `UPDATE maap_listing_months SET checked_at=? WHERE collection=? AND month=? AND matched=?`,
		m.CheckedAt.UTC().Format(time.RFC3339Nano), m.Collection, m.Month.Format(monthLayout), m.Matched)
	return err
}

// SaveMAAPMonth replaces every product of one collection and month.
func (s *Store) SaveMAAPMonth(ctx context.Context, m MAAPMonth, items []maapbaseline.Item) error {
	byProduct := map[string][]maapbaseline.Item{}
	for _, item := range items {
		byProduct[item.Product] = append(byProduct[item.Product], item)
	}
	prefix, month := "earthcare:"+m.Collection+":", m.Month.Format(monthLayout)
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM maap_listings WHERE month=? AND substr(product_key,1,?)=?`, month, len(prefix), prefix); err != nil {
		return err
	}
	for product, items := range byProduct {
		packed, err := packMAAPItems(items)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO maap_listings(product_key,month,items) VALUES(?,?,?)`, prefix+product, month, packed); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO maap_listing_months(collection,month,matched,checked_at) VALUES(?,?,?,?)
		ON CONFLICT(collection,month) DO UPDATE SET matched=excluded.matched,checked_at=excluded.checked_at`,
		m.Collection, month, m.Matched, m.CheckedAt.UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return tx.Commit()
}

// One line per item: "2026-01-02T03:04:05Z/12055C BC".
func packMAAPItems(items []maapbaseline.Item) ([]byte, error) {
	var buf bytes.Buffer
	zip := gzip.NewWriter(&buf)
	for _, item := range items {
		if _, err := zip.Write([]byte(item.Observation + " " + item.Code + "\n")); err != nil {
			return nil, err
		}
	}
	err := zip.Close()
	return buf.Bytes(), err
}

// maapCoverage tells which product days the listing answers.
type maapCoverage struct {
	months map[string]map[string]MAAPMonth
	today  time.Time
}

func (s *Store) maapCoverage(ctx context.Context, now time.Time) (maapCoverage, error) {
	months, err := s.MAAPListingMonths(ctx)
	return maapCoverage{months, dayFloor(now)}, err
}

func (c maapCoverage) has(product string, day time.Time) bool {
	collection, _, _ := strings.Cut(strings.TrimPrefix(product, "earthcare:"), ":")
	m, ok := c.months[collection][day.Format(monthLayout)]
	return ok && !day.After(c.today) && day.Before(m.CheckedAt.Add(maapListingValid))
}

// maapListed reads the listed items of one product. The caller drops days
// that the listing does not cover.
func (s *Store) maapListed(ctx context.Context, product string, from, last time.Time, each func(observation, code string)) error {
	rows, err := s.db.QueryContext(ctx, `SELECT items FROM maap_listings WHERE product_key=? AND month>=? AND month<=?`,
		product, from.Format(monthLayout), last.Format(monthLayout))
	if err != nil {
		return err
	}
	return scanRows(rows, func() error {
		var packed []byte
		if err := rows.Scan(&packed); err != nil {
			return err
		}
		zip, err := gzip.NewReader(bytes.NewReader(packed))
		if err != nil {
			return err
		}
		lines := bufio.NewScanner(zip)
		for lines.Scan() {
			observation, code, ok := strings.Cut(lines.Text(), " ")
			if !ok {
				return errors.New("invalid MAAP listing")
			}
			each(observation, code)
		}
		return lines.Err()
	})
}

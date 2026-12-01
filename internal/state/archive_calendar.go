package state

import (
	"context"
	"errors"
	"strings"
	"time"
)

type CalendarProductSpans struct {
	Product string `json:"product"`
	// Each span is [first UTC day of year, exclusive end, status code].
	// Ordinals start at zero. See calendarStatusCodes for the wire encoding.
	Spans [][3]int `json:"spans"`
}

func (row *CalendarProductSpans) addDay(ordinal, code int) {
	if count := len(row.Spans); count > 0 {
		last := &row.Spans[count-1]
		if last[1] == ordinal && last[2] == code {
			last[1]++
			return
		}
	}
	row.Spans = append(row.Spans, [3]int{ordinal, ordinal + 1, code})
}

// VisitArchiveCalendar visits only products and UTC days with at least one
// valid local file. It jumps to the next day using the slot index, so a dense
// archive does not require reading all its files or scheduling official work.
func (s *Store) VisitArchiveCalendar(ctx context.Context, sources []string, year int, visit func(CalendarProductSpans) error) error {
	if year < 1970 || year > 2100 || len(sources) == 0 {
		return errors.New("invalid archive calendar selection")
	}
	end := time.Date(year+1, time.January, 1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
	start := time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
	args := make([]any, 0, len(sources)+3)
	args = append(args, start, end)
	for _, source := range sources {
		args = append(args, source)
	}
	args = append(args, end)
	rows, err := s.db.QueryContext(ctx, `
		WITH RECURSIVE archived(product_key, slot_ts) AS (
			SELECT p.product_key, (SELECT l.slot_ts FROM local_slots l
				WHERE l.product_key=p.product_key AND l.state='ok' AND l.slot_ts>=? AND l.slot_ts<?
				ORDER BY l.slot_ts LIMIT 1)
			FROM products p WHERE p.source_id IN (`+strings.Repeat("?,", len(sources)-1)+`?)
			UNION ALL
			SELECT a.product_key, (SELECT l.slot_ts FROM local_slots l
				WHERE l.product_key=a.product_key AND l.state='ok'
				  AND l.slot_ts>substr(a.slot_ts,1,10)||'Z' AND l.slot_ts<?
				ORDER BY l.slot_ts LIMIT 1)
			FROM archived a WHERE a.slot_ts IS NOT NULL
		)
		SELECT a.product_key,substr(a.slot_ts,1,10),COALESCE(d.status,'partial')
		FROM archived a LEFT JOIN day_summary d ON d.product_key=a.product_key AND d.day=substr(a.slot_ts,1,10)
		WHERE a.slot_ts IS NOT NULL ORDER BY a.product_key,a.slot_ts`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var current CalendarProductSpans
	for rows.Next() {
		var product, day, status string
		if err := rows.Scan(&product, &day, &status); err != nil {
			return err
		}
		at, err := time.Parse(time.DateOnly, day)
		if err != nil {
			return err
		}
		if current.Product != product {
			if len(current.Spans) > 0 {
				if err := visit(current); err != nil {
					return err
				}
			}
			current = CalendarProductSpans{Product: product}
		}
		current.addDay(at.YearDay()-1, archiveCalendarStatus(status))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(current.Spans) > 0 {
		return visit(current)
	}
	return nil
}

func archiveCalendarStatus(status string) int {
	if code := calendarStatusCodes[status]; code <= 4 {
		return code
	}
	return calendarStatusCodes["partial"]
}

func (s *Store) CalendarArchivedBytes(ctx context.Context, product string, year int) (int64, error) {
	start := time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC)
	var bytes int64
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(size),0) FROM (
			SELECT MAX(size) AS size FROM local_slots WHERE product_key=?
			  AND slot_ts>=? AND slot_ts<? AND state='ok' AND size>0
			GROUP BY path
		) AS files`, product, start.Format(time.DateOnly), start.AddDate(1, 0, 0).Format(time.DateOnly)).Scan(&bytes)
	return bytes, err
}

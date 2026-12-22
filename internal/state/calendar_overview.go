package state

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"
)

const calendarIndexingFlag = 16

// The first five codes are also used by the archive-only endpoint.
var calendarStatusCodes = map[string]int{
	"partial": 0, "complete": 1, "complete_official_gap": 2,
	"hourly_complete": 3, "hourly_complete_official_gap": 4,
	"missing": 5, "processing": 6, "official_missing": 7,
	"error": 8, "unknown": 9, "downloading": 10,
}

// VisitCalendarOverview returns compact day statuses for a source family in
// two bounded reads, without starting official indexing for any product.
func (s *Store) VisitCalendarOverview(ctx context.Context, sources []string, year int, visit func(CalendarProductSpans) error) error {
	if year < 1970 || year > 2100 || len(sources) == 0 {
		return errors.New("invalid calendar overview selection")
	}
	start := time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(1, 0, 0)
	daysInYear := end.AddDate(0, 0, -1).YearDay()
	chosen := `SELECT product_key FROM products WHERE source_id IN (` + strings.Repeat("?,", len(sources)-1) + `?)`
	args := make([]any, 0, len(sources)+6)
	for _, source := range sources {
		args = append(args, source)
	}
	intents, err := s.calendarDownloadIntents(ctx, `collection_id IN (`+chosen+`)`, args, "", "", start, end)
	if err != nil {
		return err
	}
	first, last := start.Format(time.DateOnly), end.Format(time.DateOnly)
	rows, err := s.db.QueryContext(ctx, `
		WITH chosen AS (`+chosen+`),
		summary AS (
			SELECT s.product_key,s.day,s.status,s.official_count,s.missing_count
			FROM chosen c JOIN day_summary s ON s.product_key=c.product_key
			WHERE s.day>=? AND s.day<?
		), records AS (
			SELECT product_key,day,status,official_count,missing_count,0 AS indexing,0 AS local_status FROM summary
			UNION ALL
			SELECT w.product_key,w.day,'',0,0,1,0 FROM chosen c JOIN official_work w ON w.product_key=c.product_key
			WHERE w.day>=? AND w.day<?
			UNION ALL
			SELECT l.product_key,substr(l.slot_ts,1,10),'',0,0,0,
			       max(CASE l.state WHEN 'error' THEN 3 WHEN 'processing' THEN 2 ELSE 1 END)
			FROM chosen c JOIN local_slots l ON l.product_key=c.product_key
			LEFT JOIN summary s ON s.product_key=l.product_key AND s.day=substr(l.slot_ts,1,10)
			WHERE (s.day IS NULL OR s.status IN ('unknown','missing')) AND l.state IN ('ok','processing','error')
			  AND substr(l.slot_ts,1,10)>=? AND substr(l.slot_ts,1,10)<?
			GROUP BY l.product_key,substr(l.slot_ts,1,10)
		)
		SELECT product_key,day,max(status) AS status,max(official_count) AS official_count,
		       max(missing_count) AS missing_count,max(indexing) AS indexing,max(local_status) AS local_status
		FROM records GROUP BY product_key,day ORDER BY product_key,day`, append(args, first, last, first, last, first, last)...)
	if err != nil {
		return err
	}
	defer rows.Close()

	var product string
	days := make(map[int]int)
	emit := func(key string) error {
		for day, intent := range intents[key] {
			at, err := time.Parse(time.DateOnly, day)
			if err != nil {
				return err
			}
			ordinal := at.YearDay() - 1
			if _, exists := days[ordinal]; !exists && intent.hasSelection() {
				days[ordinal] = overviewDayCode("unknown", 0, 0, 0, 0, intent)
			}
		}
		delete(intents, key)
		row := CalendarProductSpans{Product: key}
		for day := 0; day < daysInYear; day++ {
			if code, exists := days[day]; exists {
				row.addDay(day, code)
			}
		}
		clear(days)
		if len(row.Spans) > 0 {
			return visit(row)
		}
		return nil
	}
	for rows.Next() {
		var key, day, status string
		var official, missing, indexing, local int
		if err := rows.Scan(&key, &day, &status, &official, &missing, &indexing, &local); err != nil {
			return err
		}
		if product != "" && key != product {
			if err := emit(product); err != nil {
				return err
			}
		}
		product = key
		at, err := time.Parse(time.DateOnly, day)
		if err != nil {
			return err
		}
		days[at.YearDay()-1] = overviewDayCode(status, official, missing, indexing, local, intents[key][day])
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if product != "" {
		if err := emit(product); err != nil {
			return err
		}
	}
	keys := make([]string, 0, len(intents))
	for key := range intents {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if err := emit(key); err != nil {
			return err
		}
	}
	return nil
}

func overviewDayCode(status string, official, missing, indexing, local int, intent *calendarDownloadIntent) int {
	if status == "" || (local != 0 && (status == "unknown" || status == "missing")) {
		status = [...]string{"unknown", "partial", "processing", "error"}[local]
	}
	if status == "missing" && indexing != 0 && official == 0 {
		status = "unknown"
	}
	if intent.hasSelection() &&
		status != "complete" && status != "complete_official_gap" && status != "error" && status != "official_missing" &&
		(missing > 0 || official == 0 || status == "processing") {
		status = "processing"
		if intent.transferring {
			status = "downloading"
		}
	}
	code, known := calendarStatusCodes[status]
	if !known {
		code = calendarStatusCodes["unknown"]
	}
	if indexing != 0 {
		code |= calendarIndexingFlag
	}
	return code
}

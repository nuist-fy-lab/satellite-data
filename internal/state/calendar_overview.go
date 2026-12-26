package state

import (
	"context"
	"errors"
	"fmt"
	"slices"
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

// CalendarOverviewRevisions checks compact day tables before repeating the
// expensive local slot aggregation. A periodic reconciliation covers writes
// that have not yet reached these tables.
func (s *Store) CalendarOverviewRevisions(ctx context.Context, sources []string, year int) (map[string]string, error) {
	if year < 1970 || year > 2100 || len(sources) == 0 {
		return nil, errors.New("invalid calendar overview selection")
	}
	start := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(1, 0, 0)
	first, last := start.Format(time.DateOnly), end.Format(time.DateOnly)
	args := make([]any, 0, len(sources)+10)
	for _, source := range sources {
		args = append(args, source)
	}
	parts := make([]string, 0, 8)
	for i, table := range []string{"day_summary", "official_days", "archive_day_cursor", "official_work"} {
		stamp := []string{"updated_at", "refreshed_at", "updated_at", "updated_at"}[i]
		parts = append(parts, fmt.Sprintf("SELECT t.product_key,%d AS kind,count(*) AS n,COALESCE(max(t.%s),'') AS stamp FROM %s t JOIN chosen c ON c.product_key=t.product_key WHERE t.day>=? AND t.day<? GROUP BY t.product_key", i, stamp, table))
		args = append(args, first, last)
	}
	parts = append(parts, `SELECT collection_id,4,count(*),COALESCE(max(updated_at),'') FROM download_requests JOIN chosen c ON c.product_key=collection_id
 WHERE state IN ('pending','discovering','retry_wait','transferring','waiting_auth') AND start_ts<? AND end_ts>? GROUP BY collection_id`)
	args = append(args, formatTime(end), formatTime(start))
	parts = append(parts, `SELECT '' AS product_key,5 AS kind,1 AS n,COALESCE(fingerprint,'') || '|' || COALESCE(scanned_at,'') AS stamp FROM local_scan_state WHERE id=1`)
	if slices.Contains(sources, "earthcare") {
		parts = append(parts, earthcareArchiveRevisionParts()...)
	}
	query := "WITH chosen AS (SELECT product_key FROM products WHERE source_id IN (" + strings.Repeat("?,", len(sources)-1) + "?)) " + strings.Join(parts, " UNION ALL ") + " ORDER BY 1,2"
	return s.queryCalendarRevisions(ctx, query, args)
}

// CalendarProductRevisions checks compact day and cache tables for an explicit
// set of product keys before repeating yearly queries.
func (s *Store) CalendarProductRevisions(ctx context.Context, products []string, year int, bands bool) (map[string]string, error) {
	if year < 1970 || year > 2100 || len(products) == 0 {
		return nil, errors.New("invalid calendar product selection")
	}
	start := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(1, 0, 0)
	first, last := start.Format(time.DateOnly), end.Format(time.DateOnly)
	in := strings.Repeat("?,", len(products)-1) + "?"
	productArgs := make([]any, len(products))
	for i, product := range products {
		productArgs[i] = product
	}
	args := make([]any, 0, (len(products)+2)*6)
	parts := make([]string, 0, 9)
	for i, table := range []string{"day_summary", "official_days", "archive_day_cursor", "official_work"} {
		stamp := []string{"updated_at", "refreshed_at", "updated_at", "updated_at"}[i]
		parts = append(parts, fmt.Sprintf("SELECT product_key,%d AS kind,count(*) AS n,COALESCE(max(%s),'') AS stamp FROM %s WHERE product_key IN (%s) AND day>=? AND day<? GROUP BY product_key", i, stamp, table, in))
		args = append(args, productArgs...)
		args = append(args, first, last)
	}
	parts = append(parts, "SELECT collection_id,4,count(*),COALESCE(max(updated_at),'') FROM download_requests WHERE collection_id IN ("+in+") AND state IN ('pending','discovering','retry_wait','transferring','waiting_auth') AND start_ts<? AND end_ts>? GROUP BY collection_id")
	args = append(args, productArgs...)
	args = append(args, formatTime(end), formatTime(start))
	parts = append(parts, `SELECT '' AS product_key,5 AS kind,1 AS n,COALESCE(fingerprint,'') || '|' || COALESCE(scanned_at,'') AS stamp FROM local_scan_state WHERE id=1`)
	if bands {
		parts = append(parts, "SELECT product_key,8,count(*),COALESCE(max(revision),'') FROM coverage_day_cache WHERE product_key IN ("+in+") AND day>=? AND day<? GROUP BY product_key")
		args = append(args, productArgs...)
		args = append(args, first, last)
	}
	hasEarthCARE := false
	for _, product := range products {
		if strings.HasPrefix(product, "earthcare:") {
			hasEarthCARE = true
			break
		}
	}
	if hasEarthCARE {
		parts = append(parts, earthcareArchiveRevisionParts()...)
	}
	query := strings.Join(parts, " UNION ALL ") + " ORDER BY 1,2"
	return s.queryCalendarRevisions(ctx, query, args)
}

// EarthCAREArchiveMetaRevisions checks only local_scan_state (kind 5) and
// EarthCARE archive identity tables (kinds 6 and 7) so catalog and stream
// endpoints share the exact same cache stamps.
func (s *Store) EarthCAREArchiveMetaRevisions(ctx context.Context) (map[string]string, error) {
	parts := []string{
		`SELECT '' AS product_key,5 AS kind,1 AS n,COALESCE(fingerprint,'') || '|' || COALESCE(scanned_at,'') AS stamp FROM local_scan_state WHERE id=1`,
	}
	parts = append(parts, earthcareArchiveRevisionParts()...)
	query := strings.Join(parts, " UNION ALL ") + " ORDER BY 1,2"
	return s.queryCalendarRevisions(ctx, query, nil)
}

func earthcareArchiveRevisionParts() []string {
	bucket := "CASE WHEN substr(official_item,1,15) IN ('earthcare:ECA_E','earthcare:ECA_J') AND substr(official_item,19,1)='_' THEN 'type:' || substr(official_item,20,10) ELSE '' END"
	return []string{
		"SELECT " + bucket + " AS product_key,6 AS kind,count(*) AS n,COALESCE(max(official_item),'') AS stamp FROM verified_archive_files WHERE source_id='earthcare' GROUP BY " + bucket,
		"SELECT " + bucket + " AS product_key,7 AS kind,count(*) AS n,COALESCE(max(sha256),'') AS stamp FROM earthcare_local_archive_files GROUP BY " + bucket,
	}
}

func (s *Store) queryCalendarRevisions(ctx context.Context, query string, args []any) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var key, stamp string
		var kind, n int
		if err := rows.Scan(&key, &kind, &n, &stamp); err != nil {
			return nil, err
		}
		out[key] += fmt.Sprintf("%d/%d/%s;", kind, n, stamp)
	}
	return out, rows.Err()
}

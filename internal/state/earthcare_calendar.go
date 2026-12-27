package state

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/slotaxis"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
)

// YearForRevision calculates a product calendar for selected MAAP baselines or
// JAXA G-Portal processing versions. The two namespaces are never combined.
func (s *Store) YearForRevision(ctx context.Context, product, baseline, version string, year int) (YearResponse, error) {
	if year < 1970 || year > 2100 {
		return YearResponse{}, errors.New("invalid EarthCARE revision calendar")
	}
	if source, _, err := s.ProductSource(ctx, product); err != nil {
		return YearResponse{}, err
	} else if source != "earthcare" {
		return YearResponse{}, errors.New("processing revisions are supported for EarthCARE")
	}
	alias := "a"
	officialSource := "official_assets a"
	if s.postgres {
		alias = "k"
		officialSource = "pg_official_granule_keys k JOIN pg_official_asset_details a ON a.granule_key=k.id"
	}
	predicate, revisionArgs, err := earthCARERevisionFilter(alias, baseline, version)
	if err != nil {
		return YearResponse{}, err
	}
	// Historical official inventories still list sidecars and previews.
	predicate += " AND NOT " + sourceaccess.EarthCAREExcludedSQL("a.filename")
	start := time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
	end := time.Date(year+1, time.January, 1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
	args := make([]any, 0, 9+len(revisionArgs))
	args = append(args, product, start, end, product, start, end)
	args = append(args, revisionArgs...)
	args = append(args, product, start, end)
	rows, err := s.db.QueryContext(ctx, `
		WITH local_rows AS (
			SELECT l.slot_ts, l.filename, l.state,
			       CASE WHEN l.state='ok' THEN COALESCE(
			           (SELECT v.official_item FROM verified_archive_files v
			            WHERE v.path=l.path AND v.source_id='earthcare'
			              AND v.size=l.size AND v.mtime_ns=l.mtime_ns),
			           (SELECT e.official_item FROM earthcare_local_archive_files e
			            WHERE e.path=l.path AND e.size=l.size AND e.mtime_ns=l.mtime_ns)
			       ) END AS ok_item
			FROM local_slots l
			WHERE l.product_key=? AND l.slot_ts>=? AND l.slot_ts<? AND l.state IN ('ok','error','processing')
		),
		local_ok AS (
			SELECT DISTINCT slot_ts, filename, ok_item AS granule_id
			FROM local_rows
			WHERE ok_item IS NOT NULL
		),
		local_st AS (
			SELECT slot_ts, filename,
			       max(CASE WHEN state='error' THEN 1 ELSE 0 END) AS is_err,
			       max(CASE WHEN state='processing' THEN 1 ELSE 0 END) AS is_proc
			FROM local_rows
			WHERE state IN ('error','processing')
			GROUP BY slot_ts, filename
		),
		matched AS (
			SELECT substr(`+alias+`.slot_ts,1,10) AS day,
			       count(DISTINCT `+alias+`.granule_id),
			       count(*),
			       sum(CASE WHEN ok.granule_id IS NOT NULL THEN 1 ELSE 0 END),
			       sum(CASE WHEN COALESCE(st.is_err,0)=1 THEN 1 ELSE 0 END),
			       sum(CASE WHEN COALESCE(st.is_proc,0)=1 THEN 1 ELSE 0 END)
			FROM `+officialSource+`
			LEFT JOIN local_ok ok ON ok.slot_ts=`+alias+`.slot_ts AND ok.filename=a.filename AND ok.granule_id=`+alias+`.granule_id
			LEFT JOIN local_st st ON st.slot_ts=`+alias+`.slot_ts AND st.filename=a.filename
			WHERE `+alias+`.product_key=? AND `+alias+`.slot_ts>=? AND `+alias+`.slot_ts<? AND `+predicate+`
			GROUP BY substr(`+alias+`.slot_ts,1,10)
		)
        SELECT *,'' FROM matched
        UNION ALL
        SELECT d.day,0,0,0,0,0,CASE WHEN d.state='present' THEN 'no_revision' ELSE 'official_missing' END
        FROM official_days d WHERE d.product_key=? AND d.day>=? AND d.day<?
        AND d.state IN ('present','official_missing') AND NOT EXISTS (SELECT 1 FROM matched m WHERE m.day=d.day)
        ORDER BY 1`, args...)
	if err != nil {
		return YearResponse{}, err
	}
	defer rows.Close()
	var days []YearDay
	for rows.Next() {
		var item YearDay
		var official, files, local, failed, processing int
		if err := rows.Scan(&item.Day, &official, &files, &local, &failed, &processing, &item.Status); err != nil {
			return YearResponse{}, err
		}
		if item.Status != "" {
			days = append(days, item)
			continue
		}
		item.OfficialCount = official
		item.OfficialFileCount = &files
		item.LocalOKCount = local
		item.MissingCount = max(files-local, 0)
		item.ErrorCount = failed
		item.ProcessingCount = processing
		switch {
		case failed > 0:
			item.Status = "error"
		case files > 0 && local >= files:
			item.Status = "complete"
		case processing > 0:
			item.Status = "processing"
		case local > 0:
			item.Status = "partial"
		default:
			item.Status = "missing"
		}
		days = append(days, item)
	}
	if err := rows.Err(); err != nil {
		return YearResponse{}, err
	}
	from := time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC)
	intents, err := s.activeCalendarDownloadsForRevision(ctx, product, baseline, version, from, from.AddDate(1, 0, 0))
	if err != nil {
		return YearResponse{}, err
	}
	for i := range days {
		item := &days[i]
		intent := intents[item.Day]
		if intent == nil || item.ErrorCount > 0 || item.MissingCount <= 0 || item.OfficialCount <= 0 {
			continue
		}
		item.DownloadCount = min(item.MissingCount, intent.count())
		if len(intent.allBands) > 0 {
			item.DownloadCount = item.MissingCount
		}
		if item.DownloadCount > 0 {
			item.Status = "processing"
			item.DownloadRevision = intent.revision()
		}
	}
	return YearResponse{Product: product, Year: year, Days: days}, nil
}

func (s *Store) YearForBaseline(ctx context.Context, product, baseline string, year int) (YearResponse, error) {
	return s.YearForRevision(ctx, product, baseline, "", year)
}

func baselineStatusSpans(days []YearDay) [][3]int {
	var row CalendarProductSpans
	for _, day := range days {
		at, err := time.Parse(time.DateOnly, day.Day)
		if err != nil {
			continue
		}
		if day.Status != "no_revision" {
			row.addDay(at.YearDay()-1, calendarStatusCodes[day.Status])
		}
	}
	return row.Spans
}

func (s *Store) VisitCalendarOverviewForRevision(ctx context.Context, sources []string, year int, baseline, version string, visit func(CalendarProductSpans) error) error {
	if baseline == "" && version == "" {
		return s.VisitCalendarOverview(ctx, sources, year, visit)
	}
	products, err := s.ProductsBySources(ctx, sources)
	if err != nil {
		return err
	}
	for _, product := range products {
		if product.SourceID != "earthcare" {
			continue
		}
		data, err := s.YearForRevision(ctx, product.ProductKey, baseline, version, year)
		if err != nil {
			return err
		}
		if spans := baselineStatusSpans(data.Days); len(spans) > 0 {
			if err := visit(CalendarProductSpans{Product: product.ProductKey, Spans: spans}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) VisitCalendarOverviewForBaseline(ctx context.Context, sources []string, year int, baseline string, visit func(CalendarProductSpans) error) error {
	return s.VisitCalendarOverviewForRevision(ctx, sources, year, baseline, "", visit)
}

func (s *Store) VisitArchiveCalendarForRevision(ctx context.Context, sources []string, year int, baseline, version string, visit func(CalendarProductSpans) error) error {
	if baseline == "" && version == "" {
		return s.VisitArchiveCalendar(ctx, sources, year, visit)
	}
	products, err := s.ProductsBySources(ctx, sources)
	if err != nil {
		return err
	}
	for _, product := range products {
		if product.SourceID != "earthcare" {
			continue
		}
		data, err := s.YearForRevision(ctx, product.ProductKey, baseline, version, year)
		if err != nil {
			return err
		}
		var row CalendarProductSpans
		for _, day := range data.Days {
			if day.LocalOKCount <= 0 {
				continue
			}
			at, parseErr := time.Parse(time.DateOnly, day.Day)
			if parseErr == nil {
				row.addDay(at.YearDay()-1, archiveCalendarStatus(day.Status))
			}
		}
		if len(row.Spans) > 0 {
			if err := visit(row); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) VisitArchiveCalendarForBaseline(ctx context.Context, sources []string, year int, baseline string, visit func(CalendarProductSpans) error) error {
	return s.VisitArchiveCalendarForRevision(ctx, sources, year, baseline, "", visit)
}

// DayForBaseline filters official assets and local slots by exact official
// identity while keeping the existing detailed day response shape.
func (s *Store) DayForRevision(ctx context.Context, product, day, baseline, version string) (DayResponse, error) {
	if baseline == "" && version == "" {
		return s.Day(ctx, product, day)
	}
	if _, err := time.Parse(time.DateOnly, day); err != nil {
		return DayResponse{}, errors.New("invalid day")
	}
	source, productInfo, err := s.ProductSource(ctx, product)
	if err != nil {
		return DayResponse{}, err
	}
	if source != "earthcare" {
		return DayResponse{}, errors.New("processing revisions are supported for EarthCARE")
	}
	predicate, revisionArgs, err := earthCARERevisionFilter("a", baseline, version)
	if err != nil {
		return DayResponse{}, err
	}
	predicate += " AND NOT " + sourceaccess.EarthCAREExcludedSQL("a.filename")
	profile := ProfileFor(productInfo)
	var od OfficialDay
	var granules, assets int
	err = s.db.QueryRowContext(ctx, `SELECT count(DISTINCT a.granule_id),count(*) FROM official_assets a
		WHERE a.product_key=? AND substr(a.slot_ts,1,10)=? AND `+predicate, append([]any{product, day}, revisionArgs...)...).Scan(&granules, &assets)
	if err != nil {
		return DayResponse{}, err
	}
	if granules == 0 && assets == 0 {
		return DayResponse{Product: product, Day: day, AreaType: productInfo.AreaType, SummaryBasis: profile.SummaryBasis}, nil
	}
	od.State, od.GranuleCount, od.AssetCount = "indexed", granules, assets
	_ = s.db.QueryRowContext(ctx, `SELECT refreshed_at FROM official_days WHERE product_key=? AND day=?`, product, day).Scan(&od.RefreshedAt)
	officialRows, err := s.db.QueryContext(ctx, `SELECT a.slot_ts,a.granule_id,count(*),0,min(a.filename)
		FROM official_assets a WHERE a.product_key=? AND substr(a.slot_ts,1,10)=? AND `+predicate+`
		GROUP BY a.slot_ts,a.granule_id ORDER BY a.slot_ts,a.granule_id`, append([]any{product, day}, revisionArgs...)...)
	if err != nil {
		return DayResponse{}, err
	}
	officialBy := map[string][]OfficialSlot{}
	for officialRows.Next() {
		var item OfficialSlot
		if err := officialRows.Scan(&item.SlotTS, &item.GranuleID, &item.AssetCount, &item.TotalSize, &item.RepresentativeFilename); err != nil {
			officialRows.Close()
			return DayResponse{}, err
		}
		officialBy[item.SlotTS] = append(officialBy[item.SlotTS], item)
	}
	officialRows.Close()
	localRows, err := s.db.QueryContext(ctx, `SELECT l.slot_ts,l.filename,l.size,l.state,l.detail,l.path FROM local_slots l
		WHERE l.product_key=? AND substr(l.slot_ts,1,10)=? AND EXISTS (
			SELECT 1 FROM official_assets a WHERE a.product_key=l.product_key AND a.slot_ts=l.slot_ts AND a.filename=l.filename AND `+predicate+`
		) ORDER BY l.slot_ts,l.filename`, append([]any{product, day}, revisionArgs...)...)
	if err != nil {
		return DayResponse{}, err
	}
	localBy := map[string][]LocalSlot{}
	for localRows.Next() {
		var item LocalSlot
		if err := localRows.Scan(&item.SlotTS, &item.Filename, &item.Size, &item.State, &item.Detail, &item.Path); err != nil {
			localRows.Close()
			return DayResponse{}, err
		}
		localBy[item.SlotTS] = append(localBy[item.SlotTS], item)
	}
	localRows.Close()
	keys := map[string]struct{}{}
	for key := range officialBy {
		keys[key] = struct{}{}
	}
	for key := range localBy {
		keys[key] = struct{}{}
	}
	ordered := make([]string, 0, len(keys))
	for key := range keys {
		ordered = append(ordered, key)
	}
	slices.Sort(ordered)
	axis := slotaxis.Resolve(productInfo.SourceID, productInfo.ProductKey, productInfo.Cadence)
	observed := make([]time.Time, 0, len(officialBy))
	for key := range officialBy {
		if at, parseErr := time.Parse(time.RFC3339Nano, key); parseErr == nil {
			observed = append(observed, at)
		}
	}
	tolerance := axis.Tolerance(observed)
	mode := axis.ClassifyWithin(observed, tolerance)
	if mode == "grid" {
		for _, at := range observed {
			nominal, _ := axis.NominalWithin(at, tolerance)
			if nominal.Format(time.DateOnly) != day {
				mode = "events"
				break
			}
		}
	}
	intent, err := s.calendarIntentForDayWithRevision(ctx, product, day, baseline, version)
	if err != nil {
		return DayResponse{}, err
	}
	slots := make([]DaySlot, 0, len(ordered))
	for _, key := range ordered {
		official, local := officialBy[key], localBy[key]
		expected := 0
		for _, item := range official {
			expected += item.AssetCount
		}
		ok, hasError, hasProcessing := 0, false, false
		for _, item := range local {
			if item.State == "ok" {
				ok++
			}
			hasError = hasError || item.State == "error"
			hasProcessing = hasProcessing || item.State == "processing"
		}
		status := "missing"
		switch {
		case hasError:
			status = "error"
		case expected > 0 && ok >= expected:
			status = "complete"
		case hasProcessing:
			status = "processing"
		case ok > 0:
			status = "partial"
		}
		if (status == "missing" || status == "partial") && intent != nil {
			if at, parseErr := time.Parse(time.RFC3339Nano, key); parseErr == nil && intent.matchesAny(at) {
				status = "processing"
			}
		}
		slot := DaySlot{Slot: key, Status: status, Official: official, Local: local}
		if mode == "grid" {
			if at, parseErr := time.Parse(time.RFC3339Nano, key); parseErr == nil {
				if nominal, ok := axis.NominalWithin(at, tolerance); ok {
					slot.NominalSlot = nominal.Format(time.RFC3339)
				}
			}
		}
		slots = append(slots, slot)
	}
	return DayResponse{Product: product, Day: day, AreaType: productInfo.AreaType,
		MatchToleranceSeconds: int(tolerance / time.Second), CadenceMinutes: profile.CadenceMinutes,
		TimelineMode: mode, OfficialDay: &od, SummaryBasis: profile.SummaryBasis, Slots: slots}, nil
}

func (s *Store) DayForBaseline(ctx context.Context, product, day, baseline string) (DayResponse, error) {
	return s.DayForRevision(ctx, product, day, baseline, "")
}

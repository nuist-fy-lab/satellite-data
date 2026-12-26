package state

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/downloadfilter"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

func TestCalendarOverviewCombinesIndexedDatesAndActiveDownloads(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const source, main, activeOnly = "cloudsat", "cloudsat:main", "cloudsat:active"
	if err := s.UpsertProducts(ctx, source, []model.Product{
		{ProductKey: main, SourceID: source}, {ProductKey: activeOnly, SourceID: source},
		{ProductKey: "cloudsat:untracked", SourceID: source},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertProducts(ctx, "modis", []model.Product{{ProductKey: "modis:a", SourceID: "modis"}}); err != nil {
		t.Fatal(err)
	}
	for _, day := range []struct {
		product, date, status string
		official, missing     int
	}{
		{main, "2024-01-01", "complete", 1, 0}, {main, "2024-01-02", "missing", 1, 1},
		{main, "2024-01-05", "official_missing", 0, 0}, {main, "2024-01-10", "missing", 1, 1},
		{main, "2024-02-29", "partial", 2, 1},
		{main, "2025-01-01", "complete", 1, 0}, {"modis:a", "2024-01-01", "complete", 1, 0},
	} {
		if _, err := s.writer.ExecContext(ctx, `INSERT INTO day_summary(product_key,day,status,official_count,missing_count,updated_at)
			VALUES(?,?,?,?,?,?)`, day.product, day.date, day.status, day.official, day.missing, day.date); err != nil {
			t.Fatal(err)
		}
	}
	for _, day := range []string{"2024-01-06", "2024-02-29"} {
		if _, err := s.writer.ExecContext(ctx, `INSERT INTO official_work(product_key,day,state,updated_at) VALUES(?,?,'running',?)`, main, day, day); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []struct{ stamp, state string }{
		{"2024-01-03T00:00:00Z", "processing"}, {"2024-01-04T00:00:00Z", "error"},
		{"2024-01-07T00:00:00Z", "ok"}, {"2024-01-11T00:00:00Z", "unverified"},
	} {
		if _, err := s.writer.ExecContext(ctx, `INSERT INTO local_slots(product_key,slot_ts,path,filename,size,mtime_ns,state,updated_at)
			VALUES(?,?,?,?,7,0,?,?)`, main, file.stamp, file.stamp, "scene.hdf", file.state, file.stamp); err != nil {
			t.Fatal(err)
		}
	}
	day := func(n int) time.Time { return time.Date(2024, time.January, n, 0, 0, 0, 0, time.UTC) }
	enqueue := func(product string, start, end time.Time, selection downloadfilter.Selection, state string) {
		t.Helper()
		request, err := s.EnqueueSelectedDownloadRequest(ctx, source, source, product, start, end, selection)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.writer.ExecContext(ctx, `UPDATE download_requests SET state=? WHERE id=?`, state, request.ID); err != nil {
			t.Fatal(err)
		}
	}
	enqueue(main, day(1), day(3), downloadfilter.Selection{}, "transferring")
	enqueue(main, day(8), day(9), downloadfilter.Selection{}, "pending")
	enqueue(main, day(9), day(10), downloadfilter.Selection{GranuleIDs: []string{"actual-scene"}}, "transferring")
	enqueue(main, day(12), day(13), downloadfilter.Selection{}, "done")
	enqueue(activeOnly, day(12).Add(30*time.Second), day(13).Add(time.Minute), downloadfilter.Selection{
		Scenes: map[string][]string{"2024-01-12": {"00:00:29", "00:00:30"}, "2024-01-13": {"00:01"}},
	}, "transferring")

	var got []CalendarProductSpans
	if err := s.VisitCalendarOverview(ctx, []string{source}, 2024, func(row CalendarProductSpans) error {
		got = append(got, row)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := []CalendarProductSpans{
		{Product: main, Spans: [][3]int{
			{0, 1, 1}, {1, 2, 10}, {2, 3, 6}, {3, 4, 8}, {4, 5, 7}, {5, 6, 25},
			{6, 7, 0}, {7, 8, 6}, {9, 10, 5}, {59, 60, 16},
		}},
		{Product: activeOnly, Spans: [][3]int{{11, 12, 10}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("overview = %+v, want %+v", got, want)
	}
	var indexing int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM official_work`).Scan(&indexing); err != nil || indexing != 2 {
		t.Fatalf("overview updated official work: %d, %v", indexing, err)
	}
}

func TestCalendarRevisionsTrackChangesAndEarthCAREBuckets(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if _, err := s.CalendarOverviewRevisions(ctx, nil, 2025); err == nil {
		t.Fatal("expected error for empty sources")
	}
	if _, err := s.CalendarProductRevisions(ctx, nil, 2025, false); err == nil {
		t.Fatal("expected error for empty products")
	}
	if _, err := s.CalendarOverviewRevisions(ctx, []string{"goes18"}, 1900); err == nil {
		t.Fatal("expected error for out-of-range year")
	}

	const (
		goesKey = "goes18:ABI-L1b-RadF"
		ecKey   = "earthcare:EarthCAREL2Validated_MAAP:AC__TC__2B"
	)
	if err := s.UpsertProducts(ctx, "goes18", []model.Product{{ProductKey: goesKey, SourceID: "goes18"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertProducts(ctx, "earthcare", []model.Product{{ProductKey: ecKey, SourceID: "earthcare"}}); err != nil {
		t.Fatal(err)
	}

	base, err := s.CalendarOverviewRevisions(ctx, []string{"goes18", "earthcare"}, 2025)
	if err != nil {
		t.Fatal(err)
	}
	if len(base) != 0 {
		t.Fatalf("expected empty revisions, got %+v", base)
	}

	if _, err := s.writer.ExecContext(ctx, `INSERT INTO day_summary(product_key,day,status,updated_at) VALUES(?,?,?,?)`,
		goesKey, "2025-02-01", "complete", "2025-02-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(ctx, `INSERT INTO official_work(product_key,day,state,updated_at) VALUES(?,?,'running',?)`,
		goesKey, "2025-02-02", "2025-02-02T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2025, time.February, 3, 0, 0, 0, 0, time.UTC)
	if _, err := s.EnqueueDownloadRequest(ctx, "goes18", "goes18", goesKey, start, start.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(ctx, `INSERT INTO local_scan_state(id,fingerprint,scanned_at) VALUES(1,'fp-1','2025-02-04T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(ctx, `INSERT INTO verified_archive_files(path,size,mtime_ns,sha256,source_id,official_collection,official_item,official_asset,verified_at)
		VALUES('/archive/a.h5',10,1,'aa','earthcare',?,'earthcare:ECA_EXBC_AC__TC__2B_20250201T000000Z','h5','2025-02-05T00:00:00Z')`, ecKey); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(ctx, `INSERT INTO earthcare_local_archive_files(path,size,mtime_ns,sha256,official_collection,official_item,official_asset)
		VALUES('/archive/b.h5',10,1,'bb',?,'earthcare:ECA_EXBD_AC__TC__2B_20250201T000000Z','b.h5')`, ecKey); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(ctx, `INSERT INTO coverage_day_cache(product_key,day,revision,totals_json,official_state,timeline_mode)
		VALUES(?,?,?,'[]',2,'grid')`, goesKey, "2025-02-01", "rev-1"); err != nil {
		t.Fatal(err)
	}

	overview, err := s.CalendarOverviewRevisions(ctx, []string{"goes18", "earthcare"}, 2025)
	if err != nil {
		t.Fatal(err)
	}
	if overview[goesKey] == "" || !containsStampKind(overview[goesKey], "0/1/") || !containsStampKind(overview[goesKey], "3/1/") || !containsStampKind(overview[goesKey], "4/1/") {
		t.Fatalf("unexpected goes overview stamp: %q", overview[goesKey])
	}
	if !containsStampKind(overview[""], "5/1/fp-1|2025-02-04T00:00:00Z;") {
		t.Fatalf("missing local_scan_state stamp: %q", overview[""])
	}
	if !containsStampKind(overview["type:AC__TC__2B"], "6/1/") || !containsStampKind(overview["type:AC__TC__2B"], "7/1/") {
		t.Fatalf("missing earthcare bucket stamps: %q", overview["type:AC__TC__2B"])
	}

	noBands, err := s.CalendarProductRevisions(ctx, []string{goesKey, ecKey}, 2025, false)
	if err != nil {
		t.Fatal(err)
	}
	if containsStampKind(noBands[goesKey], "8/") {
		t.Fatalf("unexpected band cache stamp when bands=false: %q", noBands[goesKey])
	}
	withBands, err := s.CalendarProductRevisions(ctx, []string{goesKey, ecKey}, 2025, true)
	if err != nil {
		t.Fatal(err)
	}
	if !containsStampKind(withBands[goesKey], "8/1/rev-1;") {
		t.Fatalf("missing coverage_day_cache stamp: %q", withBands[goesKey])
	}
	if !containsStampKind(withBands["type:AC__TC__2B"], "6/1/") || !containsStampKind(withBands["type:AC__TC__2B"], "7/1/") {
		t.Fatalf("missing earthcare product bucket stamps: %q", withBands["type:AC__TC__2B"])
	}
	if !containsStampKind(withBands[""], "5/1/fp-1|2025-02-04T00:00:00Z;") {
		t.Fatalf("missing product local_scan_state stamp: %q", withBands[""])
	}

	meta, err := s.EarthCAREArchiveMetaRevisions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if meta[""] != overview[""] || meta["type:AC__TC__2B"] != overview["type:AC__TC__2B"] {
		t.Fatalf("EarthCAREArchiveMetaRevisions mismatch: meta=%+v overview_empty=%q overview_type=%q",
			meta, overview[""], overview["type:AC__TC__2B"])
	}
}

func containsStampKind(stamp, prefix string) bool {
	for i := 0; i+len(prefix) <= len(stamp); i++ {
		if stamp[i:i+len(prefix)] == prefix {
			return true
		}
	}
	return false
}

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

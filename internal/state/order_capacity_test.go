package state

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/downloadfilter"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

func TestCapacityProfilesUseFileSizesAndSelections(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	products := []model.Product{
		{ProductKey: "goes18:ABI-L1b-RadF", SourceID: "goes18", DataType: "ABI-L1b-RadF", Instrument: "ABI", Cadence: "10m"},
		{ProductKey: "goes19:ABI-L1b-RadF", SourceID: "goes19", DataType: "ABI-L1b-RadF", Instrument: "ABI", Cadence: "10m"},
		{ProductKey: "modis:monthly", SourceID: "modis", DataType: "Monthly product", Instrument: "MODIS", Cadence: "1mo"},
		{ProductKey: "modis:event", SourceID: "modis", DataType: "Swath product", Instrument: "MODIS",
			ProductCount: 200, Metadata: map[string]string{"time_start": "2024-06-01", "time_end": "2024-06-10"}},
	}
	for _, group := range [][]model.Product{products[0:1], products[1:2], products[2:]} {
		if err := s.UpsertProducts(ctx, group[0].SourceID, group); err != nil {
			t.Fatal(err)
		}
	}
	sampleDay := time.Date(2024, 1, 31, 0, 0, 0, 0, time.UTC)
	product := products[0].ProductKey
	for _, day := range []time.Time{sampleDay, sampleDay.AddDate(0, 0, 1)} {
		var items []model.Granule
		for _, hour := range []time.Duration{0, 12, 16} {
			at := day.Add(hour*time.Hour + 18*time.Second)
			items = append(items, model.Granule{ID: at.Format(time.RFC3339), Start: at, Assets: []model.Asset{
				{Name: "OR_ABI-L1b-RadF-M6C02_G18_" + at.Format("1504"), Size: 2000},
				{Name: "OR_ABI-L1b-RadF-M6C13_G18_" + at.Format("1504"), Size: 8000},
			}})
		}
		if err := s.SaveOfficialBatch(ctx, WorkBatch{Product: product, Days: []string{day.Format(time.DateOnly)}}, items); err != nil {
			t.Fatal(err)
		}
	}
	monthly := products[2].ProductKey
	if err := s.SaveOfficialBatch(ctx, WorkBatch{Product: monthly, Days: []string{sampleDay.Format(time.DateOnly)}},
		[]model.Granule{{ID: "january", Start: sampleDay, Assets: []model.Asset{{Name: "month.nc", Size: 9000}}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshCapacityProfiles(ctx); err != nil {
		t.Fatal(err)
	}
	from, err := time.Parse(time.RFC3339, "2024-02-01T00:00:00+08:00")
	if err != nil {
		t.Fatal(err)
	}
	until := from.Add(24 * time.Hour)
	monthStart, monthEnd := sampleDay.AddDate(0, 0, 1), sampleDay.AddDate(0, 0, 1).AddDate(0, 2, 0)
	ids := downloadfilter.Selection{Band: 13, GranuleIDs: []string{"g1", "g2"}}
	recurring := downloadfilter.Selection{Band: 2, Times: []string{"16:00", "00:00"}}
	scenes := downloadfilter.Selection{Band: 13, Scenes: map[string][]string{"2024-02-01": {"12:00", "16:00"}}}
	specs := []GroupProduct{
		{Collection: product, Selection: recurring},
		{Collection: product, Selection: ids},
		{Collection: product, Selection: scenes},
		{Collection: products[1].ProductKey, Selection: recurring},
		{Collection: monthly, Start: &monthStart, End: &monthEnd},
		{Collection: products[3].ProductKey},
		{Collection: product, Selection: downloadfilter.Selection{Band: 16, GranuleIDs: []string{"g1", "g2"}}},
	}
	got := s.EstimateOrderCapacity(specs, from, until)
	want := []struct {
		bytes int64
		basis string
	}{{4000, "official_samples"}, {16000, "official_samples"}, {8000, "official_samples"},
		{4000, "related_samples"}, {18000, "official_samples"}, {180000, "catalog_samples"}, {10000, "catalog_samples"}}
	for i, item := range got {
		if item.Bytes == nil || *item.Bytes != want[i].bytes || item.Basis != want[i].basis {
			t.Errorf("%d (%s): bytes=%v basis=%s, want %+v", i, item.Product, item.Bytes, item.Basis, want[i])
			if item.Bytes != nil {
				t.Logf("estimated bytes: %d", *item.Bytes)
			}
		}
	}
	bytes, unknown := s.EstimateReservedCapacity(product, 1000, 2)
	if bytes == nil || *bytes != 11000 || unknown != 0 {
		t.Fatalf("reserved estimate: bytes=%v unknown=%d", bytes, unknown)
	}
}

func TestCalendarArchivedCapacityDeduplicatesPathsAndUsesObservationYear(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	product := "modis:capacity"
	if err := s.UpsertProducts(ctx, "modis", []model.Product{{ProductKey: product, SourceID: "modis"}}); err != nil {
		t.Fatal(err)
	}
	if size, pending := s.CachedCalendarArchiveBytes(product, 2024); size != nil || !pending {
		t.Fatalf("cold archive capacity = %v, pending=%t", size, pending)
	}
	for _, item := range []struct {
		stamp, path, state string
		size               int64
	}{
		{"2024-01-01T00:00:00Z", "/archive/a", "ok", 30},
		{"2024-01-01T00:00:01Z", "/archive/a", "ok", 30},
		{"2024-12-31T23:59:59Z", "/archive/b", "ok", 30},
		{"2024-12-31T23:59:59Z", "/archive/staging", "processing", 1000},
		{"2025-01-01T00:00:00Z", "/archive/c", "ok", 1000},
	} {
		if _, err := s.writer.ExecContext(ctx, `INSERT INTO local_slots
			(product_key,slot_ts,path,filename,size,mtime_ns,state,updated_at)
			VALUES(?,?,?,?,?,0,?,?)`, product, item.stamp, item.path, filepath.Base(item.path), item.size, item.state, "2026-01-01"); err != nil {
			t.Fatal(err)
		}
	}
	if actual, err := s.CalendarArchivedBytes(ctx, product, 2024); err != nil || actual != 60 {
		t.Fatalf("archived capacity = %d, %v", actual, err)
	}
	if count, err := s.RefreshCalendarArchiveCapacity(ctx); err != nil || count != 2 {
		t.Fatalf("initial product-year aggregates = %d, %v", count, err)
	}
	check := func(year int, want int64) {
		t.Helper()
		if size, pending := s.CachedCalendarArchiveBytes(product, year); size == nil || *size != want || pending {
			t.Fatalf("cached archive capacity %d = %v, pending=%t; want %d", year, size, pending, want)
		}
	}
	check(2023, 0)
	check(2024, 60)
	check(2025, 1000)
	if _, err := s.writer.ExecContext(ctx, `UPDATE local_slots SET size=50 WHERE path='/archive/b'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(ctx, `INSERT INTO day_summary(product_key,day,status,updated_at) VALUES(?,?,?,?)`,
		product, "2024-12-31", "partial", "2026-12-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	check(2024, 60)
	if count, err := s.RefreshCalendarArchiveCapacity(ctx); err != nil || count != 1 {
		t.Fatalf("changed product-year aggregates = %d, %v", count, err)
	}
	check(2024, 80)
	if count, err := s.RefreshCalendarArchiveCapacity(ctx); err != nil || count != 0 {
		t.Fatalf("unchanged product-year aggregates = %d, %v", count, err)
	}
}

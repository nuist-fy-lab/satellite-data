package state

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

func TestEarthCAREArchiveReconciliationKeepsProcessingCollectionsSeparate(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	day := time.Date(2025, 2, 2, 0, 0, 0, 0, time.UTC)
	first := "earthcare:EarthCAREL2Products_MAAP:ACM_CAP_2B"
	second := "earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B"
	item := "earthcare:shared-item"
	filename := "ECA_EXBA_ACM_CAP_2B_shared.h5"
	for _, product := range []string{first, second} {
		if err := s.UpsertProducts(ctx, "earthcare", []model.Product{{ProductKey: product, SourceID: "earthcare"}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, entry := range []struct {
		product, url string
	}{
		{first, "https://example.test/baseline-b/" + filename},
		{second, "https://example.test/baseline-c/" + filename},
	} {
		if err := s.SaveOfficialBatch(ctx, WorkBatch{Product: entry.product, Days: []string{"2025-02-02"}}, []model.Granule{{
			ID: item, SourceID: "earthcare", CollectionID: entry.product, Start: day,
			Assets: []model.Asset{{ID: "h5", Name: filename, URL: entry.url, Size: 10}},
		}}); err != nil {
			t.Fatal(err)
		}
	}

	path := filepath.Join(t.TempDir(), filename)
	if err := s.RecordVerifiedArchiveFile(ctx, path, 10, 7, "digest", "earthcare", first, item, "h5"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplaceLocalFiles(ctx, []LocalFile{{Path: path, Filename: filename, Size: 10, MtimeNS: 7, State: "ok"}}, "earthcare-baseline-scope"); err != nil {
		t.Fatal(err)
	}
	var firstCount, secondCount int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM local_slots WHERE product_key=?`, first).Scan(&firstCount); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM local_slots WHERE product_key=?`, second).Scan(&secondCount); err != nil {
		t.Fatal(err)
	}
	if firstCount != 1 || secondCount != 0 {
		t.Fatalf("EarthCARE cross-baseline attribution first=%d second=%d", firstCount, secondCount)
	}
}

package state

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

func TestEarthCAREYearForBaselineDoesNotMixBaselines(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	product := "earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B"
	if err := s.UpsertProducts(ctx, "earthcare", []model.Product{{ProductKey: product, SourceID: "earthcare"}}); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2025, 2, 2, 0, 0, 0, 0, time.UTC)
	granules := []model.Granule{
		{ID: "earthcare:ECA_EXBC_ACM_CAP_2B_bc", SourceID: "earthcare", CollectionID: product, Start: day, Assets: []model.Asset{{ID: "bc", Name: "bc.h5", URL: "https://example.test/bc", Size: 10}}},
		{ID: "earthcare:ECA_EXBD_ACM_CAP_2B_bd", SourceID: "earthcare", CollectionID: product, Start: day, Assets: []model.Asset{{ID: "bd", Name: "bd.h5", URL: "https://example.test/bd", Size: 20}}},
	}
	if err := s.SaveOfficialBatch(ctx, WorkBatch{Product: product, Days: []string{day.Format(time.DateOnly)}}, granules); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "bc.h5")
	if err := s.RecordVerifiedArchiveFile(ctx, path, 10, 1, "digest", "earthcare", product, granules[0].ID, "bc"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(ctx, `INSERT INTO local_slots(product_key,slot_ts,path,filename,size,mtime_ns,state,updated_at) VALUES(?,?,?,?,?,?,?,?)`, product, day.Format(time.RFC3339), path, "bc.h5", 10, 1, "ok", day.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	for _, baseline := range []string{"BC", "BD"} {
		got, err := s.YearForBaseline(ctx, product, baseline, 2025)
		if err != nil || len(got.Days) != 1 {
			t.Fatalf("baseline %s result=%+v err=%v", baseline, got, err)
		}
		if got.Days[0].OfficialCount != 1 || got.Days[0].LocalOKCount != map[string]int{"BC": 1, "BD": 0}[baseline] {
			t.Fatalf("baseline %s mixed rows: %+v", baseline, got.Days[0])
		}
	}
}

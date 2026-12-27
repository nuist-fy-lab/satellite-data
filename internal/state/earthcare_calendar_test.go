package state

import (
	"path/filepath"
	"slices"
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
		{ID: "earthcare:ECA_EXBC_ACM_CAP_2B_bc", SourceID: "earthcare", CollectionID: product, Start: day, Assets: []model.Asset{{ID: "bc", Name: "bc.h5", URL: "https://example.test/bc", Size: 10}, {ID: "header", Name: "bc.HDR", URL: "https://example.test/bc.HDR", Size: 1}, {ID: "preview", Name: "bc.BID.JPEG", URL: "https://example.test/bc.BID.JPEG", Size: 2}}},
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
	plain, err := s.Day(ctx, product, "2025-02-02")
	if err != nil || plain.OfficialDay == nil || plain.OfficialDay.AssetCount != 2 {
		t.Fatalf("plain day %+v %v", plain, err)
	}
	both, err := s.YearForBaseline(ctx, product, "BD,BC", 2025)
	if err != nil || len(both.Days) != 1 || both.Days[0].LocalOKCount != 1 || both.Days[0].OfficialCount != 2 || both.Days[0].Status != "partial" {
		t.Fatalf("combined calendar: %+v, %v", both, err)
	}
	detail, err := s.DayForBaseline(ctx, product, "2025-02-02", "BD,BC")
	if err != nil || detail.OfficialDay == nil || detail.OfficialDay.AssetCount != 2 || len(detail.Slots) != 1 || len(detail.Slots[0].Official) != 2 || len(detail.Slots[0].Local) != 1 {
		t.Fatalf("combined day: %+v %v", detail, err)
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
	if err := s.RecordVerifiedArchiveFile(ctx, path, 10, 1, "digest", "earthcare", "earthcare:EarthCAREL2InstChecked_MAAP:ACM_CAP_2B", granules[0].ID, "bc"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordEarthCARELocalArchiveFile(ctx, path, 10, 1, "digest", "earthcare:EarthCAREL2InstChecked_MAAP:ACM_CAP_2B", granules[0].ID, "bc"); err != nil {
		t.Fatal(err)
	}
	got, err := s.YearForBaseline(ctx, product, "BC", 2025)
	if err != nil || len(got.Days) != 1 || got.Days[0].LocalOKCount != 1 {
		t.Fatalf("shared local asset=%+v err=%v", got, err)
	}
	got, err = s.YearForBaseline(ctx, product, "EA", 2025)
	if err != nil || len(got.Days) != 1 || got.Days[0].Status != "no_revision" {
		t.Fatalf("already indexed day=%+v err=%v", got, err)
	}
}

func TestEarthCAREArchivedRevisionsByYear(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "archive.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const maap = "earthcare:EarthCAREL1Validated_MAAP:CPR_NOM_1B"
	const jaxa = "earthcare:GPortal:CPR_NOM_1B"
	if err := s.UpsertProducts(ctx, "earthcare", []model.Product{{ProductKey: maap, SourceID: "earthcare"}, {ProductKey: jaxa, SourceID: "earthcare"}}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct{ key, year, id, state string }{
		{maap, "2025", "earthcare:ECA_EXDA_a", "ok"},
		{maap, "2025", "earthcare:ECA_EXCB_b", "ok"},
		{maap, "2025", "earthcare:ECA_EXEA_c", "error"},
		{maap, "2026", "earthcare:ECA_EXDB_d", "ok"},
		{jaxa, "2025", "earthcare:gportal:ECA_J_CPR_NOM_1B_sample_vCb", "ok"},
	} {
		stamp := f.year + "-01-02T02:00:00Z"
		if err := s.RecordEarthCARELocalArchiveFile(ctx, f.id, 10, 1, "digest", f.key, f.id, "h5"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.writer.ExecContext(ctx, `INSERT INTO local_slots(product_key,slot_ts,path,filename,size,mtime_ns,state,updated_at) VALUES(?,?,?,?,?,?,?,?)`, f.key, stamp, f.id, f.id, 10, 1, f.state, stamp); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ArchivedEarthCARERevisions(ctx)
	if err != nil || !slices.Equal(got[maap]["2025"], []string{"CB", "DA"}) || !slices.Equal(got[maap]["2026"], []string{"DB"}) || !slices.Equal(got[jaxa]["2025"], []string{"vCb"}) {
		t.Fatalf("archive options=%v err=%v", got, err)
	}

	if _, err := s.RefreshCalendarArchiveCapacity(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		key  string
		year int
		code string
		want int64
	}{
		{maap, 2025, "DA", 10}, {maap, 2025, "CB", 10}, {maap, 2025, "EA", 0}, {maap, 2026, "DB", 10}, {jaxa, 2025, "vCb", 10},
	} {
		if got := s.CachedRevisionBytes(tc.key, tc.year)[tc.code]; got != tc.want {
			t.Fatalf("%+v: got %d", tc, got)
		}
	}
	if size, pending := s.CachedCalendarArchiveBytes(maap, 2025); pending || size == nil || *size != 20 {
		t.Fatalf("unexpected total: %v pending=%v", size, pending)
	}
}

func TestEarthCAREArchiveQueuesOnlyMatchingDistributor(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	const product = "AC__CLP_2B"
	const maap = "earthcare:JAXAL2Validated_MAAP:" + product
	const jaxa = "earthcare:GPortal:" + product
	if err := s.UpsertProducts(ctx, "earthcare", []model.Product{
		{ProductKey: maap, SourceID: "earthcare", DataType: product},
		{ProductKey: jaxa, SourceID: "earthcare", DataType: product},
	}); err != nil {
		t.Fatal(err)
	}
	days := []ArchiveProductDay{
		{Distributor: "MAAP", ProductType: product, Day: "2025-01-01"},
		{Distributor: "JAXA", ProductType: product, Day: "2025-01-02"},
		{ProductType: product, Day: "2025-01-03"},
	}
	if n, err := s.QueueEarthCAREOfficialDays(ctx, days); err != nil || n != 2 {
		t.Fatalf("queued %d: %v", n, err)
	}
	for key, want := range map[string]string{maap: days[0].Day, jaxa: days[1].Day} {
		var got string
		if err := s.db.QueryRowContext(ctx, "SELECT day FROM official_work WHERE product_key=?", key).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: %s, %v", key, got, err)
		}
	}
}

func TestPendingMAAPInventoryIsNotVerifiedCoverage(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "inventory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const item = "ECA_JXBB_AC__CLP_2B_20251025T173202Z_20251027T094617Z_08010A"
	for _, date := range []string{"25", "26"} {
		path := "/archive/EarthCARE/MAAP/Synergy/L2B/AC__CLP_2B/BB/2025/10/" + date + "/" + item + "/" + item + ".h5"
		if _, err := s.writer.ExecContext(t.Context(), `INSERT INTO local_files(path,filename,size,mtime_ns,state,updated_at) VALUES(?,?,10,1,'unverified','')`, path, item+".h5"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.writer.ExecContext(t.Context(), `INSERT INTO local_files(path,filename,size,mtime_ns,state,updated_at) SELECT path||'.JPEG',filename||'.JPEG',size,mtime_ns,state,updated_at FROM local_files`); err != nil {
		t.Fatal(err)
	}
	pending, err := s.PendingMAAPFiles(t.Context())
	if err != nil || len(pending["AC__CLP_2B"]) != 1 || pending["AC__CLP_2B"]["2025-10-25"]["BB"] != 1 {
		t.Fatalf("inventory %+v, %v", pending, err)
	}
}

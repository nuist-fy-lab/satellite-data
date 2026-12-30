package state

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	dataplanemodel "github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
	"github.com/nuist-fy-lab/satellite-data/internal/daylist"
	"github.com/nuist-fy-lab/satellite-data/internal/downloadfilter"
	"github.com/nuist-fy-lab/satellite-data/internal/maapbaseline"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

func TestPostgresCompactStateRoundTrip(t *testing.T) {
	dsn := os.Getenv("SATELLITE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("a disposable PostgreSQL instance is required")
	}
	t.Setenv("SATELLITED_POSTGRES_DSN", dsn)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s, err := Open(filepath.Join(t.TempDir(), "unused.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !s.postgres {
		t.Fatal("expected PostgreSQL, not SQLite")
	}
	const earthCARECollection = "earthcare:EarthCAREL2Products_MAAP:AC__TC__2B"
	const earthCAREItem = "earthcare:archive-proof-fixture"
	const earthCAREName = "archive-proof-fixture.h5"
	const earthCAREURL = "https://catalog.maap.eo.esa.int/fixtures/" + earthCAREName
	archiveProof := dataplanemodel.ArchiveProofQuery{
		Path: filepath.Join(t.TempDir(), earthCAREName), Size: 192, MtimeNS: 1,
		CollectionID: earthCARECollection, GranuleID: earthCAREItem, AssetID: "h5", URL: earthCAREURL,
	}
	if err := s.RecordVerifiedArchiveFile(ctx, archiveProof.Path, archiveProof.Size, archiveProof.MtimeNS,
		strings.Repeat("ab", 32), "earthcare", earthCARECollection, earthCAREItem, "h5"); err != nil {
		t.Fatal(err)
	}
	if digest, err := s.EarthCAREArchiveSHA256(ctx, archiveProof); err != nil || digest != strings.Repeat("ab", 32) {
		t.Fatalf("PostgreSQL archive proof=%q, err=%v", digest, err)
	}
	saved := Timeline{Days: map[string]daylist.Runs{"BA": {{19800, 19805}, {19900, 19900}}}, CheckedAt: time.Unix(1700000000, 0).UTC(), ListedAt: time.Unix(1690000000, 0).UTC()}
	for range 2 {
		if err := s.SaveTimeline(ctx, earthCARECollection, saved); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.Timelines(ctx); err != nil || !reflect.DeepEqual(got[earthCARECollection], saved) {
		t.Fatalf("PostgreSQL timeline %+v %v", got, err)
	}
	if _, err := s.ArchivedDays(ctx); err != nil {
		t.Fatal(err)
	}
	const jaxaCollection = "earthcare:GPortal:AUX__3D"
	at := time.Date(2026, 1, 1, 0, 3, 0, 0, time.UTC)
	if err := s.UpsertProducts(ctx, "earthcare", []model.Product{
		{ProductKey: earthCARECollection, SourceID: "earthcare"},
		{ProductKey: jaxaCollection, SourceID: "earthcare"},
	}); err != nil {
		t.Fatal(err)
	}
	for collection, item := range map[string]string{
		earthCARECollection: "earthcare:ECA_EXBD_AC__TC__2B_sample",
		jaxaCollection:      "earthcare:gportal:ECA_J_AUX__3D_AXS_sample_vCa",
	} {
		if err := s.SaveOfficialBatch(ctx, WorkBatch{Product: collection, Days: []string{at.Format(time.DateOnly)}},
			[]model.Granule{{ID: item, Start: at}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RefreshEarthCAREBaselines(ctx); err != nil {
		t.Fatal(err)
	}
	preview, _, err := s.PreviewMAAP(ctx, earthCARECollection, at, at.Add(time.Hour), downloadfilter.Selection{BaselineMode: "latest"})
	if err != nil || len(preview.Segments) != 1 || preview.Segments[0].Unknown || strings.Join(preview.Segments[0].Baselines, ",") != "BD" {
		t.Fatalf("PostgreSQL MAAP preview %+v %v", preview, err)
	}
	for range 2 {
		progress, err := s.QueueMAAPPreview(ctx, earthCARECollection, true, at.AddDate(0, 0, -9), at.Add(time.Hour), at.AddDate(1, 0, 0))
		if err != nil || progress.Pending != 9 || progress.Failed != 0 {
			t.Fatalf("PostgreSQL MAAP preview queue %+v %v", progress, err)
		}
	}
	if batch, err := s.ClaimBatch(ctx, 31); err != nil || batch.Product != earthCARECollection || len(batch.Days) != 9 {
		t.Fatalf("PostgreSQL MAAP preview batch %+v %v", batch, err)
	}
	if _, err := s.writer.ExecContext(ctx, `DELETE FROM official_work WHERE product_key=?`, earthCARECollection); err != nil {
		t.Fatal(err)
	}
	listedMonth := MAAPMonth{Collection: "EarthCAREL2Products_MAAP", Month: at, Matched: 1, CheckedAt: time.Now()}
	for range 2 {
		if err := s.SaveMAAPMonth(ctx, listedMonth, []maapbaseline.Item{{Product: "AC__TC__2B", Observation: maapbaseline.Observation(at, "x_12055C"), Code: "BC"}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ConfirmMAAPMonth(ctx, listedMonth); err != nil {
		t.Fatal(err)
	}
	preview, _, err = s.PreviewMAAP(ctx, earthCARECollection, at, at.Add(time.Hour), downloadfilter.Selection{BaselineMode: "latest"})
	if err != nil || len(preview.Segments) != 1 || preview.Segments[0].Unknown || strings.Join(preview.Segments[0].Baselines, ",") != "BC" {
		t.Fatalf("PostgreSQL MAAP listing preview %+v %v", preview, err)
	}
	if maap, jaxa := s.EarthCAREBaselines(earthCARECollection), s.EarthCAREProcessingVersions(jaxaCollection); strings.Join(maap, ",") != "BD" || strings.Join(jaxa, ",") != "vCa" {
		t.Fatalf("PostgreSQL indexed EarthCARE revisions, MAAP=%v JAXA=%v", maap, jaxa)
	}
	product := model.Product{ProductKey: "modis:Ctest", SourceID: "modis", DataType: "MYD021KM", Cadence: "5m"}
	if err := s.UpsertProducts(ctx, "modis", []model.Product{product}); err != nil {
		t.Fatal(err)
	}
	products, err := s.Products(ctx, "modis")
	if err != nil || len(products) != 1 || products[0].LocalCovered {
		t.Fatalf("PostgreSQL product without local coverage: %+v, %v", products, err)
	}
	if _, err := s.writer.ExecContext(ctx, `INSERT INTO local_slots
		(product_key,slot_ts,path,filename,size,mtime_ns,state,detail,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, product.ProductKey, "2006-07-23T21:45:00Z",
		"/tmp/pg-coverage-one.hdf", "one.hdf", 4, int64(1), "ok", "", "2026-10-20T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	products, err = s.Products(ctx, "modis")
	if err != nil || len(products) != 1 || !products[0].LocalCovered {
		t.Fatalf("PostgreSQL product with local coverage: %+v, %v", products, err)
	}
	if products[0].FirstDay == nil || *products[0].FirstDay != "2006-07-23" ||
		products[0].LastDay == nil || *products[0].LastDay != "2006-07-23" {
		t.Fatalf("PostgreSQL product local date bounds: %+v", products[0])
	}
	archived := 0
	if err := s.VisitArchiveCalendar(ctx, []string{"goes18", "modis"}, 2006, func(row CalendarProductSpans) error {
		archived++
		if row.Product != product.ProductKey || len(row.Spans) != 1 || row.Spans[0] != [3]int{203, 204, 0} {
			t.Fatalf("PostgreSQL archive calendar: %+v", row)
		}
		return nil
	}); err != nil || archived != 1 {
		t.Fatalf("PostgreSQL archive calendar products: %d, %v", archived, err)
	}
	if _, err := s.RefreshCalendarArchiveCapacity(ctx); err != nil {
		t.Fatalf("refresh PostgreSQL archive capacity: %v", err)
	}
	if bytes, pending := s.CachedCalendarArchiveBytes(product.ProductKey, 2006); bytes == nil || *bytes != 4 || pending {
		t.Fatalf("PostgreSQL archive capacity: %v, pending=%t", bytes, pending)
	}
	var overview []CalendarProductSpans
	if err := s.VisitCalendarOverview(ctx, []string{"goes18", "modis"}, 2006, func(row CalendarProductSpans) error {
		overview = append(overview, row)
		return nil
	}); err != nil || len(overview) != 1 || overview[0].Product != product.ProductKey ||
		len(overview[0].Spans) != 1 || overview[0].Spans[0] != [3]int{203, 204, 0} {
		t.Fatalf("PostgreSQL calendar overview: %+v, %v", overview, err)
	}
	if _, err := s.CalendarOverviewRevisions(ctx, []string{"goes18", "modis", "earthcare"}, 2006); err != nil {
		t.Fatalf("PostgreSQL calendar overview revisions: %v", err)
	}
	if _, err := s.CalendarProductRevisions(ctx, []string{product.ProductKey, earthCARECollection}, 2006, true); err != nil {
		t.Fatalf("PostgreSQL calendar product revisions: %v", err)
	}
	start := time.Date(2006, 7, 23, 0, 0, 0, 0, time.UTC)
	assets := []model.Asset{
		{ID: "1", Name: "one.hdf", URL: "https://test.example.org/a/b/one.hdf?name=1", Size: 1099511627776},
		{ID: "2", Name: "two.hdf", URL: "https://test.example.org/a/b/two.hdf", Size: 4},
		{ID: "3", Name: "three.hdf", URL: "not-a-url", Size: 0},
	}
	granule := model.Granule{ID: "g1", SourceID: "modis", CollectionID: product.ProductKey,
		Start: start.Add(21*time.Hour + 45*time.Minute), Assets: assets}
	if err := s.SaveOfficialBatch(ctx, WorkBatch{Product: product.ProductKey,
		Days: []string{"2006-07-23"}}, []model.Granule{granule}); err != nil {
		t.Fatal(err)
	}
	// A provider page may repeat the same granule. It must not abort the
	// entire PostgreSQL index refresh or duplicate its assets.
	if err := s.SaveOfficialBatch(ctx, WorkBatch{Product: product.ProductKey,
		Days: []string{"2006-07-23"}}, []model.Granule{granule, granule}); err != nil {
		t.Fatalf("duplicate granule in one response: %v", err)
	}
	if err := s.RefreshCapacityProfiles(ctx); err != nil {
		t.Fatalf("read PostgreSQL capacity sample: %v", err)
	}
	estimates := s.EstimateOrderCapacity([]GroupProduct{{Collection: product.ProductKey}}, start, start.AddDate(0, 0, 1))
	if len(estimates) != 1 || estimates[0].Bytes == nil || *estimates[0].Bytes <= 1<<40 || estimates[0].Basis != "official_samples" {
		t.Fatalf("PostgreSQL capacity estimate: %+v", estimates)
	}
	var granuleCount, assetCount int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM pg_official_granule_keys
		WHERE product_key=?`, product.ProductKey).Scan(&granuleCount); err != nil || granuleCount != 1 {
		t.Fatalf("duplicate granule was not consolidated: %d %v", granuleCount, err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM official_assets
		WHERE product_key=?`, product.ProductKey).Scan(&assetCount); err != nil || assetCount != len(assets) {
		t.Fatalf("duplicate assets were not consolidated: %d %v", assetCount, err)
	}
	if _, err := s.ReplaceLocalFilesWithWarnings(ctx,
		[]LocalFile{{Path: "/tmp/pg-unrelated.hdf", Filename: "unrelated.hdf", Size: 5 << 30, MtimeNS: 1790610031212360399, State: "ok"}},
		"postgres-local-scan-regression", nil); err != nil {
		t.Fatalf("PostgreSQL local archive scan: %v", err)
	}
	t.Run("streamed archive scan", func(t *testing.T) {
		s.db.SetMaxOpenConns(1)
		defer s.db.SetMaxOpenConns(12)
		defer func() { s.archiveScanTempSpace = "" }()
		s.archiveScanTempSpace = "satellite_fixture_missing_tablespace"
		if changed, err := s.ReplaceLocalFileScan(ctx, nil,
			func(func(ScannedLocalFile) error) ([]string, error) {
				t.Fatal("scan started without the configured tablespace")
				return nil, nil
			}, func(LocalFile) {}); err == nil || changed {
			t.Fatalf("missing tablespace: changed=%t err=%v", changed, err)
		}
		var before, after string
		if err := s.db.QueryRowContext(ctx, "SHOW temp_tablespaces").Scan(&before); err != nil {
			t.Fatal(err)
		}
		s.archiveScanTempSpace = "pg_default"
		checkLocalFileScan(t, s)
		if err := s.db.QueryRowContext(ctx, "SHOW temp_tablespaces").Scan(&after); err != nil || after != before {
			t.Fatalf("archive scan changed the shared pool setting: before=%q after=%q err=%v", before, after, err)
		}
	})
	for _, asset := range assets {
		var url string
		var size int64
		if err := s.db.QueryRowContext(ctx, `SELECT url,size FROM official_assets WHERE filename=?`,
			asset.Name).Scan(&url, &size); err != nil {
			t.Fatal(err)
		}
		if url != asset.URL || size != asset.Size {
			t.Fatalf("asset was altered during normalization: %q %d", url, size)
		}
	}
	var storedSuffix sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT url_suffix FROM pg_official_asset_details WHERE filename=?`,
		"two.hdf").Scan(&storedSuffix); err != nil {
		t.Fatal(err)
	}
	if storedSuffix.Valid {
		t.Fatalf("canonical URL suffix was redundantly stored: %q", storedSuffix.String)
	}
	group, created, err := s.EnqueueDownloadGroup(ctx, "researcher", start, start.AddDate(1, 0, 0),
		[]GroupProduct{{Source: "modis", Provider: "modis", Collection: product.ProductKey,
			Selection: downloadfilter.Selection{Scenes: map[string][]string{"2006-07-23": {"21:45"}}}}})
	if err != nil || !created || group.Products != 1 {
		t.Fatalf("first group %+v created=%v err=%v", group, created, err)
	}
	group2, created, err := s.EnqueueDownloadGroup(ctx, "researcher", start, start.AddDate(1, 0, 0),
		[]GroupProduct{{Source: "modis", Provider: "modis", Collection: product.ProductKey,
			Selection: downloadfilter.Selection{Scenes: map[string][]string{"2006-07-23": {"21:45"}}}}})
	if err != nil || created || group2.ID != group.ID {
		t.Fatalf("idempotent group %+v created=%v err=%v", group2, created, err)
	}
	if err := s.SaveOfficialBatch(ctx, WorkBatch{Product: product.ProductKey,
		Days: []string{"2006-07-23"}}, []model.Granule{granule}); err != nil {
		t.Fatal(err)
	}
	var indexed int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM official_assets WHERE product_key=?`,
		product.ProductKey).Scan(&indexed); err != nil || indexed != len(assets) {
		t.Fatalf("repeated index refresh lost or duplicated assets: %d %v", indexed, err)
	}
	t.Run("MAAP inventory proof", func(t *testing.T) { checkMAAPAudit(t, s) })
}

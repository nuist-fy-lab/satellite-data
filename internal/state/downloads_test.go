package state

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/downloader"
	"github.com/nuist-fy-lab/satellite-data/internal/downloadfilter"
	_ "modernc.org/sqlite"
)

func TestDownloadClaimsAreProviderIsolated(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	start := time.Date(2026, 9, 24, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	if _, err := store.EnqueueDownloadRequest(ctx, "goes18", "goes", "goes18:ABI-L1b-RadF", start, end); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnqueueDownloadRequest(ctx, "modis", "modis", "modis:C123-LAADS", start, end); err != nil {
		t.Fatal(err)
	}
	modis, ok, err := store.ClaimDownloadRequest(ctx, "modis")
	if err != nil || !ok {
		t.Fatalf("claim modis ok=%v err=%v", ok, err)
	}
	if modis.ProviderID != "modis" {
		t.Fatalf("claimed provider %q", modis.ProviderID)
	}
	goes, ok, err := store.ClaimDownloadRequest(ctx, "goes")
	if err != nil || !ok {
		t.Fatalf("claim goes ok=%v err=%v", ok, err)
	}
	if goes.ProviderID != "goes" {
		t.Fatalf("claimed provider %q", goes.ProviderID)
	}
}

func TestEarthCAREOrdersAreIdempotentForSameOwnerAndScope(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	start := time.Date(2026, 7, 19, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 1)
	first, err := store.EnqueueSelectedDownloadRequestOwned(t.Context(), "alice", "earthcare", "earthcare", "earthcare:EarthCAREL2Products_MAAP:ACM_CAP_2B", start, end, downloadfilter.Selection{ProcessingBaseline: "BC"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.EnqueueSelectedDownloadRequestOwned(t.Context(), "alice", "earthcare", "earthcare", "earthcare:EarthCAREL2Products_MAAP:ACM_CAP_2B", start, end, downloadfilter.Selection{ProcessingBaseline: "BC"})
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != first.ID {
		t.Fatalf("duplicate EarthCARE order created id=%d, want %d", second.ID, first.ID)
	}
	var count int
	if err := store.db.QueryRow("SELECT count(*) FROM download_requests WHERE source_id='earthcare'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("EarthCARE order count=%d, want 1", count)
	}
}

func TestDownloadRequestUpdatesRespectTimestampAndIDCursor(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()
	start := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)
	first, err := store.EnqueueDownloadRequest(ctx, "goes18", "goes", "goes18:a", start, start.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.EnqueueDownloadRequest(ctx, "goes18", "goes", "goes18:b", start, start.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	stamp := time.Date(2026, 10, 5, 12, 0, 0, 123456000, time.UTC)
	if _, err := store.writer.ExecContext(ctx, "UPDATE download_requests SET updated_at=? WHERE id IN (?,?)",
		formatTime(stamp), first.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	items, err := store.DownloadRequestUpdates(ctx, 10, stamp, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != second.ID {
		t.Fatalf("updates=%+v want only id=%d", items, second.ID)
	}
}

func TestDownloadRequestUpdatesReturnOldRequestAfterChange(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()
	start := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)
	old, err := store.EnqueueDownloadRequest(ctx, "goes18", "goes", "goes18:old", start, start.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	cursor := time.Now().UTC()
	if _, err := store.writer.ExecContext(ctx, "UPDATE download_requests SET updated_at=? WHERE id=?",
		formatTime(cursor.Add(time.Second)), old.ID); err != nil {
		t.Fatal(err)
	}
	items, err := store.DownloadRequestUpdates(ctx, 10, cursor, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != old.ID {
		t.Fatalf("updates=%+v want id=%d", items, old.ID)
	}
}

func TestTransferProgressDoesNotFinishDiscovery(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()
	start := time.Date(2023, 6, 1, 0, 0, 0, 0, time.UTC)
	request, err := store.EnqueueDownloadRequest(ctx, "goes18", "goes", "goes18:ABI-L1b-RadF", start, start.AddDate(0, 1, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AdvanceDownloadRequest(ctx, request.ID, start.Add(time.Hour), 1, []DownloaderTaskRef{{ID: 1, Key: "sample", Filename: "sample.nc"}}, false); err != nil {
		t.Fatal(err)
	}
	summary := DownloadTransferSummary{Total: 1, Known: 1, Done: 1}
	transfer := DownloadTransferRequest{ID: request.ID, AssetsQueued: 1}
	if err := store.UpdateDownloadTransferState(ctx, transfer, summary); err != nil {
		t.Fatal(err)
	}
	request, err = store.DownloadRequest(ctx, request.ID)
	if err != nil || request.State != "pending" || request.FilesDone != 1 || !request.CompletedAt.IsZero() {
		t.Fatalf("pending progress=%+v err=%v", request, err)
	}
	_, claimed, err := store.ClaimDownloadRequest(ctx, "goes")
	if err != nil || !claimed {
		t.Fatalf("claim=%v err=%v", claimed, err)
	}
	if err := store.UpdateDownloadTransferState(ctx, transfer, summary); err != nil {
		t.Fatal(err)
	}
	request, err = store.DownloadRequest(ctx, request.ID)
	if err != nil || request.State != "discovering" || request.FilesDone != 1 {
		t.Fatalf("discovering progress=%+v err=%v", request, err)
	}
	if err := store.AdvanceDownloadRequest(ctx, request.ID, request.End, 0, nil, true); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateDownloadTransferState(ctx, transfer, summary); err != nil {
		t.Fatal(err)
	}
	request, err = store.DownloadRequest(ctx, request.ID)
	if err != nil || request.State != "done" || request.FilesDone != 1 || request.CompletedAt.IsZero() {
		t.Fatalf("done=%+v err=%v", request, err)
	}
}

func TestDownloadTransferPagingRejectsProgressForAnOlderTaskSet(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	request, err := store.EnqueueDownloadRequest(ctx, "modis", "modis", "modis:fixture", start, start.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	refs := []DownloaderTaskRef{{ID: 41}, {ID: 18}, {ID: 7}}
	if err := store.AdvanceDownloadRequest(ctx, request.ID, start.Add(time.Minute), 3, refs, false); err != nil {
		t.Fatal(err)
	}
	transfer := DownloadTransferRequest{ID: request.ID, AssetsQueued: 3}
	page, err := store.DownloadRequestTaskIDs(ctx, request.ID, 0, make([]int64, 0, 2))
	if err != nil || len(page) != 2 || page[0] != 7 || page[1] != 18 {
		t.Fatalf("first page: %v, %v", page, err)
	}
	page, err = store.DownloadRequestTaskIDs(ctx, request.ID, page[1], page)
	if err != nil || len(page) != 1 || page[0] != 41 {
		t.Fatalf("second page: %v, %v", page, err)
	}
	if err := store.AdvanceDownloadRequest(ctx, request.ID, request.End, 1, []DownloaderTaskRef{{ID: 11}}, true); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateDownloadTransferState(ctx, transfer, DownloadTransferSummary{Total: 3, Known: 3, Done: 3}); err != nil {
		t.Fatal(err)
	}
	request, err = store.DownloadRequest(ctx, request.ID)
	if err != nil || request.State != "transferring" || request.FilesDone != 0 || request.AssetsQueued != 4 {
		t.Fatalf("stale progress was applied: %+v, %v", request, err)
	}
}

func TestDownloadSelectionSurvivesRestartAndMigratesOldSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite3")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(downloadSchema); err != nil {
		t.Fatal(err)
	}
	db.Close()
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2023, 6, 1, 0, 0, 0, 0, time.UTC)
	item, err := store.EnqueueSelectedDownloadRequest(t.Context(), "goes18", "goes", "goes18:ABI-L1b-RadF", start, start.AddDate(0, 1, 0), downloadfilter.Selection{Band: 6, Times: []string{"01:00", "00:00"}})
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	store, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	item, err = store.DownloadRequest(t.Context(), item.ID)
	if err != nil || item.Selection.Band != 6 || len(item.Selection.Times) != 2 || item.Selection.Times[0] != "00:00" {
		t.Fatalf("restored=%+v err=%v", item, err)
	}
	if _, _, err := store.ClaimDownloadRequest(t.Context(), "goes"); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadHistoryPaginationIsBoundedAndUserScoped(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	start := time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 108; i++ {
		owner := "user-a"
		if i%2 == 1 {
			owner = "user-b"
		}
		if _, err := store.EnqueueSelectedDownloadRequestOwned(t.Context(), owner, "modis", "modis", "modis:sample", start, start.AddDate(0, 0, 1), downloadfilter.Selection{}); err != nil {
			t.Fatal(err)
		}
	}
	first, total, err := store.DownloadRequestsPage(t.Context(), 1, 50)
	if err != nil || total != 108 || len(first) != 50 || first[0].ID != 108 {
		t.Fatalf("page1 total=%d len=%d first=%+v err=%v", total, len(first), first[0], err)
	}
	second, total, err := store.DownloadRequestsPage(t.Context(), 2, 50)
	if err != nil || total != 108 || len(second) != 50 || second[0].ID != 58 {
		t.Fatalf("page2 total=%d len=%d err=%v", total, len(second), err)
	}
	last, total, err := store.DownloadRequestsPage(t.Context(), 3, 50)
	if err != nil || total != 108 || len(last) != 8 || last[0].ID != 8 {
		t.Fatalf("last total=%d len=%d err=%v", total, len(last), err)
	}
	owned, total, err := store.DownloadRequestsOwnedPage(t.Context(), 2, 50, "user-a")
	if err != nil || total != 54 || len(owned) != 4 {
		t.Fatalf("owner total=%d len=%d err=%v", total, len(owned), err)
	}
	for _, item := range owned {
		if item.ID%2 != 1 {
			t.Fatalf("leaked another user's request: %d", item.ID)
		}
	}
	for _, args := range [][2]int{{0, 50}, {1, 51}, {-2, 50}, {1000001, 50}} {
		if _, _, err := store.DownloadRequestsPage(t.Context(), args[0], args[1]); err == nil {
			t.Fatalf("invalid pagination accepted: %v", args)
		}
	}
}

func TestDownloadOwnershipMigrationKeepsExistingOrdersPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite3")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(downloadSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE download_requests ADD COLUMN selection_json TEXT NOT NULL DEFAULT '{}'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO download_requests(source_id,provider_id,collection_id,start_ts,end_ts,cursor_ts,state,requested_at,updated_at)
	VALUES('goes18','goes','goes18:ABI-L1b-RadF','2024-01-01T00:00:00Z','2024-01-02T00:00:00Z','2024-01-01T00:00:00Z','done','2024-01-01T00:00:00Z','2024-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2024, 1, 3, 0, 0, 0, 0, time.UTC)
	owned, err := store.EnqueueSelectedDownloadRequestOwned(t.Context(), "user-a", "goes18", "goes", "goes18:ABI-L1b-RadF", start, start.AddDate(0, 0, 1), downloadfilter.Selection{})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.DownloadRequestOwned(t.Context(), 1, "user-a"); err != sql.ErrNoRows {
		t.Fatalf("legacy order visible to user: %v", err)
	}
	if _, err := store.DownloadRequestOwned(t.Context(), owned.ID, "user-b"); err != sql.ErrNoRows {
		t.Fatalf("other user's order visible: %v", err)
	}
	items, err := store.DownloadRequestsOwned(t.Context(), 20, "user-a")
	if err != nil || len(items) != 1 || items[0].ID != owned.ID || items[0].OwnerUserID != "user-a" {
		t.Fatalf("owned order not retained: %+v err=%v", items, err)
	}
	all, err := store.DownloadRequests(t.Context(), 20)
	if err != nil || len(all) != 2 || all[1].OwnerUserID != "" {
		t.Fatalf("legacy migration changed history: %+v err=%v", all, err)
	}
}

func TestMAAPDownloadWindow(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "maap.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const key = "earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B"
	const alias = "earthcare:EarthCAREL2InstChecked_MAAP:ACM_CAP_2B"
	if _, err := s.DownloadSelection("earthcare", key, downloadfilter.Selection{ProcessingBaseline: "AD"}); err == nil {
		t.Fatal("old explicit baseline accepted")
	}
	at := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	r, err := s.EnqueueDownloadRequest(t.Context(), "earthcare", "earthcare", key, at, at.Add(time.Hour))
	if err != nil || !slices.Equal(r.Selection.AllowedBaselines, []string{"BA", "BC", "BD"}) {
		t.Fatalf("missing snapshot: %+v %v", r, err)
	}
	s.earthcareBaselines.Store(&earthcareBaselineSummary{alias: {"BA", "BD", "CA"}, "earthcare:GPortal:ACM_CAP_2B": {"ZZ"}})
	if got := s.MAAPDownloadBaselines(key); !slices.Equal(got, []string{"BC", "BD", "CA"}) {
		t.Fatal(got)
	}
	loaded, err := s.DownloadRequest(t.Context(), r.ID)
	if err != nil || !slices.Equal(loaded.Selection.AllowedBaselines, []string{"BA", "BC", "BD"}) {
		t.Fatalf("window drift: %+v %v", loaded, err)
	}
	if _, err := s.DownloadSelection("earthcare", "earthcare:GPortal:ACM_CAP_2B", downloadfilter.Selection{ProcessingVersion: "vCb"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DownloadSelection("earthcare", "earthcare:EarthCAREOrbitData_MAAP:MPL_ORBSCT", downloadfilter.Selection{}); err == nil {
		t.Fatal("unindexed product must not allow an unbounded order")
	}
}

func TestRecoverEarthCAREOrdersWithoutCompanions(t *testing.T) {
	var summary DownloadTransferSummary
	summary.Add(3, []downloader.TaskStatus{{State: "skipped", LastError: "obsolete"}, {State: "done"}})
	if summary.Total != 2 || summary.Known != 1 || summary.Done != 1 || summary.LastError != "" {
		t.Fatalf("skipped task counted as work: %+v", summary)
	}
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "orders.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	for i := range 2 {
		start := at.Add(time.Duration(i) * time.Hour)
		r, err := s.EnqueueDownloadRequest(ctx, "earthcare", "earthcare", "earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B", start, start.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		refs := []DownloaderTaskRef{{ID: 1, Key: "hdr", Filename: "product.hDr"}, {ID: 3, Key: "jpg", Filename: "quicklook.JpEg"}, {ID: 2, Key: "h5", Filename: "product.h5"}}
		if err = s.AdvanceDownloadRequest(ctx, r.ID, r.End, 1, refs[:i+2], true); err != nil {
			t.Fatal(err)
		}
		if err = s.RecoverDownloadRequests(ctx); err != nil {
			t.Fatal(err)
		}
		got, err := s.DownloadRequest(ctx, r.ID)
		if err != nil || got.AssetsQueued != i || got.State != []string{"done", "transferring"}[i] {
			t.Fatalf("unexpected request %+v %v", got, err)
		}
		ids, err := s.DownloadRequestTaskIDs(ctx, r.ID, 0, make([]int64, 0, 10))
		if err != nil || len(ids) != i || i == 1 && ids[0] != 2 {
			t.Fatalf("refs %v %v", ids, err)
		}
	}
}

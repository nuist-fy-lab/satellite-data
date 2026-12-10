package state

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	dataplanemodel "github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
	"github.com/nuist-fy-lab/satellite-data/internal/downloadfilter"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

func TestBatchOrdersAreAtomicOwnedAndIdempotent(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	start := time.Date(2023, 5, 3, 0, 0, 0, 0, time.UTC)
	specs := []GroupProduct{
		{Source: "modis", Provider: "modis", Collection: "modis:C1", Selection: downloadfilter.Selection{}},
		{Source: "goes18", Provider: "goes", Collection: "goes18:ABI-L1b-RadF", Selection: downloadfilter.Selection{}},
	}
	group, created, err := s.EnqueueDownloadGroup(ctx, "user-1", start, start.AddDate(0, 0, 2), specs)
	if err != nil || !created || group.Products != 2 || group.ID <= 0 || group.State != "running" {
		t.Fatalf("invalid batch: %+v created=%v err=%v", group, created, err)
	}
	// Reversing products is the same logical batch; no children are created.
	groupAgain, created, err := s.EnqueueDownloadGroup(ctx, "user-1", start, start.AddDate(0, 0, 2),
		[]GroupProduct{specs[1], specs[0]})
	if err != nil || created || groupAgain.ID != group.ID || len(groupAgain.Downloads) != 2 {
		t.Fatalf("identical submission produced duplicates: %+v created=%t err=%v", groupAgain, created, err)
	}
	other, created, err := s.EnqueueDownloadGroup(ctx, "user-2", start, start.AddDate(0, 0, 2), specs)
	if err != nil || !created || other.ID == group.ID {
		t.Fatalf("different owners shared a private parent order: %+v %v", other, err)
	}
	if _, err := s.DownloadGroupOwned(ctx, group.ID, "user-2"); err == nil {
		t.Fatal("private group leaked across owners")
	}
	if _, _, err := s.EnqueueDownloadGroup(ctx, "user-1", start, start.AddDate(0, 0, 1),
		[]GroupProduct{specs[0], specs[0]}); err == nil {
		t.Fatal("duplicates accepted")
	}
	all, err := s.DownloadGroupsByOwner(ctx, "user-1", 30)
	if err != nil || len(all) != 1 {
		t.Fatalf("wrong group list: %+v %v", all, err)
	}
	if requests, err := s.DownloadRequests(ctx, 100); err != nil || len(requests) != 4 {
		t.Fatalf("atomic child count wrong: %d %v", len(requests), err)
	}
}

func TestCalendarYearBackfillOnlyUnknownAndIsIdempotent(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "calendar.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	key := "modis:C1443536017-LAADS"
	if err := s.UpsertProducts(ctx, "modis", []model.Product{{ProductKey: key, SourceID: "modis"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.EnqueueMissingCalendarYear(ctx, key, 2023); err != nil {
		t.Fatal(err)
	}
	var first int
	if err := s.db.QueryRow("SELECT count(*) FROM official_work WHERE product_key=?", key).Scan(&first); err != nil || first != 365 {
		t.Fatalf("missing 365-day backfill: %d %v", first, err)
	}
	if err := s.EnqueueMissingCalendarYear(ctx, key, 2023); err != nil {
		t.Fatal(err)
	}
	var again int
	if err := s.db.QueryRow("SELECT count(*) FROM official_work WHERE product_key=?", key).Scan(&again); err != nil || again != first {
		t.Fatalf("refresh requeued or duplicated pending dates: %d %v", again, err)
	}
	if _, err := s.writer.ExecContext(ctx, "DELETE FROM official_work WHERE product_key=? AND day=?", key, "2023-01-01"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(ctx, `INSERT INTO official_days(product_key,day,state,refreshed_at)
	 VALUES(?,?,?,?)`, key, "2023-01-01", "present", time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if err := s.EnqueueMissingCalendarYear(ctx, key, 2023); err != nil {
		t.Fatal(err)
	}
	var shouldNotRequeue int
	if err := s.db.QueryRow("SELECT count(*) FROM official_work WHERE product_key=? AND day=?", key, "2023-01-01").Scan(&shouldNotRequeue); err != nil || shouldNotRequeue != 0 {
		t.Fatalf("already-indexed day was requeued: %d %v", shouldNotRequeue, err)
	}
}

func TestVerifiedReuseCandidateNeedsIdentityAndUnchangedLocalMetadata(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "archives.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	want := recordVerifiedArchiveFixture(t, s, "sample.hdf", "modis", "modis:C1", "modis:G1", "asset-1")
	entry, found, err := s.FindVerifiedArchiveAsset(ctx, "modis", "modis:C1", "modis:G1", "asset-1", "sample.hdf")
	if err != nil || !found || entry != want {
		t.Fatalf("valid reuse index missed: %+v %t %v", entry, found, err)
	}
	for _, tc := range []struct{ source, collection, granule, asset, name string }{
		{"viirs", "modis:C1", "modis:G1", "asset-1", "sample.hdf"},
		{"modis", "modis:C2", "modis:G1", "asset-1", "sample.hdf"},
		{"modis", "modis:C1", "modis:G2", "asset-1", "sample.hdf"},
		{"modis", "modis:C1", "modis:G1", "asset-2", "sample.hdf"},
		{"modis", "modis:C1", "modis:G1", "asset-1", "unrelated.hdf"},
	} {
		if _, yes, err := s.FindVerifiedArchiveAsset(ctx, tc.source, tc.collection, tc.granule, tc.asset, tc.name); err != nil || yes {
			t.Fatalf("false cross-product reuse for %+v: yes=%v err=%v", tc, yes, err)
		}
	}
	if _, err := s.writer.ExecContext(ctx, "UPDATE local_files SET mtime_ns=mtime_ns+1 WHERE path=?", want.Path); err != nil {
		t.Fatal(err)
	}
	if _, yes, err := s.FindVerifiedArchiveAsset(ctx, "modis", "modis:C1", "modis:G1", "asset-1", "sample.hdf"); err != nil || yes {
		t.Fatalf("stale local file index was reused: %t %v", yes, err)
	}
}

func TestVerifiedArchiveAliasNeedsIdentityOfTheOfficialObject(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "archive.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	const first = "earthcare:EarthCAREL2InstChecked_MAAP:AC__TC__2B"
	const second = "earthcare:EarthCAREL2Products_MAAP:AC__TC__2B"
	const locator = "https://example.invalid/record.h5"
	want := recordVerifiedArchiveFixture(t, s, "record.h5", "earthcare", first, "earthcare:item", "enclosure_h5")
	if _, err := s.writer.ExecContext(ctx, `INSERT INTO official_assets(product_key,slot_ts,granule_id,filename,url,size)
		VALUES(?,?,?,?,?,?)`, first, "2026-07-12T17:01:09Z", "earthcare:item", "record.h5", locator, want.Size); err != nil {
		t.Fatal(err)
	}
	got, found, err := s.FindVerifiedArchiveAlias(ctx, "earthcare", second, "earthcare:item", "record.h5", locator)
	if err != nil || !found || got != want {
		t.Fatalf("expected original verification: %+v %t %v", got, found, err)
	}
	if _, found, err := s.FindVerifiedArchiveAlias(ctx, "earthcare", second, "earthcare:item", "record.h5", locator+"?another"); err != nil || found {
		t.Fatalf("same filename alone must not reuse a proof: %t %v", found, err)
	}
}

func TestEarthCAREArchiveSHA256RequiresMatchingFileAndOfficialIdentity(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "archive.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	const collection = "earthcare:EarthCAREL2InstChecked_MAAP:AC__TC__2B"
	const alias = "earthcare:EarthCAREL2Products_MAAP:AC__TC__2B"
	const url = "https://example.invalid/record.h5"
	file := recordVerifiedArchiveFixture(t, s, "record.h5", "earthcare", collection, "earthcare:item", "h5")
	info, err := os.Stat(file.Path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(ctx, `INSERT INTO official_assets(product_key,slot_ts,granule_id,filename,url,size)
		VALUES(?,?,?,?,?,?)`, collection, "2026-07-12T17:01:09Z", "earthcare:item", "record.h5", url, file.Size); err != nil {
		t.Fatal(err)
	}
	query := dataplanemodel.ArchiveProofQuery{
		Path: file.Path, Size: file.Size, MtimeNS: info.ModTime().UnixNano(), CollectionID: collection,
		GranuleID: "earthcare:item", AssetID: "h5", URL: url,
	}
	assertDigest := func(q dataplanemodel.ArchiveProofQuery, want string) {
		t.Helper()
		if hash, err := s.EarthCAREArchiveSHA256(ctx, q); err != nil || hash != want {
			t.Fatalf("archive proof=%q want=%q err=%v", hash, want, err)
		}
	}
	assertDigest(query, file.SHA256)
	query.MtimeNS++
	assertDigest(query, "")
	query.MtimeNS--
	query.CollectionID = alias
	assertDigest(query, file.SHA256)
	query.URL += "?different"
	assertDigest(query, "")
	if err := s.RecordVerifiedArchiveFile(ctx, file.Path, file.Size, query.MtimeNS, file.SHA256, "earthcare", collection, query.GranuleID, "record.h5"); err != nil {
		t.Fatal(err)
	}
	query.CollectionID, query.URL = collection, url
	assertDigest(query, file.SHA256)
	query.CollectionID = alias
	if err := s.RecordVerifiedArchiveFile(ctx, file.Path, file.Size, query.MtimeNS, file.SHA256, "earthcare", collection, query.GranuleID, url); err != nil {
		t.Fatal(err)
	}
	query.URL = url
	assertDigest(query, file.SHA256)
	query.GranuleID = "earthcare:other"
	assertDigest(query, "")
}

func recordVerifiedArchiveFixture(t *testing.T, s *Store, filename, source, collection, item, asset string) ArchiveReuseCandidate {
	t.Helper()
	path := filepath.Join(t.TempDir(), filename)
	contents := []byte("archive reuse test data for " + filename)
	if err := os.WriteFile(path, contents, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(contents)
	digest := hex.EncodeToString(sum[:])
	mtime := info.ModTime().UnixNano()
	if err := s.RecordVerifiedArchiveFile(t.Context(), path, info.Size(), mtime, digest, source, collection, item, asset); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(t.Context(), `INSERT INTO local_files(path,filename,size,mtime_ns,state,updated_at)
		VALUES(?,?,?,?,?,?)`, path, filename, info.Size(), mtime, "ok", time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	return ArchiveReuseCandidate{Path: path, Size: info.Size(), SHA256: digest}
}

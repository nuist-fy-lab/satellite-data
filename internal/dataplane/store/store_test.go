package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
)

func TestEquivalentCollectionsShareAFileTransfer(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "record.h5")
	content := []byte("test satellite asset")
	if err := os.WriteFile(path, content, 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	s, err := Open(filepath.Join(dir, "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	spec := model.TaskSpec{
		Key: "existing-calval-key", SourceID: "earthcare", CollectionID: "calval", GranuleID: "record-BC",
		AssetID: "h5", Name: "record.h5", URL: "https://example.invalid/record.h5",
		RelativeDir: "AC__TC__2B/20260712", AuthRef: "earthcare", Size: int64(len(content)),
	}
	alias := spec
	alias.Key, alias.CollectionID, alias.AssetID = "commissioning-key", "commissioning", "enclosure"
	type result struct {
		task model.Task
		new  bool
		err  error
	}
	results := make(chan result, 2)
	for _, request := range []model.TaskSpec{spec, alias} {
		go func() {
			task, created, err := s.Enqueue(ctx, request)
			results <- result{task, created, err}
		}()
	}
	a, b := <-results, <-results
	if a.err != nil || b.err != nil || a.task.ID != b.task.ID || a.new == b.new {
		t.Fatalf("simultaneous requests did not share a task: %+v %+v", a, b)
	}
	for _, request := range []model.TaskSpec{spec, alias} {
		task, created, err := s.AdoptVerified(ctx, request, path, hex.EncodeToString(sum[:]), int64(len(content)))
		if err != nil || created || task.ID != a.task.ID || task.State != "queued" {
			t.Fatalf("adoption must reuse a pending alias: %+v %t %v", task, created, err)
		}
	}
	for _, different := range []struct {
		key    string
		change func(*model.TaskSpec)
	}{
		{"another-url", func(s *model.TaskSpec) { s.URL += "?revision=2" }},
		{"another-path", func(s *model.TaskSpec) { s.RelativeDir = "other/20260712" }},
		{"another-etag", func(s *model.TaskSpec) { s.ETag = `"another-version"` }},
	} {
		variant := alias
		variant.Key, variant.CollectionID = different.key, "validated"
		different.change(&variant)
		distinct, created, err := s.Enqueue(ctx, variant)
		if err != nil || !created || distinct.ID == a.task.ID {
			t.Fatalf("different object/publication should have a separate task: %+v %t %v", distinct, created, err)
		}
	}
}

func TestEarthCAREAuthorizationWaitFollowsDistributor(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	wait := func(product, key string) model.Task {
		t.Helper()
		task, _, err := s.Enqueue(ctx, model.TaskSpec{
			SourceID: "earthcare", CollectionID: product, GranuleID: key, Key: key,
			Name: key + ".h5", URL: "https://example.invalid/" + key + ".h5",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WaitForAuth(ctx, task.ID, errors.New("credentials unavailable")); err != nil {
			t.Fatal(err)
		}
		return task
	}
	maap := wait("earthcare:EarthCAREL1Validated_MAAP:CPR_NOM_1B", "maap")
	jaxa := wait("earthcare:GPortal:CPR_NOM_1B", "jaxa")
	if err := s.ReleaseWaitingAuth(ctx, "earthcare", "earthcare:jaxa"); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []struct {
		id    int64
		state string
	}{{maap.ID, "waiting_auth"}, {jaxa.ID, "queued"}} {
		got, err := scanTask(s.db.QueryRowContext(ctx, taskSelect+" WHERE id=?", expected.id))
		if err != nil || got.State != expected.state {
			t.Fatalf("task %d: expected %s, got %s (%v)", expected.id, expected.state, got.State, err)
		}
	}
}

func TestMissing404EvidencePersistsAndResets(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	item, _, err := s.Enqueue(ctx, model.TaskSpec{Key: "missing", SourceID: "modis", Name: "file", URL: "https://example.invalid/file"})
	if err != nil {
		t.Fatal(err)
	}
	claim := func() model.Task {
		t.Helper()
		if _, err := s.db.Exec(`UPDATE tasks SET next_attempt_ns=0 WHERE id=?`, item.ID); err != nil {
			t.Fatal(err)
		}
		v, ok, err := s.ClaimTransfer(ctx, "modis")
		if err != nil || !ok {
			t.Fatalf("claim: %v %v", ok, err)
		}
		return v
	}
	first := time.Now().UTC().Add(-7 * time.Hour)
	task := claim()
	if err := s.FinishTransferFailure(ctx, task, errors.New("404"), time.Second, true, false, first); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishTransferFailure(ctx, task, errors.New("stale"), time.Second, true, false, first); err == nil {
		t.Fatal("stale claim accepted")
	}
	task = claim()
	if err := s.FinishTransferFailure(ctx, task, errors.New("timeout"), time.Second, false, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	task = claim()
	if task.Missing404Count != 1 || !task.First404At.Equal(first) {
		t.Fatalf("evidence lost across mixed error/restart: %+v", task)
	}
	if err := s.FinishTransferFailure(ctx, task, errors.New("404"), time.Second, true, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.RetryTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	task = claim()
	if task.Missing404Count != 0 || !task.First404At.IsZero() {
		t.Fatalf("manual retry did not reset evidence: %+v", task)
	}
	if err := s.FinishTransferFailure(ctx, task, errors.New("404"), time.Second, true, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	task = claim()
	if err := s.MarkDownloaded(ctx, task, "/tmp/file", 1); err != nil {
		t.Fatal(err)
	}
	task, err = s.Task(ctx, task.ID)
	if err != nil || task.Missing404Count != 0 || !task.First404At.IsZero() {
		t.Fatalf("download did not reset evidence: %+v %v", task, err)
	}
}

func TestRecoverPrioritizesInterruptedDownloadsOverNewTasks(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	enqueue := func(key string) int64 {
		t.Helper()
		task, _, err := s.Enqueue(ctx, model.TaskSpec{Key: key, SourceID: "viirs", Name: key})
		if err != nil {
			t.Fatal(err)
		}
		return task.ID
	}
	fresh := enqueue("fresh.nc")
	legacy := enqueue("previous-restart.nc")
	active := enqueue("downloading.nc")
	central := enqueue("central-restart.nc")
	upstream := enqueue("upstream-retry.nc")
	staged := enqueue("promoting.nc")
	const upstreamError = "upstream returned HTTP 503"
	future := time.Now().Add(time.Hour).UnixNano()
	for _, setup := range []struct {
		id    int64
		state string
		error string
		path  string
		size  int64
	}{
		{legacy, "queued", "recovered after downloader restart", "", 0},
		{active, "downloading", "", "", 0},
		{central, "retry_wait", `central access service unavailable: dial unix: no such file or directory`, "", 0},
		{upstream, "retry_wait", upstreamError, "", 0},
		{staged, "promoting", "", "/tmp/staged.nc", 123},
	} {
		if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET next_attempt_ns=?,attempts=2,
			state=?,last_error=?,staging_path=?,observed_size=? WHERE id=?`,
			future, setup.state, setup.error, setup.path, setup.size, setup.id); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := s.Recover(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []int64{legacy, active, central, fresh} {
		task, ok, err := s.ClaimTransfer(ctx, "viirs")
		if !ok || err != nil || task.ID != want || task.LastError != "" || !task.NextAttemptAt.IsZero() ||
			(want != fresh && task.Attempts != 3) {
			t.Fatalf("recovered claim=%+v ok=%t err=%v, want %d", task, ok, err, want)
		}
	}
	upstreamTask, err := s.Task(ctx, upstream)
	if err != nil || upstreamTask.State != "retry_wait" || upstreamTask.LastError != upstreamError ||
		upstreamTask.NextAttemptAt.UnixNano() != future || upstreamTask.Attempts != 2 {
		t.Fatalf("unrelated upstream retry changed during recovery: %+v, %v", upstreamTask, err)
	}
	task, ok, err := s.ClaimVerify(ctx, "viirs")
	if !ok || err != nil || task.ID != staged || task.LastError != "" || task.StagingPath != "/tmp/staged.nc" || task.ObservedSize != 123 {
		t.Fatalf("interrupted promotion lost its staged data: %+v %t %v", task, ok, err)
	}
}

func TestAdoptVerifiedSharesExistingAcrossOrders(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	spec := model.TaskSpec{
		Key: "global-unique-satellite-asset", SourceID: "modis",
		CollectionID: "modis:MYD06", GranuleID: "modis:granule-1", AssetID: "asset",
		Name: "cloud.hdf", URL: "https://example.invalid/archive/cloud.hdf",
		RelativeDir: "modis/2026"}
	digest := strings.Repeat("a", 64)
	first, created, err := s.AdoptVerified(ctx, spec, "/archive/cloud.hdf", digest, 1024)
	if err != nil || !created || first.State != "done" || first.SHA256 != digest {
		t.Fatalf("adopt=%+v created=%v err=%v", first, created, err)
	}
	second, created, err := s.AdoptVerified(ctx, spec, "/other/cloud.hdf", strings.Repeat("b", 64), 1024)
	if err != nil || created || second.ID != first.ID || second.ArchivePath != first.ArchivePath {
		t.Fatalf("cross-order archive silently replaced: %+v created=%v err=%v", second, created, err)
	}
	shared, created, err := s.Enqueue(ctx, spec)
	if err != nil || created || shared.ID != first.ID {
		t.Fatalf("second order did not reuse completed download: %+v %v %v", shared, created, err)
	}
	newTask := spec
	newTask.Key = "already-downloading"
	queued, created, err := s.Enqueue(ctx, newTask)
	if err != nil || !created {
		t.Fatal(err)
	}
	nowAdopted, created, err := s.AdoptVerified(ctx, newTask, "/archive/cloud.hdf", digest, 1024)
	if err != nil || created || nowAdopted.ID != queued.ID || nowAdopted.State != "queued" {
		t.Fatalf("active queue replaced with adopted archive: %+v created=%v err=%v", nowAdopted, created, err)
	}
}

func TestOfficialChecksumMigrationPreservesOldQueueAndVerificationStatus(t *testing.T) {
	name := filepath.Join(t.TempDir(), "existing.sqlite3")
	legacy, err := sql.Open("sqlite", name)
	if err != nil {
		t.Fatal(err)
	}
	// Recreate the legacy queue schema without the new verification fields.
	legacySchema := `CREATE TABLE tasks(
	  id INTEGER PRIMARY KEY AUTOINCREMENT,task_key TEXT NOT NULL UNIQUE,
	  source_id TEXT NOT NULL,collection_id TEXT NOT NULL,granule_id TEXT NOT NULL,
	  asset_id TEXT NOT NULL,filename TEXT NOT NULL,url TEXT NOT NULL,
	  auth_ref TEXT NOT NULL DEFAULT '',relative_dir TEXT NOT NULL,
	  expected_size INTEGER NOT NULL DEFAULT 0,etag TEXT NOT NULL DEFAULT '',
	  media_type TEXT NOT NULL DEFAULT '',state TEXT NOT NULL DEFAULT 'queued',
	  attempts INTEGER NOT NULL DEFAULT 0,next_attempt_ns INTEGER NOT NULL DEFAULT 0,
	  observed_size INTEGER NOT NULL DEFAULT 0,sha256 TEXT NOT NULL DEFAULT '',
	  staging_path TEXT NOT NULL DEFAULT '',archive_path TEXT NOT NULL DEFAULT '',
	  last_error TEXT NOT NULL DEFAULT '',requested_at TEXT NOT NULL,
	  started_at TEXT NOT NULL DEFAULT '',completed_at TEXT NOT NULL DEFAULT '',
	  updated_at TEXT NOT NULL);
	INSERT INTO tasks(task_key,source_id,collection_id,granule_id,asset_id,filename,url,relative_dir,requested_at,updated_at)
	VALUES('legacy-modis','modis','modis:collection','modis:G123-LAADS','123','cloud.hdf','https://example.invalid/cloud.hdf','modis/2023','2026-10-08T12:00:00Z','2026-10-08T12:00:00Z');`
	if _, err := legacy.Exec(legacySchema); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	state, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	queued, err := state.TaskByKey(ctx, "legacy-modis")
	if err != nil || queued.State != "queued" || queued.ID != 1 {
		t.Fatalf("legacy task missing after migration: %+v %v", queued, err)
	}
	if err := state.CompleteWithOfficial(ctx, queued.ID, "/archive/cloud.hdf", "0123456789", 123, "verified", "MD5", "aaaa"); err != nil {
		t.Fatal(err)
	}
	verified, err := state.Task(ctx, queued.ID)
	if err != nil || verified.OfficialChecksumStatus != "verified" || verified.OfficialChecksumAlgorithm != "MD5" || verified.OfficialChecksumValue != "aaaa" {
		t.Fatalf("official verification status was not stored: %+v %v", verified, err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	state, err = Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	verified, err = state.Task(ctx, queued.ID)
	if err != nil || verified.OfficialChecksumStatus != "verified" {
		t.Fatalf("checksum evidence lost across restart: %+v %v", verified, err)
	}
}

func TestNewDownloaderStoreDoesNotCreateAccessTables(t *testing.T) {
	state, err := Open(filepath.Join(t.TempDir(), "queue.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	var tables int
	err = state.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('credentials','proxies','accounts')`).Scan(&tables)
	if err != nil || tables != 0 {
		t.Fatalf("downloader still initializes credential storage: tables=%d err=%v", tables, err)
	}
}

func TestProviderClaimsAreIsolated(t *testing.T) {
	state, err := Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	ctx := context.Background()
	for _, source := range []string{"goes", "modis"} {
		_, _, err := state.Enqueue(ctx, model.TaskSpec{
			Key: source + "-1", SourceID: source, CollectionID: source + ":product",
			GranuleID: "g", AssetID: "a", Name: source + ".dat",
			URL: "https://example.invalid/" + source, RelativeDir: source + "/2026",
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	task, ok, err := state.ClaimTransfer(ctx, "modis")
	if err != nil || !ok {
		t.Fatalf("claim modis ok=%v err=%v", ok, err)
	}
	if task.SourceID != "modis" {
		t.Fatalf("claimed %q from modis queue", task.SourceID)
	}
	goes, ok, err := state.ClaimTransfer(ctx, "goes")
	if err != nil || !ok {
		t.Fatalf("claim goes ok=%v err=%v", ok, err)
	}
	if goes.SourceID != "goes" {
		t.Fatalf("claimed %q from goes queue", goes.SourceID)
	}
}

func TestStateCountsWhileWriterHasUncommittedChanges(t *testing.T) {
	state, err := Open(filepath.Join(t.TempDir(), "queue status.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	for _, source := range []string{"goes", "modis"} {
		_, _, err := state.Enqueue(t.Context(), model.TaskSpec{
			Key: source, SourceID: source, Name: source + ".dat", URL: "https://example.invalid/" + source,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	writer, err := state.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if _, err := writer.ExecContext(t.Context(), `UPDATE tasks SET state='downloading' WHERE source_id='modis'`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	counts, err := state.StateCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != 2 || counts["goes"]["queued"] != 1 || counts["modis"]["queued"] != 1 || counts["modis"]["downloading"] != 0 {
		t.Fatalf("expected committed queue counts, got %v", counts)
	}
}

func TestClaimTransferPrioritizesReadyRetry(t *testing.T) {
	state, err := Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	ctx := context.Background()
	queued, _, err := state.Enqueue(ctx, model.TaskSpec{
		Key: "goes-queued", SourceID: "goes", CollectionID: "goes:product",
		GranuleID: "queued", AssetID: "a", Name: "queued.nc",
		URL: "https://example.invalid/queued", RelativeDir: "goes/2026",
	})
	if err != nil {
		t.Fatal(err)
	}
	retry, _, err := state.Enqueue(ctx, model.TaskSpec{
		Key: "goes-retry", SourceID: "goes", CollectionID: "goes:product",
		GranuleID: "retry", AssetID: "b", Name: "retry.nc",
		URL: "https://example.invalid/retry", RelativeDir: "goes/2026",
	})
	if err != nil {
		t.Fatal(err)
	}
	if queued.ID >= retry.ID {
		t.Fatalf("test requires queued id < retry id: %d >= %d", queued.ID, retry.ID)
	}
	if err := state.RetryTransfer(ctx, retry.ID, errors.New("temporary timeout"), time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := state.db.ExecContext(ctx, "UPDATE tasks SET next_attempt_ns=? WHERE id=?", time.Now().Add(-time.Second).UnixNano(), retry.ID); err != nil {
		t.Fatal(err)
	}
	claimed, ok, err := state.ClaimTransfer(ctx, "goes")
	if err != nil || !ok {
		t.Fatalf("claim retry ok=%v err=%v", ok, err)
	}
	if claimed.ID != retry.ID {
		t.Fatalf("claimed task=%d want ready retry=%d", claimed.ID, retry.ID)
	}
}

func TestEarthCAREClaimPrioritizesLargeDataAssets(t *testing.T) {
	state, err := Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	ctx := context.Background()
	assets := []model.TaskSpec{
		{Key: "earthcare-small", SourceID: "earthcare", CollectionID: "maap", Name: "small.zip", URL: "https://example.invalid/small.zip", RelativeDir: "earthcare", Size: 4 << 10},
		{Key: "earthcare-h5", SourceID: "earthcare", CollectionID: "maap", Name: "product.h5", URL: "https://example.invalid/product", RelativeDir: "earthcare", Size: 128 << 20},
	}
	for _, asset := range assets {
		if _, _, err := state.Enqueue(ctx, asset); err != nil {
			t.Fatal(err)
		}
	}
	if err := state.RetryTransfer(ctx, 1, errors.New("temporary upstream timeout"), time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := state.db.ExecContext(ctx, "UPDATE tasks SET next_attempt_ns=? WHERE id=1", time.Now().Add(-time.Second).UnixNano()); err != nil {
		t.Fatal(err)
	}
	claimed, ok, err := state.ClaimTransfer(ctx, "earthcare")
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	if claimed.Name != "product.h5" {
		t.Fatalf("claimed %q before large data asset", claimed.Name)
	}
}

func TestClaimVerifyPrioritizesReadyRetry(t *testing.T) {
	state, err := Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	ctx := context.Background()
	verifying, _, err := state.Enqueue(ctx, model.TaskSpec{
		Key: "goes-verify", SourceID: "goes", CollectionID: "goes:product",
		GranuleID: "verify", AssetID: "a", Name: "verify.nc",
		URL: "https://example.invalid/verify", RelativeDir: "goes/2026",
	})
	if err != nil {
		t.Fatal(err)
	}
	retry, _, err := state.Enqueue(ctx, model.TaskSpec{
		Key: "goes-verify-retry", SourceID: "goes", CollectionID: "goes:product",
		GranuleID: "verify-retry", AssetID: "b", Name: "verify-retry.nc",
		URL: "https://example.invalid/verify-retry", RelativeDir: "goes/2026",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []*model.Task{&verifying, &retry} {
		claimed, ok, err := state.ClaimTransfer(ctx, "goes")
		if err != nil || !ok || claimed.ID != expected.ID {
			t.Fatal(claimed, ok, err)
		}
		*expected = claimed
	}
	if err := state.MarkDownloaded(ctx, verifying, "/tmp/verify", 1); err != nil {
		t.Fatal(err)
	}
	if err := state.MarkDownloaded(ctx, retry, "/tmp/verify-retry", 1); err != nil {
		t.Fatal(err)
	}
	if err := state.RetryVerification(ctx, retry.ID, errors.New("temporary verify error"), time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := state.db.ExecContext(ctx, "UPDATE tasks SET next_attempt_ns=? WHERE id=?", time.Now().Add(-time.Second).UnixNano(), retry.ID); err != nil {
		t.Fatal(err)
	}
	claimed, ok, err := state.ClaimVerify(ctx, "goes")
	if err != nil || !ok {
		t.Fatalf("claim verify retry ok=%v err=%v", ok, err)
	}
	if claimed.ID != retry.ID {
		t.Fatalf("claimed verify task=%d want ready retry=%d", claimed.ID, retry.ID)
	}
}

func TestEnqueueRefreshesStaleAssetURL(t *testing.T) {
	state, err := Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	ctx := context.Background()
	original := model.TaskSpec{Key: "same", SourceID: "modis", CollectionID: "c", GranuleID: "g", AssetID: "a", Name: "x.nc", URL: "https://old.invalid/x.nc", AuthRef: "laads", RelativeDir: "modis/x", Size: 1}
	task, created, err := state.Enqueue(ctx, original)
	if err != nil || !created {
		t.Fatalf("enqueue created=%v err=%v", created, err)
	}
	if err := state.WaitForAuth(ctx, task.ID, errors.New("old auth failure")); err != nil {
		t.Fatal(err)
	}
	updated := original
	updated.URL = "https://ladsweb.modaps.eosdis.nasa.gov/archive/allData/x.nc"
	updated.Size = 2
	refreshed, created, err := state.Enqueue(ctx, updated)
	if err != nil || created {
		t.Fatalf("refresh created=%v err=%v", created, err)
	}
	if refreshed.URL != updated.URL || refreshed.Size != 2 || refreshed.State != "queued" || refreshed.LastError != "" {
		t.Fatalf("unexpected refreshed task: %#v", refreshed)
	}
}

func TestArchiveNotificationOutboxSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite3")
	state, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	task, _, err := state.Enqueue(ctx, model.TaskSpec{
		Key: "earthcare-test", SourceID: "earthcare", CollectionID: "collection",
		GranuleID: "item", AssetID: "asset", Name: "file.h5",
		URL: "https://example.invalid/file.h5", RelativeDir: "PRODUCT/20260928",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Complete(ctx, task.ID, "/archive/PRODUCT/20260928/file.h5", "digest", 42); err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	state, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	pending, err := state.PendingArchiveEvents(ctx, 16)
	if err != nil || len(pending) != 1 || pending[0].ID != task.ID || pending[0].ArchivePath != "/archive/PRODUCT/20260928/file.h5" {
		t.Fatalf("outbox after restart: %+v (%v)", pending, err)
	}
	if err := state.RetryArchiveEvent(ctx, task.ID, false, time.Hour); err != nil {
		t.Fatal(err)
	}
	pending, err = state.PendingArchiveEvents(ctx, 16)
	if err != nil || len(pending) != 0 {
		t.Fatalf("retry should defer event: %+v (%v)", pending, err)
	}
	if err := state.AcknowledgeArchiveEvent(ctx, task.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := state.Complete(ctx, task.ID, "/archive/PRODUCT/20260928/file.h5", "digest", 42); err != nil {
		t.Fatal(err)
	}
	pending, err = state.PendingArchiveEvents(ctx, 16)
	if err != nil || len(pending) != 1 {
		t.Fatalf("recompleted task should requeue event: %+v (%v)", pending, err)
	}
}

func TestReservedCapacityCountsOnlyUnarchivedFilesForProductYear(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	for _, row := range []struct {
		key, source, product, dir, state string
		expected, observed               int64
	}{
		{"a", "goes", "goes18:rad", "goes18/ABI/2024/01/01", "queued", 100, 0},
		{"b", "goes", "goes18:rad", "goes18/ABI/2024/02/01", "verifying", 100, 80},
		{"c", "goes", "goes18:rad", "goes18/ABI/2024/03/01", "waiting_auth", 0, 0},
		{"d", "goes", "goes18:rad", "goes18/ABI/2024/04/01", "done", 1000, 1000},
		{"e", "goes", "goes18:rad", "goes18/ABI/2024/04/02", "failed", 1000, 0},
		{"f", "goes", "goes18:rad", "goes18/ABI/2025/01/01", "downloading", 1000, 0},
		{"g", "goes", "goes18:other", "goes18/ABI/2024/01/01", "downloading", 1000, 0},
		{"h", "earthcare", "earthcare:ACM", "ACM/20241231", "promoting", 150, 120},
		{"i", "earthcare", "earthcare:ACM", "EarthCARE/Synergy/L2B/ACM_CAP_2B/2024/12/31", "queued", 90, 0},
		{"j", "earthcare", "earthcare:ACM", "EarthCARE/MAAP/Synergy/L2B/ACM_CAP_2B/BA/2024/12/31", "queued", 70, 0},
		{"k", "earthcare", "earthcare:ACM", "EarthCARE/MAAP/Synergy/L2B/ACM_CAP_2B/BA/2024/12/31/ECA_EXBA_ACM_CAP_2B_20241231T171515Z_20250101T011420Z_03057A", "queued", 60, 0},
		{"l", "earthcare", "earthcare:ACM", "EarthCARE/MAAP/Synergy/L2B/ACM_CAP_2B/BA/2025/01/01/ECA_EXBA_ACM_CAP_2B_20250101T170115Z_20250101T213310Z_03071A", "queued", 1000, 0},
	} {
		item, _, err := s.Enqueue(ctx, model.TaskSpec{Key: row.key, SourceID: row.source, CollectionID: row.product,
			Name: row.key, RelativeDir: row.dir, URL: "https://example.test/" + row.key, Size: row.expected})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET state=?,observed_size=? WHERE id=?`, row.state, row.observed, item.ID); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ReservedCapacity(ctx, "goes18:rad", 2024)
	if err != nil || got.KnownBytes != 180 || got.UnsizedFiles != 1 || got.Files != 3 {
		t.Fatalf("GOES capacity: %+v, %v", got, err)
	}
	earthcare, err := s.ReservedCapacity(ctx, "earthcare:ACM", 2024)
	if err != nil || earthcare.KnownBytes != 340 || earthcare.UnsizedFiles != 0 || earthcare.Files != 4 {
		t.Fatalf("EarthCARE capacity: %+v, %v", earthcare, err)
	}
}

func TestERA5DownloadTimesSurviveRetry(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	spec := model.TaskSpec{Key: "cds-timing", SourceID: "era5", CollectionID: "era5:reanalysis-era5-single-levels", GranuleID: "era5:item", AssetID: "result", Name: "result.nc", URL: "https://example.invalid/result.nc", RelativeDir: "era5/CDS", AuthRef: "cds", Size: 123}
	task, _, err := s.Enqueue(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	var start time.Time
	for i := range 2 {
		var ok bool
		if task, ok, err = s.ClaimTransfer(ctx, "era5"); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if err := s.StartERA5Download(ctx, task.ID); err != nil {
			t.Fatal(err)
		}
		got, err := s.Task(ctx, task.ID)
		if err != nil || got.DownloadStartedAt.IsZero() || !got.DownloadFinishedAt.IsZero() {
			t.Fatal(got, err)
		}
		if i == 0 {
			start = got.DownloadStartedAt
			if err := s.Recover(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.MarkDownloaded(ctx, task, "result.nc", 123); err != nil {
		t.Fatal(err)
	}
	got, err := s.Task(ctx, task.ID)
	if err != nil || !got.DownloadStartedAt.Equal(start) || got.DownloadFinishedAt.Before(start) || got.State != "verifying" {
		t.Fatal(got, err)
	}
}

func TestRetireEarthCARECompanions(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	spec := model.TaskSpec{Key: "test", SourceID: "earthcare", CollectionID: "maap", Name: "product.HdR", URL: "https://example.invalid/product"}
	if _, _, err := s.Enqueue(ctx, spec); err == nil {
		t.Fatal("accepted header")
	}
	spec.Name = "product.BID.JpEg"
	if _, _, err := s.Enqueue(ctx, spec); err == nil {
		t.Fatal("accepted preview")
	}
	if _, _, err := s.AdoptVerified(ctx, spec, "product.BID.JpEg", "", 1); err == nil {
		t.Fatal("adopted preview")
	}
	spec.Name = "product.h5"
	spec.URL = "https://example.invalid/product.HDR?token=example"
	if _, _, err := s.EnqueueArchiveCheck(ctx, spec); err == nil {
		t.Fatal("accepted HDR URL")
	}
	spec.URL = "https://example.invalid/product.h5"
	for _, st := range []string{"queued", "retry_wait", "downloading", "archive_check", "archive_checking", "waiting_auth", "verifying", "verify_wait", "promoting", "failed", "done"} {
		spec.Key = st
		task, _, err := s.Enqueue(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.db.ExecContext(ctx, "UPDATE tasks SET filename='old.JPG',state=? WHERE id=?", st, task.ID); err != nil {
			t.Fatal(err)
		}
		if err = s.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		if err = s.RetryTask(ctx, task.ID); err == nil {
			t.Fatal("retry allowed", st)
		}
		want := "skipped"
		if st == "done" || st == "failed" {
			want = st
		}
		if got, err := s.Task(ctx, task.ID); err != nil || got.State != want {
			t.Fatalf("%s: got %s, %v", st, got.State, err)
		}
	}
	spec.Key = "legacy-title"
	task, _, err := s.Enqueue(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.ExecContext(ctx, "UPDATE tasks SET url='https://example.invalid/sidecar%2EJPEG' WHERE id=?", task.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ClaimTransfer(ctx, "earthcare"); ok || err != nil {
		t.Fatalf("claim %v %v", ok, err)
	}
	if got, err := s.Task(ctx, task.ID); err != nil || got.State != "skipped" {
		t.Fatalf("legacy title: %s %v", got.State, err)
	}
}

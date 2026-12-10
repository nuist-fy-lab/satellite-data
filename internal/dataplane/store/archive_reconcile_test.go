package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
)

func TestHeldArchiveCheckRetainsTaskAndSurvivesRestart(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "queue.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	spec := model.TaskSpec{Key: "earthcare-file", SourceID: "earthcare", Size: 42,
		CollectionID: "collection", GranuleID: "granule", AssetID: "h5", Name: "file.h5",
		URL: "https://catalog.maap.eo.esa.int/data/file.h5", RelativeDir: "product/20261210"}
	task, _, err := s.Enqueue(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET state='retry_wait', next_attempt_ns=? WHERE id=?`, legacyArchiveHoldNS, task.ID); err != nil {
		t.Fatal(err)
	}
	variant := spec
	variant.Size++
	assertShared := func(state string) {
		t.Helper()
		got, created, err := s.Enqueue(ctx, variant)
		if err != nil || created || got.ID != task.ID || got.State != state || got.Size != spec.Size {
			t.Fatalf("held archive replaced: %+v, created=%t, err=%v", got, created, err)
		}
	}
	assertShared("retry_wait")
	if err := s.QueueHeldEarthCAREChecks(ctx); err != nil {
		t.Fatal(err)
	}
	assertShared("archive_check")
	claim := func() model.Task {
		t.Helper()
		got, ok, err := s.ClaimTransfer(ctx, "earthcare")
		if err != nil || !ok || got.ID != task.ID || got.State != "archive_checking" || got.Attempts != 0 {
			t.Fatalf("archive check claim=%+v ok=%t err=%v", got, ok, err)
		}
		return got
	}
	first := claim()
	assertShared("archive_checking")
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	second := claim()
	digest := strings.Repeat("ab", 32)
	if err := s.CompleteArchiveCheck(ctx, first, "/archive/file.h5", digest, spec.Size, "verified"); err == nil {
		t.Fatal("stale claim completed a replacement check")
	}
	if err := s.DeferArchiveCheck(ctx, second, errors.New("content differs"), time.Time{}); err != nil {
		t.Fatal(err)
	}
	assertShared("archive_review")
	if err := s.RetryTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteArchiveCheck(ctx, claim(), "/archive/file.h5", digest, spec.Size, model.ArchiveAdoptedLocal); err != nil {
		t.Fatal(err)
	}
	done, err := s.Task(ctx, task.ID)
	if err != nil || done.State != "done" || done.SHA256 != digest || done.OfficialChecksumStatus != model.ArchiveAdoptedLocal ||
		done.OfficialChecksumAlgorithm != "" || done.OfficialChecksumValue != "" || done.LastError != "" {
		t.Fatalf("completed archive=%+v err=%v", done, err)
	}
	events, err := s.PendingReconciledArchiveEvents(ctx, 10)
	if err != nil || len(events) != 1 || events[0].ID != task.ID {
		t.Fatalf("archive event not committed with original task: %+v err=%v", events, err)
	}
	legacy, err := s.PendingArchiveEvents(ctx, 10)
	if err != nil || len(legacy) != 0 {
		t.Fatalf("reconciled task also queued behind legacy events: %+v err=%v", legacy, err)
	}
}

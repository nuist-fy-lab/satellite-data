package state

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/downloadfilter"
	"github.com/nuist-fy-lab/satellite-data/internal/maapbaseline"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

func TestMAAPPreviewIndexesOnlyMissingDays(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "index.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const key = "earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B"
	if err := s.UpsertProducts(ctx, "earthcare", []model.Product{{ProductKey: key, SourceID: "earthcare"}}); err != nil {
		t.Fatal(err)
	}
	from := time.Date(2024, 8, 1, 0, 0, 0, 0, time.UTC)
	until := from.AddDate(0, 0, 4)
	granule := func(day int) model.Granule {
		return model.Granule{Start: from.AddDate(0, 0, day).Add(time.Hour), ID: "earthcare:ECA_EXBA_ACM_CAP_2B_test_12055C"}
	}
	if err := s.SaveOfficialBatch(ctx, WorkBatch{Product: key, Days: []string{"2024-08-01"}}, []model.Granule{granule(0)}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	check := func(now time.Time, pending, failed int) {
		t.Helper()
		got, err := s.QueueMAAPPreview(ctx, key, false, from, until, now)
		if err != nil || got != (maapbaseline.Indexing{Pending: pending, Failed: failed}) {
			t.Fatalf("%+v %v, want %d pending and %d failed", got, err, pending, failed)
		}
	}
	// The indexed 2024 day was read long after its observation and stays settled.
	check(now.AddDate(0, 0, 2), 3, 0)
	batch, err := s.ClaimBatch(ctx, 7)
	if err != nil || len(batch.Days) != 3 || batch.Days[0] != "2024-08-02" {
		t.Fatalf("batch %+v %v", batch, err)
	}
	check(now, 3, 0)
	if err := s.MarkBatchError(ctx, batch, errors.New("upstream unavailable")); err != nil {
		t.Fatal(err)
	}
	// Repeated previews must neither reset the backoff nor look active.
	check(now, 0, 3)
	if retry, err := s.ClaimBatch(ctx, 7); err != nil || len(retry.Days) != 0 {
		t.Fatalf("preview reset the backoff: %+v %v", retry, err)
	}
	check(now.Add(3*time.Hour), 3, 0)
	if err := s.SaveOfficialBatch(ctx, batch, []model.Granule{granule(1), granule(2)}); err != nil {
		t.Fatal(err)
	}
	check(now, 0, 0)
	p, _, err := s.PreviewMAAP(ctx, key, from, until, downloadfilter.Selection{BaselineMode: "stable"})
	if err != nil || len(p.Segments) != 2 || p.Segments[0].Unknown || p.Segments[1].Unknown || p.Segments[1].Missing[0] != "BA" {
		t.Fatalf("confirmed gap: %+v %v", p, err)
	}
}

func TestMAAPPreviewIndexBounds(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "bounds.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const key = "earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B"
	const jaxa = "earthcare:GPortal:ACM_CAP_2B"
	if err := s.UpsertProducts(ctx, "earthcare", []model.Product{{ProductKey: key, SourceID: "earthcare"}, {ProductKey: jaxa, SourceID: "earthcare"}}); err != nil {
		t.Fatal(err)
	}
	launch := time.Date(2024, 5, 28, 0, 0, 0, 0, time.UTC)
	pending := func(product string, from, until, now time.Time) int {
		t.Helper()
		got, err := s.QueueMAAPPreview(ctx, product, false, from, until, now)
		if err != nil {
			t.Fatal(err)
		}
		return got.Pending
	}
	if n := pending(jaxa, launch, launch.AddDate(0, 0, 9), launch.AddDate(1, 0, 0)); n != 0 {
		t.Fatalf("JAXA portal days queued by a MAAP preview: %d", n)
	}
	// Dates before launch and after today never enter the queue.
	if n := pending(key, launch.AddDate(-1, 0, 0), launch.AddDate(1, 0, 0), launch.AddDate(0, 0, 2).Add(time.Hour)); n != 3 {
		t.Fatalf("queued %d days, want 3", n)
	}
	// A recent empty day is rechecked after a day. An old one is final.
	now := time.Now().UTC()
	today := dayFloor(now)
	old := today.AddDate(0, 0, -40)
	if err := s.SaveOfficialBatch(ctx, WorkBatch{Product: key, Days: []string{old.Format(time.DateOnly), today.Format(time.DateOnly)}}, nil); err != nil {
		t.Fatal(err)
	}
	if n := pending(key, today, today.AddDate(0, 0, 1), now); n != 0 {
		t.Fatalf("fresh day requeued: %d", n)
	}
	if n := pending(key, today, today.AddDate(0, 0, 1), now.Add(25*time.Hour)); n != 1 {
		t.Fatalf("recent day not rechecked: %d", n)
	}
	if n := pending(key, old, old.AddDate(0, 0, 1), now.Add(25*time.Hour)); n != 0 {
		t.Fatalf("settled day requeued: %d", n)
	}
}

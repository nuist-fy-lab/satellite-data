package state

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/downloadfilter"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

func TestMAAPPreviewAndPinnedOrder(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "preview.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const key = "earthcare:EarthCAREL2Validated_MAAP:AC__TC__2B"
	const other = "earthcare:EarthCAREL2InstChecked_MAAP:AC__TC__2B"
	if err := s.UpsertProducts(ctx, "earthcare", []model.Product{{ProductKey: key, SourceID: "earthcare"}, {ProductKey: other, SourceID: "earthcare"}}); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2025, 11, 18, 0, 0, 0, 0, time.UTC)
	end := start.Add(2 * time.Hour)
	add := func(product, code string) {
		t.Helper()
		err := s.SaveOfficialBatch(ctx, WorkBatch{Product: product, Days: []string{"2025-11-18"}}, []model.Granule{{Start: start.Add(time.Hour), ID: "earthcare:ECA_EX" + code + "_AC__TC__2B_test_12055C"}})
		if err != nil {
			t.Fatal(err)
		}
	}
	add(key, "BA")
	add(other, "BC")
	input := downloadfilter.Selection{BaselineMode: "latest", RelatedCollections: true}
	p, _, err := s.PreviewMAAP(ctx, key, start, end, input)
	if err != nil || len(p.Segments) != 1 || p.Segments[0].Unknown || !slices.Equal(p.Segments[0].Baselines, []string{"BC"}) {
		t.Fatalf("%+v %v", p, err)
	}
	input.BaselineRevision = p.Revision
	add(other, "BA")
	if _, err = s.EnqueueSelectedDownloadRequest(ctx, "earthcare", "earthcare", key, start, end, input); !errors.Is(err, ErrBaselineChanged) {
		t.Fatalf("stale selection: %v", err)
	}
	input = downloadfilter.Selection{BaselineMode: "uniform", ProcessingBaselines: []string{"ba", "AD", "BA"}}
	p, _, err = s.PreviewMAAP(ctx, key, start, end, input)
	if err != nil || len(p.Segments) != 1 || !slices.Equal(p.Segments[0].Missing, []string{"AD"}) {
		t.Fatalf("%+v %v", p, err)
	}
	input.BaselineRevision = p.Revision
	r, err := s.EnqueueSelectedDownloadRequest(ctx, "earthcare", "earthcare", key, start, end, input)
	if err != nil || !slices.Equal(r.Selection.AllowedBaselines, []string{"AD", "BA"}) || r.Selection.BaselineRevision != "" {
		t.Fatalf("selection %+v %v", r.Selection, err)
	}
	if _, err = s.EnqueueSelectedDownloadRequest(ctx, "earthcare", "earthcare", key, start, end, downloadfilter.Selection{BaselineMode: "stable"}); !errors.Is(err, ErrBaselineChoice) {
		t.Fatalf("stable without preview: %v", err)
	}
}

func TestMAAPStableRequiresExplicitGapDecision(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "stable.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const key = "earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B"
	from := time.Date(2025, 11, 17, 0, 0, 0, 0, time.UTC)
	until := from.AddDate(0, 0, 2)
	if err := s.SaveOfficialBatch(ctx, WorkBatch{Product: key, Days: []string{"2025-11-17", "2025-11-18"}}, []model.Granule{
		{Start: from, ID: "earthcare:ECA_EXBA_ACM_CAP_2B_test_12055C"},
		{Start: from.AddDate(0, 0, 1), ID: "earthcare:ECA_EXBA_ACM_CAP_2B_test_12070C"},
	}); err != nil {
		t.Fatal(err)
	}
	input := downloadfilter.Selection{BaselineMode: "stable"}
	p, _, err := s.PreviewMAAP(ctx, key, from, until, input)
	if err != nil || p.Blocked || !p.RequiresChoice || len(p.Segments) != 2 || !slices.Equal(p.Segments[1].Missing, []string{"BC"}) {
		t.Fatalf("gap: %+v %v", p, err)
	}
	input.BaselineRevision = p.Revision
	order := func() (DownloadRequest, error) {
		return s.EnqueueSelectedDownloadRequest(ctx, "earthcare", "earthcare", key, from, until, input)
	}
	if _, err = order(); !errors.Is(err, ErrBaselineChoice) {
		t.Fatalf("gap without explicit decision: %v", err)
	}
	input.BaselineGapAction = "skip"
	r, err := order()
	if err != nil {
		t.Fatal(err)
	}
	saved, err := s.DownloadRequest(ctx, r.ID)
	if err != nil || saved.Selection.BaselineGapAction != "skip" || saved.Selection.BaselineSchedule.CodeAt("2025-11-18") != "BC" || saved.Selection.BaselineRevision != "" {
		t.Fatalf("pinned policy %+v %v", saved.Selection, err)
	}
	until = until.Add(time.Hour)
	if _, err = order(); !errors.Is(err, ErrBaselineChanged) {
		t.Fatalf("reused approval after range change: %v", err)
	}
}

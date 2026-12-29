package state

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/downloadfilter"
	"github.com/nuist-fy-lab/satellite-data/internal/maapbaseline"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

func TestMAAPListingAnswersPreviewWithoutIndexing(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "listing.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const validated, products = "EarthCAREL2Validated_MAAP", "EarthCAREL2Products_MAAP"
	const key, related = "earthcare:" + validated + ":ACM_CAP_2B", "earthcare:" + products + ":ACM_CAP_2B"
	if err := s.UpsertProducts(ctx, "earthcare", []model.Product{{ProductKey: key, SourceID: "earthcare"}, {ProductKey: related, SourceID: "earthcare"}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	month := time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC)
	item := func(day, hour int, code string) maapbaseline.Item {
		at := month.AddDate(0, 0, day-1).Add(time.Duration(hour) * time.Hour)
		return maapbaseline.Item{Product: "ACM_CAP_2B", Code: code, Observation: maapbaseline.Observation(at, "x_12055C")}
	}
	save := func(collection string, matched int, items ...maapbaseline.Item) {
		t.Helper()
		if err := s.SaveMAAPMonth(ctx, MAAPMonth{collection, month, matched, now}, items); err != nil {
			t.Fatal(err)
		}
	}
	// Two editions of one observation, then a day without files.
	save(validated, 3, item(1, 1, "BA"), item(1, 1, "BC"), item(3, 1, "BC"))
	preview := func(key string, from, until time.Time, input downloadfilter.Selection) string {
		t.Helper()
		progress, err := s.QueueMAAPPreview(ctx, key, input.RelatedCollections, from, until, now)
		if err != nil {
			t.Fatal(err)
		}
		p, _, err := s.PreviewMAAP(ctx, key, from, until, input)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, seg := range p.Segments {
			text := seg.Start.Format("0102") + "-" + seg.End.Format("0102") + "=" + strings.Join(seg.Baselines, "+")
			if seg.Unknown {
				text += "?"
			}
			out = append(out, text)
		}
		if progress.Pending > 0 {
			out = append(out, "pending")
		}
		return strings.Join(out, " ")
	}
	latest := downloadfilter.Selection{BaselineMode: "latest"}
	until := month.AddDate(0, 0, 3)
	if got := preview(key, month, until, latest); got != "1201-1202=BC 1202-1203= 1203-1204=BC" {
		t.Fatalf("listed preview %q", got)
	}
	if got := preview(key, month, month.Add(time.Hour), latest); got != "1201-1201=" {
		t.Fatalf("partial day %q", got)
	}
	// A related collection must be listed too, and both must be merged.
	both := downloadfilter.Selection{BaselineMode: "uniform", ProcessingBaselines: []string{"BA", "BD"}, RelatedCollections: true}
	if got := preview(key, month, until, both); !strings.HasSuffix(got, "pending") || !strings.Contains(got, "?") {
		t.Fatalf("unlisted related collection %q", got)
	}
	save(products, 1, item(2, 5, "BD"))
	if got := preview(key, month, until, both); got != "1201-1202=BA 1202-1203=BD 1203-1204=" {
		t.Fatalf("related preview %q", got)
	}
	// Relisting replaces the month, including products that disappeared.
	save(validated, 0)
	if got := preview(key, month, until, latest); got != "1201-1204=" {
		t.Fatalf("relisted preview %q", got)
	}
	// Days of an unlisted month keep using the per-day index.
	before := month.AddDate(0, 0, -1)
	if err := s.SaveOfficialBatch(ctx, WorkBatch{Product: key, Days: []string{before.Format(time.DateOnly)}},
		[]model.Granule{{ID: "earthcare:ECA_EXBA_ACM_CAP_2B_x_12055C", Start: before}}); err != nil {
		t.Fatal(err)
	}
	if got := preview(key, before, until, latest); got != "1130-1201=BA 1201-1204=" {
		t.Fatalf("mixed preview %q", got)
	}
}

func TestMAAPListingCoverage(t *testing.T) {
	const key = "earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B"
	now := time.Date(2026, 3, 10, 0, 30, 0, 0, time.UTC)
	month := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	covered := func(checked time.Time, day int) bool {
		c := maapCoverage{map[string]map[string]MAAPMonth{"EarthCAREL2Validated_MAAP": {"2026-03": {CheckedAt: checked}}}, dayFloor(now)}
		return c.has(key, month.AddDate(0, 0, day-1))
	}
	recent := now.Add(-3 * time.Hour)
	if !covered(recent, 9) || !covered(recent, 10) || covered(recent, 11) || covered(now, 11) {
		t.Fatal("a recent check answers up to today and never beyond it")
	}
	if stale := now.Add(-72 * time.Hour); !covered(stale, 7) || covered(stale, 9) {
		t.Fatal("a stale check must not answer for later days")
	}
	if (maapCoverage{}).has(key, month) {
		t.Fatal("nothing is listed yet")
	}
}

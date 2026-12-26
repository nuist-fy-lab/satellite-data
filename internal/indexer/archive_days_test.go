package indexer

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/archiveevent"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

type archiveSearch struct {
	officialEarthCARE
	calls atomic.Int32
	fail  bool
}

func (p *archiveSearch) Search(ctx context.Context, q model.Query) ([]model.Granule, error) {
	p.calls.Add(1)
	if p.fail {
		return nil, errors.New("catalogue unavailable")
	}
	return p.officialEarthCARE.Search(ctx, q)
}

func TestArchiveConfirmationUsesLocalCatalogue(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	s, err := state.Open(filepath.Join(root, "index.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p := &archiveSearch{}
	idx := New(provider.NewRegistry(p), s, root)
	a := model.Asset{Name: "ECA_EXBC_CPR_FMR_2A_20260710T020939Z_20260710T040101Z_12014E.h5", ID: "enclosure_h5", URL: "https://example.test/file.h5", Size: 42}
	day := time.Date(2026, 7, 10, 0, 0, 0, 0, time.UTC)
	e := archiveevent.Event{SourceID: "earthcare", CollectionID: "earthcare:MAAP:CPR_FMR_2A", GranuleID: "earthcare:official-123", Filename: a.Name, Size: a.Size, AssetID: a.ID, ReferenceURL: a.URL}
	if err := s.UpsertProducts(ctx, "earthcare", []model.Product{{ProductKey: e.CollectionID, SourceID: "earthcare", Cadence: "1m"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveOfficialBatch(ctx, state.WorkBatch{Product: e.CollectionID, Days: []string{"2026-07-10"}}, []model.Granule{{ID: e.GranuleID, Start: day, Assets: []model.Asset{a}}}); err != nil {
		t.Fatal(err)
	}
	if id, err := idx.verifyOfficialCorrespondence(ctx, e); err != nil || id != a.ID || p.calls.Load() != 0 {
		t.Fatalf("local match: %s %v searches=%d", id, err, p.calls.Load())
	}
	b := a
	b.Name = "ECA_EXBC_CPR_FMR_2A_20260710T030939Z_20260710T040101Z_12015E.h5"
	b.URL = "https://example.test/b.h5"
	p.assets = []model.Asset{a, b}
	other := e
	other.Filename, other.ReferenceURL = b.Name, b.URL
	if id, err := idx.verifyOfficialCorrespondence(ctx, other); err != nil || id != b.ID || p.calls.Load() != 1 {
		t.Fatalf("missing asset fallback: %s %v", id, err)
	}
	for _, mutate := range []func(*archiveevent.Event){
		func(v *archiveevent.Event) { v.Size++ },
		func(v *archiveevent.Event) { v.ReferenceURL += ".bad" },
		func(v *archiveevent.Event) { v.GranuleID += ".bad" },
		func(v *archiveevent.Event) { v.AssetID += ".bad" },
	} {
		wrong := other
		mutate(&wrong)
		if _, err := idx.verifyOfficialCorrespondence(ctx, wrong); err == nil {
			t.Fatal("cached response accepted mismatched asset")
		}
	}
	legacy := e
	legacy.ReferenceURL, legacy.AssetID = "", ""
	if id, err := idx.verifyOfficialCorrespondence(ctx, legacy); err != nil || id != a.ID {
		t.Fatalf("legacy daily lookup: %q %v", id, err)
	}
	if p.calls.Load() != 1 {
		t.Fatal("repeated daily search")
	}
}

func TestArchiveDayCacheConcurrentAndIsolated(t *testing.T) {
	var c archiveDayCache
	p := &archiveSearch{fail: true}
	ctx := t.Context()
	day := time.Date(2026, 7, 10, 0, 0, 0, 0, time.UTC)
	if _, err := c.lookup(ctx, p, "maap", day); err == nil {
		t.Fatal("expected provider failure")
	}
	p.fail = false
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if _, err := c.lookup(ctx, p, "maap", day); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if p.calls.Load() != 2 {
		t.Fatalf("calls: %d", p.calls.Load())
	}
	c.entries[archiveDayKey{"maap", day}].expires = time.Now().Add(-time.Second)
	for _, key := range []archiveDayKey{{"maap", day}, {"jaxa", day}, {"maap", day.AddDate(0, 0, 1)}} {
		if _, err := c.lookup(ctx, p, key.collection, key.day); err != nil {
			t.Fatal(err)
		}
	}
	if p.calls.Load() != 5 {
		t.Fatalf("unexpected cache sharing: %d", p.calls.Load())
	}
	for n := 2; n < 15; n++ {
		if _, err := c.lookup(ctx, p, "maap", day.AddDate(0, 0, n)); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.entries) > 8 {
		t.Fatal("daily cache exceeded its limit")
	}
}

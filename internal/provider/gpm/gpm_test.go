package gpm

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/producttime"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
)

type cmrFixture func(*http.Request) (*http.Response, error)

func (f cmrFixture) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func feed[T any](t *testing.T, hits int, items ...T) *http.Response {
	t.Helper()
	if items == nil {
		items = []T{}
	}
	body, err := json.Marshal(map[string]any{"feed": map[string]any{"entry": items}})
	if err != nil {
		t.Fatal(err)
	}
	h := make(http.Header)
	h.Set("CMR-Hits", strconv.Itoa(hits))
	return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(bytes.NewReader(body))}
}

func TestCollectionsKeepOfficialVersionsAndTimeProfiles(t *testing.T) {
	p := New(&http.Client{Transport: cmrFixture(func(r *http.Request) (*http.Response, error) {
		query := r.URL.Query()
		if r.URL.Path != "/search/collections.json" || query.Get("provider") != "GES_DISC" ||
			query.Get("has_granules") != "true" || query.Get("include_granule_counts") != "true" ||
			!slices.Contains(query["short_name[]"], "GPM_2ADPR") || !slices.Contains(query["short_name[]"], "GPM_3IMERGHH") {
			t.Fatalf("unexpected catalogue query %s", r.URL)
		}
		return feed(t, 7,
			cmrCollection{ID: "C4054954501-GES_DISC", ShortName: "GPM_2ADPR", Version: "08", Online: true, Title: "GPM DPR Precipitation Profile L2A 1.5 hours 5 km V08"},
			cmrCollection{ID: "C2179081499-GES_DISC", ShortName: "GPM_2ADPR", Version: "07", Online: true, TimeEnd: "2026-03-01T23:59:59.999Z"},
			cmrCollection{ID: "C2723754847-GES_DISC", ShortName: "GPM_3IMERGHH", Version: "07", Online: true, GranuleCount: 486480},
			cmrCollection{ID: "C2723754864-GES_DISC", ShortName: "GPM_3IMERGDF", Version: "07", Online: true},
			cmrCollection{ID: "C2723754851-GES_DISC", ShortName: "GPM_3IMERGM", Version: "07", Online: true},
			cmrCollection{ID: "C1-GES_DISC", ShortName: "GPM_3IMERGHH", Version: "05"},
			cmrCollection{ID: "C2-GES_DISC", ShortName: "GPM_IMERG_LandSeaMask", Version: "02", Online: true},
		), nil
	})})
	got, err := p.Collections(t.Context())
	if err != nil || len(got) != 5 {
		t.Fatalf("collections: %v %v", got, err)
	}
	if got[0].ID != "gpm:C2179081499-GES_DISC" || got[1].ID != "gpm:C4054954501-GES_DISC" ||
		got[0].Metadata["time_end"] != "2026-03-01T23:59:59.999Z" || got[1].Metadata["time_end"] != "" {
		t.Fatalf("collection identity or coverage changed: %+v %+v", got[0], got[1])
	}
	wantKind := []string{"orbit", "orbit", "daily", "scan", "monthly"}
	for i, c := range got {
		product := provider.ProductFromCollection(p.Source(), c)
		profile := producttime.Resolve(product)
		if profile.Kind != wantKind[i] {
			t.Errorf("%s time profile %+v, want %s", c.Product, profile, wantKind[i])
		}
		if c.Product == "GPM_3IMERGHH" && (profile.SelectionMinutes != 30 || product.ProductCount != 486480) {
			t.Errorf("IMERG cadence or count: %+v, %+v", profile, product)
		}
	}
}

func TestSearchUsesNativeFilesAndHalfOpenCoverage(t *testing.T) {
	const concept = "C4054954501-GES_DISC"
	const file = "2A.GPM.DPR.V10-20260310.20261129-S154310-E171621.072341.V08A.nc"
	const assetURL = "https://data.gesdisc.earthdata.nasa.gov/data/GPM_L2/GPM_2ADPR.08/2026/333/" + file
	const downloadRel = "http://esipfed.org/ns/fedsearch/1.1/data#"
	crossing := cmrGranule{
		ID: "G4433404589-GES_DISC", CollectionID: concept, Filename: file,
		TimeStart: "2026-11-29T15:43:10.041Z", TimeEnd: "2026-11-29T17:16:22.781Z", SizeMiB: "370.72288608551",
		Links: []cmrLink{
			{Rel: downloadRel, Href: assetURL, Inherited: true},
			{Rel: downloadRel, Href: "s3://gesdisc-cumulus-prod-protected/" + file},
			{Rel: downloadRel, Href: "https://opendap.earthdata.nasa.gov/" + file},
			{Rel: downloadRel, Href: assetURL + ".xml"},
			{Rel: downloadRel, Href: assetURL},
		},
	}
	const wantTemporal = "2026-11-29T17:00:00Z,2026-11-29T18:00:00Z"
	rightEdge := cmrGranule{
		ID: "G2-GES_DISC", CollectionID: concept,
		TimeStart: "2026-11-29T18:00:00Z", TimeEnd: "2026-11-29T19:00:00Z",
	}
	leftEdge := cmrGranule{
		ID: "G3-GES_DISC", CollectionID: concept,
		TimeStart: "2026-11-29T16:00:00Z", TimeEnd: "2026-11-29T17:00:00Z",
	}
	calls := 0
	p := New(&http.Client{Transport: cmrFixture(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path != "/search/granules.json" || r.URL.Query().Get("collection_concept_id") != concept ||
			r.URL.Query().Get("temporal") != wantTemporal || r.Header.Get("Authorization") != "" {
			t.Fatalf("unexpected granule search: %s", r.URL)
		}
		if calls == 1 {
			response := feed(t, 3, leftEdge, crossing)
			response.Header.Set("CMR-Search-After", "[1]")
			return response, nil
		}
		if calls != 2 || r.Header.Get("CMR-Search-After") != "[1]" {
			t.Fatal("lost CMR pagination cursor")
		}
		return feed(t, 3, rightEdge), nil
	})})
	query := model.Query{
		CollectionID: "gpm:" + concept,
		Start:        time.Date(2026, 11, 29, 17, 0, 0, 0, time.UTC),
		End:          time.Date(2026, 11, 29, 18, 0, 0, 0, time.UTC),
	}
	granules, err := p.Search(t.Context(), query)
	if err != nil || len(granules) != 1 || calls != 2 {
		t.Fatalf("granules: %+v, calls %d, error %v", granules, calls, err)
	}
	g := granules[0]
	asset := g.Assets[0]
	if g.ID != "gpm:"+crossing.ID || g.CollectionID != query.CollectionID ||
		g.Start.Format(time.RFC3339Nano) != crossing.TimeStart || g.End.Format(time.RFC3339Nano) != crossing.TimeEnd ||
		asset.ID != file || asset.Name != file || asset.URL != assetURL || asset.AuthRef != "earthdata" ||
		asset.Size != 388731121 || asset.MediaType != "application/x-netcdf" {
		t.Fatalf("granule evidence changed: %+v", g)
	}
}

func TestSearchRejectsIncompleteCMRResponse(t *testing.T) {
	p := New(&http.Client{Transport: cmrFixture(func(r *http.Request) (*http.Response, error) {
		return feed[cmrGranule](t, 1), nil
	})})
	start := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	if got, err := p.Search(t.Context(), model.Query{
		CollectionID: "gpm:C2723754847-GES_DISC", Start: start, End: start.Add(24 * time.Hour),
	}); err == nil || len(got) != 0 {
		t.Fatalf("incomplete catalogue treated as absence: %v, %v", got, err)
	}
}

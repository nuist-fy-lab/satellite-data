package sentinel

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func catalogueResponse(t *testing.T, products []observation, next string) *http.Response {
	t.Helper()
	data, err := json.Marshal(map[string]any{"value": products, "@odata.nextLink": next})
	if err != nil {
		t.Fatal(err)
	}
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(data)))}
}

func TestCollectionsExposeCurrentMissionProducts(t *testing.T) {
	p := New(nil)
	collections, err := p.Collections(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"sentinel:1:GRD": "C-SAR", "sentinel:2:S2MSI1C": "MSI", "sentinel:3:OL_1_EFR___": "OLCI",
		"sentinel:3:SL_1_RBT___": "SLSTR", "sentinel:3:SR_2_WAT___": "SRAL", "sentinel:3:SY_2_SYN___": "OLCI + SLSTR",
		"sentinel:5P:L2__NO2___": "TROPOMI", "sentinel:6:P4_2__LR_____": "Poseidon-4",
	}
	seen := map[string]bool{}
	for _, collection := range collections {
		if seen[collection.ID] {
			t.Fatalf("duplicate collection %s", collection.ID)
		}
		seen[collection.ID] = true
		product := provider.ProductFromCollection(p.Source(), collection)
		if product.SourceID != "sentinel" || product.Metadata["official_product_url"] == "" {
			t.Fatalf("missing official catalogue metadata: %+v", product)
		}
		if instrument := want[collection.ID]; instrument != "" {
			if product.Instrument != instrument {
				t.Fatalf("%s instrument=%s, want %s", collection.ID, product.Instrument, instrument)
			}
			delete(want, collection.ID)
		}
	}
	if len(want) > 0 {
		t.Fatalf("missing mission products: %v", want)
	}
}

func TestSearchPaginatesUsingObservationIntervalsAndCurrentPlatforms(t *testing.T) {
	start := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	previous := observation{ID: "4f9ed168-755a-429b-851c-a397b0061d02", Name: "S1C_IW_GRDH_1SDV_before.SAFE", ContentLength: 800}
	previous.ContentDate.Start, previous.ContentDate.End = start.Add(-30*time.Second), start.Add(30*time.Second)
	current := observation{ID: "d9785d86-7de5-483a-951b-879d4e0170f1", Name: "S1D_IW_GRDH_1SDV_current.SAFE", ContentLength: 900}
	current.ContentDate.Start, current.ContentDate.End = start.Add(time.Minute), start.Add(2*time.Minute)
	retired := current
	retired.ID, retired.Name = "03682922-d4cc-4455-9d36-9d3f07327640", "S1A_IW_GRDH_1SDV_retired.SAFE"
	touch := current
	touch.ID = "348c518a-eca0-4cb9-9453-558213f50d53"
	touch.ContentDate.Start, touch.ContentDate.End = end, end.Add(time.Minute)
	calls := 0
	p := New(&http.Client{Transport: transportFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		query := request.URL.Query()
		if request.URL.Host != catalogueHost || request.URL.Path != productsPath || request.Header.Get("Authorization") != "" {
			t.Fatal("request did not use the public OData catalogue")
		}
		filter := query.Get("$filter")
		for _, fragment := range []string{"Collection/Name eq 'SENTINEL-1'", "contains(Name,'_GRD')", "startswith(Name,'S1C_')", "startswith(Name,'S1D_')", "Online eq true", "ContentDate/End ge 2026-11-22T00:00:00Z"} {
			if !strings.Contains(filter, fragment) {
				t.Fatalf("missing filter %q in %q", fragment, filter)
			}
		}
		if calls == 1 {
			query.Set("$skip", "2")
			return catalogueResponse(t, []observation{current, retired}, productsPath+"?"+query.Encode()), nil
		}
		if query.Get("$skip") != "2" || calls != 2 {
			t.Fatal("invalid pagination sequence")
		}
		return catalogueResponse(t, []observation{previous, current, touch}, ""), nil
	})})
	got, err := p.Search(t.Context(), model.Query{CollectionID: "sentinel:1:GRD", Start: start, End: end})
	if err != nil || len(got) != 2 || got[0].ID != "sentinel:"+previous.ID || !got[0].Start.Equal(previous.ContentDate.Start) || got[1].ID != "sentinel:"+current.ID {
		t.Fatalf("unexpected granules: %+v, %v", got, err)
	}
	asset := got[0].Assets[0]
	if asset.Name != previous.Name+".zip" || asset.MediaType != "application/zip" || asset.Size != previous.ContentLength || asset.AuthRef != "cdse" || asset.URL != sourceaccess.CDSEProductURL(previous.ID) {
		t.Fatalf("incorrect downloadable product: %+v", asset)
	}
}

func TestInstantTileAndNativeNetCDF(t *testing.T) {
	start := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Minute)
	for _, tt := range []struct{ collection, name, suffix, media string }{
		{"sentinel:2:S2MSI1C", "S2C_MSIL1C_fixture.SAFE", ".zip", "application/zip"},
		{"sentinel:5P:L2__NO2___", "S5P_OFFL_L2__NO2____fixture.nc", "", "application/x-netcdf"},
	} {
		t.Run(tt.collection, func(t *testing.T) {
			mission, _, _ := findProduct(tt.collection)
			item := observation{ID: "367ed39a-8f39-457a-a2b6-efdf918c7e78", Name: tt.name}
			item.ContentDate.Start, item.ContentDate.End = start, start
			if g, ok := item.granule(model.Query{CollectionID: tt.collection, Start: start, End: end}, mission); !ok || g.Assets[0].Name != tt.name+tt.suffix || g.Assets[0].MediaType != tt.media {
				t.Fatalf("invalid scene: %+v", g)
			}
		})
	}
}

func TestSearchIncludesMultiDayProductsAtEndOfCoverage(t *testing.T) {
	for _, tt := range []struct{ collection, name, queryStart, coverageStart, coverageEnd, lower string }{
		{"sentinel:3:SY_2_V10___", "S3B_SY_2_V10____fixture.SEN3", "2026-10-31T23:00:00Z", "2026-10-21T00:00:00Z", "2026-10-31T23:59:59Z", "2026-10-20T23:00:00Z"},
		{"sentinel:5P:L2__O3_TCL", "S5P_OFFL_L2__O3_TCL_fixture.nc", "2026-11-22T12:00:00Z", "2026-11-16T12:24:59Z", "2026-11-22T12:26:53Z", "2026-11-15T12:00:00Z"},
	} {
		t.Run(tt.collection, func(t *testing.T) {
			parse := func(stamp string) time.Time {
				instant, err := time.Parse(time.RFC3339, stamp)
				if err != nil {
					t.Fatal(err)
				}
				return instant
			}
			item := observation{ID: "afbf62a2-0772-4b50-923b-d2556f9e673c", Name: tt.name}
			item.ContentDate.Start, item.ContentDate.End = parse(tt.coverageStart), parse(tt.coverageEnd)
			p := New(&http.Client{Transport: transportFunc(func(request *http.Request) (*http.Response, error) {
				if !strings.Contains(request.URL.Query().Get("$filter"), "ContentDate/Start ge "+tt.lower) {
					t.Fatal("product query would miss the beginning of the compositing window")
				}
				return catalogueResponse(t, []observation{item}, ""), nil
			})})
			start := parse(tt.queryStart)
			got, err := p.Search(t.Context(), model.Query{CollectionID: tt.collection, Start: start, End: start.Add(time.Hour)})
			if err != nil || len(got) != 1 || !got[0].Start.Equal(item.ContentDate.Start) || !got[0].End.Equal(item.ContentDate.End) {
				t.Fatalf("wrong compositing coverage: %+v, %v", got, err)
			}
		})
	}
}

func TestSearchRejectsAnExternalContinuation(t *testing.T) {
	p := New(&http.Client{Transport: transportFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Hostname() != catalogueHost {
			t.Fatal("external catalogue continuation was called")
		}
		return catalogueResponse(t, []observation{}, "https://example.invalid/odata/v1/Products?"+url.Values{"$skip": {"1"}}.Encode()), nil
	})})
	start := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	_, err := p.Search(t.Context(), model.Query{CollectionID: "sentinel:3:SL_1_RBT___", Start: start, End: start.Add(time.Hour)})
	if err == nil || !strings.Contains(err.Error(), "continuation") {
		t.Fatalf("invalid continuation not reported: %v", err)
	}
}

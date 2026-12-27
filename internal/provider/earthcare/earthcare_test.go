package earthcare

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

type catalogueTransport func(*http.Request) (*http.Response, error)

func (roundTrip catalogueTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return roundTrip(req)
}

func TestRelatedCollectionsPreserveProcessingBaselineAndShareIdenticalAssets(t *testing.T) {
	const first = "EarthCAREL2InstChecked_MAAP"
	const second = "EarthCAREL2Products_MAAP"
	const differentProducer = "JAXAL2Products_MAAP"
	key := func(series string) string { return "earthcare:" + series + ":AC__TC__2B" }
	item := func(series, baseline, variant string) stacFeature {
		name := "ECA_EX" + baseline + "_AC__TC__2B_20260712T170109Z_20260712T202921Z_12055C"
		return stacFeature{ID: name, Collection: series,
			Properties: map[string]any{"start_datetime": "2026-07-12T17:01:09Z", "end_datetime": "2026-07-12T17:12:12Z"},
			Assets: map[string]map[string]any{variant: {
				"roles": []any{"data"}, "href": "https://example.invalid/" + name + ".h5",
			}},
		}
	}
	payload, err := json.Marshal(stacPage{NumberReturned: 3, Features: []stacFeature{
		item(first, "BC", "enclosure_h5"), item(second, "BC", "enclosure_1"), item(second, "BA", "enclosure_h5"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	transport := catalogueTransport(func(req *http.Request) (*http.Response, error) {
		if got := req.URL.Query().Get("collections"); got != first+","+second {
			t.Errorf("incorrect collections: %s", got)
		}
		if got := req.URL.Query().Get("fields"); got != searchFields {
			t.Errorf("untrimmed catalogue query: %s", got)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(payload)))}, nil
	})
	p := New(&http.Client{Transport: transport})
	for _, series := range []string{first, second, differentProducer} {
		p.catalog = append(p.catalog, model.Collection{
			ID: key(series), Metadata: map[string]string{"stac_collection": series},
		})
	}
	p.catalogTime = time.Now()
	start := time.Date(2026, 7, 12, 17, 0, 0, 0, time.UTC)
	result, err := p.Search(t.Context(), model.Query{
		CollectionID: key(second), Start: start, End: start.Add(time.Hour),
		RelatedCollections: true, ProcessingBaseline: "BC",
	})
	if err != nil || len(result) != 1 || len(result[0].Assets) != 1 || result[0].CollectionID != key(first) ||
		!strings.HasPrefix(result[0].ID, "earthcare:ECA_EXBC_") {
		t.Fatalf("unexpected search result: %+v %v", result, err)
	}
	query := model.Query{CollectionID: key(second), Start: start, End: start.Add(time.Hour), RelatedCollections: true, AllowedBaselines: []string{"BC", "BD"}}
	result, err = p.Search(t.Context(), query)
	if err != nil || len(result) != 1 || processingBaseline(result[0]) != "BC" {
		t.Fatalf("latest two: %+v %v", result, err)
	}
	query.AllowedBaselines = []string{"BA", "BC"}
	query.BaselineMode = "latest"
	result, err = p.Search(t.Context(), query)
	if err != nil || len(result) != 1 || processingBaseline(result[0]) != "BC" {
		t.Fatalf("newest per frame: %+v %v", result, err)
	}
	query.BaselineMode = "stable"
	query.BaselineSchedule = model.BaselineSchedule{{From: "2025-01-01", Code: "BA"}, {From: "2026-07-13", Code: "BC"}}
	result, err = p.Search(t.Context(), query)
	if err != nil || len(result) != 1 || processingBaseline(result[0]) != "BA" {
		t.Fatalf("stable per frame: %+v %v", result, err)
	}
	query.BaselineSchedule[0].Code = "BD"
	result, err = p.Search(t.Context(), query)
	if err != nil || len(result) != 0 {
		t.Fatalf("unexpected fallback: %+v %v", result, err)
	}
	query.BaselineMode = ""
	query.AllowedBaselines = nil
	result, err = p.Search(t.Context(), query)
	if err != nil || len(result) != 2 {
		t.Fatalf("historic index must still see BA: %+v %v", result, err)
	}

}

func TestScienceAssetsPrefersIndividualDataFiles(t *testing.T) {
	assets := scienceAssets(map[string]map[string]any{
		"thumbnail": {
			"href":  "https://example.invalid/preview.jpg",
			"roles": []any{"thumbnail"},
		},
		"product": {
			"href":            "https://example.invalid/product.zip",
			"roles":           []any{"data", "metadata", "archive"},
			"file:local_path": "product.zip",
		},
		"enclosure_h5": {
			"href":            "https://example.invalid/product.h5",
			"roles":           []any{"data"},
			"file:local_path": "product.h5",
			"file:size":       float64(42),
			"type":            "application/x-hdf5",
		},
	})
	if len(assets) != 1 {
		t.Fatalf("expected one preferred science asset, got %d", len(assets))
	}
	if assets[0].Name != "product.h5" || assets[0].Size != 42 || assets[0].AuthRef != "earthcare" {
		t.Fatalf("unexpected asset: %#v", assets[0])
	}
}

func TestEarthCAREProductTypesFromOfficialCategories(t *testing.T) {
	properties := map[string]any{
		"categories": []any{
			map[string]any{"scheme": "http://www.opengis.net/eop/2.1/", "term": "http://www.opengis.net/eop/2.1/productType", "label": "ATL_CLA_2A"},
			map[string]any{"scheme": "http://www.opengis.net/eop/2.1/", "term": "http://www.opengis.net/eop/2.1/productType", "label": "CPR_CLP_2A"},
			map[string]any{"scheme": "https://earth.esa.int/concepts/concept_scheme/instruments", "term": "https://earth.esa.int/concept/example", "label": "ATLID"},
		},
	}
	got := earthcareProductTypes(properties)
	if len(got) != 2 || got[0] != "ATL_CLA_2A" || got[1] != "CPR_CLP_2A" {
		t.Fatalf("unexpected product types: %#v", got)
	}
	if instrument := earthcareInstrument("MSI_COP_2A"); instrument != "MSI" {
		t.Fatalf("instrument=%q", instrument)
	}
	if level := earthcareProductLevel("MSI_COP_2A"); level != "L2A" {
		t.Fatalf("level=%q", level)
	}
}

func TestCollectionsIncludesSearchableJAXAProductsOmittedByMAAP(t *testing.T) {
	const payload = `{"features":[
		{"properties":{"identifier":"JAXAL2Products_MAAP","categories":[
			{"term":"http://www.opengis.net/eop/2.1/productType","label":"ALL_RAD_2B"}
		]}},
		{"properties":{"identifier":"JAXAL2Validated_MAAP"}},
		{"properties":{"identifier":"JAXAL2InstChecked_MAAP"}},
		{"properties":{"identifier":"EarthCAREL2Products_MAAP"}},
		{"properties":{"identifier":"EarthCAREL2Validated_MAAP"}},
		{"properties":{"identifier":"EarthCAREAuxiliary_MAAP"}},
		{"properties":{"identifier":"EarthCAREOrbitData_MAAP"}}
	]}`
	p := New(&http.Client{Transport: catalogueTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/catalogue/collections" {
			t.Fatalf("unexpected URL: %s", req.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(payload))}, nil
	})})
	collections, err := p.Collections(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, collection := range collections {
		counts[collection.ID]++
	}
	for _, series := range []string{"JAXAL2Products_MAAP", "JAXAL2Validated_MAAP", "JAXAL2InstChecked_MAAP"} {
		for _, product := range []string{"AC__CLP_2B", "ACM_CLP_2B", "ALL_RAD_2B", "ATL_CLA_2A", "CPR_CLP_2A", "CPR_ECO_2A", "MSI_CLP_2A"} {
			key := "earthcare:" + series + ":" + product
			if counts[key] != 1 {
				t.Errorf("%s appears %d times", key, counts[key])
			}
		}
	}
	if len(collections) != 33+len(jaxaDatasets) || counts["earthcare:EarthCAREL2Products_MAAP"] != 1 {
		t.Fatalf("unexpected collections: %+v", counts)
	}
	for _, key := range []string{
		"earthcare:EarthCAREL2Validated_MAAP:ALL_3D__2B",
		"earthcare:EarthCAREL2Validated_MAAP:BMA_FLX_2B",
		"earthcare:EarthCAREAuxiliary_MAAP:GEO_ATTOBS",
		"earthcare:EarthCAREOrbitData_MAAP:AUX_ORBPRE",
		"earthcare:GPortal:AUX__3D",
	} {
		if counts[key] != 1 {
			t.Errorf("%s appears %d times", key, counts[key])
		}
	}
}

func TestScienceAssetsExcludeHeadersAndJPEGPreviews(t *testing.T) {
	data := func(name, href string) map[string]any {
		return map[string]any{"href": "https://example.invalid/" + href, "roles": []any{"data"}, "file:local_path": name}
	}
	raw := map[string]map[string]any{
		"enclosure_h5": data("product.HdR", "download"),
		"other":        data("metadata", "product%2EHDR?download=1"),
		"zip":          {"href": "https://example.invalid/product.zip", "roles": []any{"data", "archive"}},
	}
	raw["quicklook"] = data("product.BID.JpEg", "download")
	raw["browse"] = data("preview", "scene%2EJPG?download=1")
	raw["mime"] = data("unnamed", "download")
	raw["mime"]["type"] = "Image/JPEG; charset=binary"
	if got := scienceAssets(raw); len(got) != 0 {
		t.Fatalf("companion-only item: %+v", got)
	}
	raw["enclosure_hdr"] = data("product.h5", "product.h5?ref=product.HDR")
	if got := scienceAssets(raw); len(got) != 1 || got[0].Name != "product.h5" {
		t.Fatalf("unexpected selection: %+v", got)
	}
	if got := scienceAssets(map[string]map[string]any{"zip": raw["zip"]}); len(got) != 1 || got[0].Name != "product.zip" {
		t.Fatalf("ZIP-only product: %+v", got)
	}
}

// The catalogue only returns requested properties. Every property that
// featureGranule reads must therefore be listed in searchFields.
func TestSearchFieldsCoverGranuleMetadata(t *testing.T) {
	name := "ECA_EXBA_ACM_CAP_2B_20240915T235042Z_20250907T081548Z_01712C"
	all := map[string]any{
		"start_datetime": "2024-09-15T23:50:42Z", "end_datetime": "2024-09-16T00:01:46Z", "datetime": "2024-09-15T23:50:42Z",
		"product:type": "ACM_CAP_2B", "processing:level": "L2B", "version": "BA", "sat:absolute_orbit": float64(1712), "platform": "EarthCARE",
	}
	returned := map[string]any{}
	for _, field := range strings.Split(searchFields, ",") {
		if key, ok := strings.CutPrefix(field, "properties."); ok {
			returned[key] = all[key]
		}
	}
	assets := map[string]map[string]any{"enclosure_h5": {"roles": []any{"data"}, "href": "https://example.invalid/" + name + ".h5"}}
	full, _ := featureGranule(stacFeature{ID: name, Properties: all, Assets: assets}, "earthcare:x")
	trimmed, ok := featureGranule(stacFeature{ID: name, Properties: returned, Assets: assets}, "earthcare:x")
	if !ok || !reflect.DeepEqual(full, trimmed) {
		t.Fatalf("trimmed response lost metadata: %+v, want %+v", trimmed, full)
	}
	for key, value := range full.Metadata {
		if value == "" && key != "stac_collection" {
			t.Fatalf("test item lacks %s", key)
		}
	}
	if !slices.Contains(strings.Split(searchFields, ","), "assets") {
		t.Fatal("assets must be requested as a whole")
	}
}

func TestMAAPQueryRetriesOneStalledConnection(t *testing.T) {
	calls, stalls := 0, 1
	p := New(&http.Client{Transport: catalogueTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls <= stalls {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})})
	p.wait = 20 * time.Millisecond
	resp, err := p.getMAAP(t.Context(), catalogBase+"/search")
	if err != nil || calls != 2 {
		t.Fatalf("stalled query: %d calls, %v", calls, err)
	}
	// The wait covers headers only. A slow body must stay readable.
	time.Sleep(2 * p.wait)
	if body, err := io.ReadAll(resp.Body); err != nil || string(body) != "{}" {
		t.Fatalf("body %q %v", body, err)
	}
	resp.Body.Close()
	calls, stalls = 0, 9
	if _, err := p.getMAAP(t.Context(), catalogBase+"/search"); err == nil || !strings.Contains(err.Error(), "did not answer") || calls != 2 {
		t.Fatalf("persistent stall: %d calls, %v", calls, err)
	}
}

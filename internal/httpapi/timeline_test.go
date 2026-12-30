package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/daylist"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

func TestTimelineCoversEverySatelliteProduct(t *testing.T) {
	store, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const cap2b = "earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B"
	for source, products := range map[string][]model.Product{
		"goes18":    {{ProductKey: "goes18:ABI-L1b-RadF", DataType: "ABI-L1b-RadF"}, {ProductKey: "goes18:GLM-L2-LCFA", DataType: "GLM-L2-LCFA"}},
		"mtg":       {{ProductKey: "mtg:EO:EUM:DAT:0662", DataType: "EO:EUM:DAT:0662", DisplayName: "FCI Level 1c"}},
		"earthcare": {{ProductKey: cap2b, DataType: "ACM_CAP_2B", Metadata: map[string]string{"access_class": "open"}}, {ProductKey: "earthcare:GPortal:ATL_NOM_1B"}},
		"gpm":       {{ProductKey: "gpm:C2", DataType: "GPM_2ADPR", Version: "08", Satellite: "GPM"}, {ProductKey: "gpm:C1", DataType: "GPM_2ADPR", Version: "07", Satellite: "GPM"}},
		"era5":      {{ProductKey: "era5:reanalysis-era5-land"}},
	} {
		for i := range products {
			products[i].SourceID = source
		}
		if err := store.UpsertProducts(t.Context(), source, products); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	for key, days := range map[string]map[string]daylist.Runs{
		"goes18:ABI-L1b-RadF": {"": {{19000, 19001}, {19010, 19010}}},
		cap2b:                 {"BC": {{19900, 19909}}, "BA": {{19800, 19899}}},
	} {
		if err := store.SaveTimeline(t.Context(), key, state.Timeline{Days: days, CheckedAt: now, ListedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	handler := New(provider.NewRegistry(), store)
	get := func(etag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/timeline", nil)
		req.Header.Set("If-None-Match", etag)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	rec := get("")
	var got timelineResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("status %d: %v", rec.Code, err)
	}
	by := map[string]timelineProduct{}
	for _, p := range got.Products {
		by[p.Name] = p
	}
	if len(by) != 5 || len(got.Products) != 5 || got.Today != daylist.Day(now) {
		t.Fatalf("products %v", by)
	}
	if p := by["ABI-L1b-RadF"]; len(p.Rows) != 1 || p.Rows[0].Pending || len(p.Rows[0].Days) != 4 {
		t.Fatalf("listed product %+v", p)
	}
	if p := by["GLM-L2-LCFA"]; len(p.Rows) != 1 || !p.Rows[0].Pending {
		t.Fatalf("unlisted product %+v", p)
	}
	if _, ok := by["FCI Level 1c"]; !ok {
		t.Fatalf("EUMETSAT name missing in %v", by)
	}
	if p := by["GPM_2ADPR"]; len(p.Rows) != 2 || p.Rows[0].Code != "V07" || p.Rows[0].Tone != "older" || p.Rows[1].Code != "V08" || p.Rows[1].Tone != "latest" {
		t.Fatalf("versions %+v", p)
	}
	if p := by["ACM_CAP_2B"]; p.Access != "open" || len(p.Rows) != 2 || p.Rows[0].Code != "BA" || p.Rows[1].Code != "BC" || p.Rows[1].Tone == "" {
		t.Fatalf("baselines %+v", p)
	}
	if again := get(rec.Header().Get("ETag")); again.Code != http.StatusNotModified {
		t.Fatalf("unchanged timelines returned %d", again.Code)
	}
}

func TestProductVersionsShareOneName(t *testing.T) {
	for _, tc := range []struct {
		product    model.Product
		name, code string
		order      []int
	}{
		{model.Product{SourceID: "calipso", DataType: "CAL_LID_L1-Standard-V4-51", Version: "V4-51"}, "CAL_LID_L1-Standard", "V4-51", []int{4, 51}},
		{model.Product{SourceID: "calipso", DataType: "GloSSAC", Version: "2.24"}, "GloSSAC", "V2.24", []int{2, 24}},
		{model.Product{SourceID: "calipso", DataType: "CAL_MERRA2_ext_05km_V4-5", Version: "1"}, "CAL_MERRA2_ext_05km_V4-5", "V1", []int{1}},
		{model.Product{SourceID: "modis", DataType: "MYD03", Version: "6.1"}, "MYD03", "C6.1", []int{6, 1}},
		{model.Product{SourceID: "cloudsat", DataType: "ECMWF-AUX.P_R05"}, "ECMWF-AUX", "P_R05", []int{5, 0}},
		{model.Product{SourceID: "cloudsat", DataType: "ECMWF-AUX.P1_R05"}, "ECMWF-AUX", "P1_R05", []int{5, 1}},
		{model.Product{SourceID: "cloudsat", DataType: "3F-RMCP.R05_V0002"}, "3F-RMCP", "R05_V0002", []int{5, 0}},
		{model.Product{SourceID: "goes16", DataType: "ABI-L1b-RadF-Reproc"}, "ABI-L1b-RadF", reprocessed, nil},
		{model.Product{SourceID: "goes16", DataType: "ABI-L1b-RadF"}, "ABI-L1b-RadF", "", nil},
		{model.Product{SourceID: "sentinel", DataType: "S2MSI2A"}, "S2MSI2A", "", nil},
	} {
		name, code, order := productVersion(tc.product)
		if name != tc.name || code != tc.code || !slices.Equal(order, tc.order) {
			t.Errorf("%s %s: %q %q %v", tc.product.DataType, tc.product.Version, name, code, order)
		}
	}
	rows := []timelineRow{{Code: reprocessed}, {}}
	rankVersions(rows)
	if rows[0].Tone+rows[1].Tone != "" || rows[1].Code != "原始" {
		t.Fatalf("reprocessed product %+v", rows)
	}
}

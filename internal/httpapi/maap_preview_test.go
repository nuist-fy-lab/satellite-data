package httpapi

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nuist-fy-lab/satellite-data/internal/app"
	"github.com/nuist-fy-lab/satellite-data/internal/maapbaseline"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

func TestMAAPPreviewAndConflict(t *testing.T) {
	const key = "earthcare:EarthCAREL2Validated_MAAP:AC__TC__2B"
	store, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.UpsertProducts(t.Context(), "earthcare", []model.Product{{ProductKey: key, SourceID: "earthcare", DataType: "AC__TC__2B"}}); err != nil {
		t.Fatal(err)
	}
	reg, err := app.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	server := New(reg, store, nil)
	feed := httptest.NewRecorder()
	server.ServeHTTP(feed, httptest.NewRequest("GET", "/api/v1/downloads/maap-baselines", nil))
	var catalog maapbaseline.Catalog
	if err := json.Unmarshal(feed.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	review := catalog.Recommendations["AC__TC__2B"]
	if feed.Code != 200 || review.Reason == "" || review.ReviewedOn == "" || review.Periods.CodeAt("2025-11-18") != "BC" || len(catalog.Products["AC__TC__2B"]) < 4 {
		t.Fatalf("missing policy during offline startup: %+v", review)
	}
	post := func(path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		server.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/downloads/"+path, strings.NewReader(body)))
		if w.Code != want {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		return w
	}
	const route = "maap-baselines/preview"
	const span = `"start":"2025-11-17T00:00:00Z","end":"2025-11-19T00:00:00Z"`
	const choice = `"baseline_mode":"uniform","processing_baselines":["AD","BC"]`
	w := post(route, `{"product_key":"`+key+`",`+span+`,`+choice+`}`, 200)
	var p maapbaseline.Preview
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || len(p.Segments) != 2 || !p.Segments[0].Unknown || p.Revision == "" || p.Indexing.Pending != 2 {
		t.Fatalf("%+v %v", p, err)
	}
	post(route, `{"product_key":"`+key+`",`+span+`,"baseline_mode":"uniform","processing_baselines":[]}`, 400)
	order := `{"products":["` + key + `"],` + span + `,"options":{"` + key + `":{` + choice + `,"baseline_revision":"REV"}}}`
	post("batch", order, 409)
	post("batch", strings.Replace(order, "REV", p.Revision, 1), 202)
	w = post(route, `{"product_key":"`+key+`",`+span+`,"baseline_mode":"stable"}`, 200)
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || p.Reason != review.Reason || p.ReviewedOn != review.ReviewedOn || !p.RequiresChoice || p.Blocked {
		t.Fatalf("mismatched rationale %+v %v", p, err)
	}
	stable := strings.Replace(order, choice, `"baseline_mode":"stable"`, 1)
	stable = strings.Replace(stable, "REV", p.Revision, 1)
	post("batch", stable, 409)
	post("batch", strings.Replace(stable, `"baseline_revision"`, `"baseline_gap_action":"skip","baseline_revision"`, 1), 202)
}

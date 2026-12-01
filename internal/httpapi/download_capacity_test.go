package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

func TestDownloadEstimateValidatesSelectionWithoutCreatingOrder(t *testing.T) {
	store, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const key = "goes18:ABI-L1b-RadF"
	products := []model.Product{{ProductKey: key, SourceID: "goes18", DataType: "ABI-L1b-RadF", Cadence: "10m"}}
	if err := store.UpsertProducts(t.Context(), "goes18", products); err != nil {
		t.Fatal(err)
	}
	productKeys := []string{key}
	var peers []model.Product
	for n := 1; n < 32; n++ {
		product := fmt.Sprintf("modis:preview-%02d", n)
		productKeys = append(productKeys, product)
		peers = append(peers, model.Product{ProductKey: product, SourceID: "modis", Instrument: "MODIS"})
	}
	if err := store.UpsertProducts(t.Context(), "modis", peers); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2025, 1, 20, 0, 0, 0, 0, time.UTC)
	if err := store.SaveOfficialBatch(t.Context(), state.WorkBatch{Product: key, Days: []string{"2025-01-20"}},
		[]model.Granule{{ID: "scan", Start: day.Add(12*time.Hour + 20*time.Second),
			Assets: []model.Asset{{Name: "OR_ABI-L1b-RadF-M6C02_G18_s20250201200020.nc", Size: 500}}}}); err != nil {
		t.Fatal(err)
	}
	if err := store.RefreshCapacityProfiles(t.Context()); err != nil {
		t.Fatal(err)
	}

	handler := New(nil, store)
	body := `{"products":["` + key + `"],"start":"2025-01-20","end":"2025-01-22","options":{"` + key + `":{"band":2,"times":["12:00"]}}}`
	path := "/api/v1/download-tasks/estimate"
	request := func(path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		return w
	}
	start := time.Now()
	response := request(path, body)
	if time.Since(start) >= 3*time.Second || response.Code != http.StatusOK {
		t.Fatalf("estimate: status=%d elapsed=%s body=%s", response.Code, time.Since(start), response.Body)
	}
	var result struct {
		Products []state.CapacityEstimate `json:"products"`
		Total    int64                    `json:"estimated_bytes"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.Total != 1000 ||
		len(result.Products) != 1 || result.Products[0].Basis != "official_samples" {
		t.Fatalf("estimate response: %s (%v)", response.Body, err)
	}
	wide, err := json.Marshal(map[string]any{"products": productKeys, "start": "2000-01-01", "end": "2025-01-01"})
	if err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	wideResponse := request(path, string(wide))
	elapsed := time.Since(start)
	if elapsed >= 3*time.Second || wideResponse.Code != http.StatusOK {
		t.Fatalf("32-product estimate: status=%d elapsed=%s", wideResponse.Code, elapsed)
	}
	if err := json.Unmarshal(wideResponse.Body.Bytes(), &result); err != nil || len(result.Products) != 32 {
		t.Fatalf("32-product response: %s (%v)", wideResponse.Body, err)
	}
	for _, item := range result.Products {
		if item.Bytes == nil || *item.Bytes <= 0 {
			t.Errorf("missing estimate for %s: %+v", item.Product, item)
		}
	}
	t.Logf("32-product, 25-year estimate: %s", elapsed)
	for _, path := range []string{path, "/api/v1/download-tasks"} {
		if w := request(path, strings.Replace(body, "12:00", "12:01", 1)); w.Code != http.StatusBadRequest {
			t.Fatalf("unavailable scan time accepted at %s: %d (%s)", path, w.Code, w.Body)
		}
	}
	groups, err := store.DownloadGroupsByOwner(t.Context(), "local", 10)
	if err != nil || len(groups) != 0 {
		t.Fatalf("preview created a download: %+v, %v", groups, err)
	}
	if w := request("/api/v1/download-tasks", body); w.Code != http.StatusAccepted {
		t.Fatalf("confirm: %d (%s)", w.Code, w.Body)
	}
}

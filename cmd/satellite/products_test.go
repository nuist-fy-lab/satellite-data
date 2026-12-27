package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestProductKeysAndDataSelectionForEverySource(t *testing.T) {
	products := []string{"goes16:GLM-L2-LCFA", "goes17:GLM-L2-LCFA", "goes18:ABI-L1b-RadF", "goes19:ABI-L1b-RadF", "himawari8:AHI-L1b-FLDK", "himawari9:AHI-L1b-FLDK", "modis:C123-LAADS", "viirs:C456-LAADS", "mtg:EO:EUM:DAT:0678", "iasi:EO:EUM:DAT:METOP:IASIL1C-ALL", "iasi-ng:EO:EUM:DAT:0442", "earthcare:ATL_NOM_1B", "calipso:C789-ASDC", "cloudsat:2B-GEOPROF_R05", "era5:reanalysis-era5-single-levels"}
	for _, product := range products {
		t.Run(product, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != http.MethodPost || r.URL.Path != "/api/v1/downloads" {
					t.Errorf("CLI started scheduling instead of sending one order: %s %s", r.Method, r.URL.Path)
				}
				var body struct {
					Source, Collection, Start, End string
					Inputs                         map[string]json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if body.Collection != product || body.Start != "2024-01-01" || body.End != "2024-01-02" {
					t.Errorf("wrong selection payload: %+v", body)
				}
				if strings.HasPrefix(product, "era5:") && string(body.Inputs["variable"]) != `["2m_temperature"]` {
					t.Error("missing on-demand selection")
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"download": downloadRequest{ID: 1, CollectionID: product, SourceID: body.Source, State: "pending"}})
			}))
			defer server.Close()
			c := &client{base: server.URL, http: &http.Client{Timeout: time.Second}}
			args := []string{"--product", product, "--day", "2024-01-01"}
			if strings.HasPrefix(product, "era5:") {
				args = append(args, "--variable", "2m_temperature")
			}
			if err := c.downloadSubmit(args); err != nil {
				t.Fatal(err)
			}
			if calls != 1 {
				t.Fatalf("one order required %d requests", calls)
			}
		})
	}
	if _, _, err := resolveProduct("modis", "", "viirs:C456-LAADS"); err == nil {
		t.Fatal("accepted source mismatch")
	}
}

func TestCLIRepeatedProductsSubmitOneParentAndQueryStatus(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/downloads/batch":
			var data struct {
				Products []string `json:"products"`
				Start    string   `json:"start"`
				End      string   `json:"end"`
			}
			if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
				t.Error(err)
			}
			if len(data.Products) != 2 || data.Products[0] != "goes18:ABI-L1b-RadF" ||
				data.Products[1] != "modis:C123-LAADS" ||
				data.Start != "2023-05-03" || data.End != "2023-05-04" {
				t.Errorf("invalid multi-product payload: %+v", data)
			}
			_, _ = io.WriteString(w, `{"created":true,"group":{"id":30,"state":"running","products":2,"downloads":[{"id":31},{"id":32}]}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads/batch/30":
			_, _ = io.WriteString(w, `{"group":{"id":30,"state":"running","products":2,"assets_queued":20,"files_done":10,"files_failed":0,"downloads":[{"id":31},{"id":32}]}}`)
		default:
			t.Errorf("unexpected split CLI request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	client := &client{base: server.URL, http: &http.Client{Timeout: time.Second}}
	if err := client.downloadSubmit([]string{"--product", "goes18:ABI-L1b-RadF",
		"--product", "modis:C123-LAADS", "--day", "2023-05-03"}); err != nil {
		t.Fatal(err)
	}
	if err := client.downloadBatchStatus([]string{"--id", "30"}); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("CLI made %d network calls, wanted one submit and one status", calls)
	}
}

func TestEarthCAREOrderOptionsReachSingleAndBatchEndpoints(t *testing.T) {
	const product = "earthcare:EarthCAREL2Products_MAAP:AC__TC__2B"
	const second = "earthcare:EarthCAREL2Products_MAAP:ACM_CAP_2B"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("unexpected method: %s", r.Method)
		}
		type options struct {
			Related  bool   `json:"related_collections"`
			Baseline string `json:"processing_baseline"`
		}
		var payload struct {
			options
			Options map[string]options `json:"options"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		want := options{Related: true, Baseline: "BC"}
		switch r.URL.Path {
		case "/api/v1/downloads":
			if payload.options != want {
				t.Errorf("wrong single-product options: %+v", payload.options)
			}
			_, _ = io.WriteString(w, `{"download":{"id":1}}`)
		case "/api/v1/downloads/batch":
			if len(payload.Options) != 2 || payload.Options[product] != want || payload.Options[second] != want {
				t.Errorf("wrong per-product options: %+v", payload.Options)
			}
			_, _ = io.WriteString(w, `{"group":{"id":1,"downloads":[{"id":2},{"id":3}]}}`)
		default:
			t.Errorf("unexpected endpoint: %s", r.URL.Path)
		}
	}))
	defer server.Close()
	c := &client{base: server.URL, http: &http.Client{Timeout: time.Second}}
	args := []string{"--product", product, "--day", "2026-07-12", "--processing-baseline", "bc", "--related-collections"}
	if err := c.downloadSubmit(args); err != nil {
		t.Fatal(err)
	}
	if err := c.downloadSubmit(append(args, "--product", second)); err != nil {
		t.Fatal(err)
	}
}

func TestQueryUsesOneCentreRequestAndOmitsTransferSecrets(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodGet || r.URL.Query().Get("start") != "2024-01-01T00:00:00Z" || r.URL.Query().Get("end") != "2024-01-18T00:00:00Z" {
			t.Errorf("CLI split or changed the query: %s", r.URL)
		}
		_, _ = io.WriteString(w, `{"granules":[{"id":"g1","start":"2024-01-01T00:00:00Z","assets":[{"id":"a1","name":"result.nc","url":"https://cdn.example/?signature=private","auth_ref":"internal-credential"}]}]}`)
	}))
	defer server.Close()
	f, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	previous := os.Stdout
	os.Stdout = f
	defer func() { os.Stdout = previous }()
	c := &client{base: server.URL, http: &http.Client{Timeout: time.Second}}
	if err := c.queryProducts([]string{"--product", "modis:C123-LAADS", "--start", "2024-01-01", "--end", "2024-01-18", "--json"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || strings.Contains(string(data), "signature=private") || strings.Contains(string(data), "internal-credential") {
		t.Fatalf("unsafe thin CLI query: %d %s", calls, data)
	}
}

func TestMAAPCLISelection(t *testing.T) {
	const product = "earthcare:EarthCAREL2Products_MAAP:AC__TC__2B"
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var body struct {
			Product string   `json:"product_key"`
			Mode    string   `json:"baseline_mode"`
			Codes   []string `json:"processing_baselines"`
			End     string   `json:"end"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if r.URL.Path != "/api/v1/downloads/maap-baselines/preview" || body.Product != product || body.Mode != "uniform" || len(body.Codes) != 2 || body.End != "2026-07-13" {
			t.Errorf("unexpected preview: %+v", body)
		}
		_, _ = io.WriteString(w, `{"revision":"preview"}`)
	}))
	defer server.Close()
	c := &client{base: server.URL, http: &http.Client{Timeout: time.Second}}
	args := []string{"--product", product, "--day", "2026-07-12"}
	if err := c.downloadSubmit(append(args, "--processing-baseline", "BC,AD", "--preview-baselines")); err != nil {
		t.Fatal(err)
	}
	if err := c.downloadSubmit(append(args, "--baseline-mode", "stable")); err == nil || calls != 1 {
		t.Fatal("submitted without preview")
	}
}

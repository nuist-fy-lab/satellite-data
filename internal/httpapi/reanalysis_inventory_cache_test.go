package httpapi

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

func TestReanalysisInventoryCacheServesSameSnapshotWithAndWithoutGzip(t *testing.T) {
	store, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	_, err = store.ReplaceLocalFiles(t.Context(), []state.LocalFile{
		{Path: "/cams/archived.nc", Filename: "archived.nc", SourceID: "cams", Size: 10, State: "ok"},
	}, "scan")
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{store: store}
	if err := server.inventory.refresh(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	handler := withCompression(http.HandlerFunc(server.reanalysisInventory))
	read := func(encoding string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/reanalysis/inventory", nil)
		req.Header.Set("Accept-Encoding", encoding)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" ||
			response.Header().Get("Content-Length") != strconv.Itoa(response.Body.Len()) ||
			response.Header().Get("Content-Encoding") != encoding {
			t.Fatalf("unexpected %q response: %d %v", encoding, response.Code, response.Header())
		}
		var input io.Reader = response.Body
		if encoding == "gzip" {
			reader, err := gzip.NewReader(input)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			input = reader
		}
		body, err := io.ReadAll(input)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	plain := read("")
	if compressed := read("gzip"); compressed != plain {
		t.Fatal("compressed inventory differs from plain inventory")
	}
	var snapshot state.ERA5Inventory
	if err := json.Unmarshal([]byte(plain), &snapshot); err != nil || len(snapshot.Files) != 1 || snapshot.Files[0].Dataset != "cams:unclassified" {
		t.Fatalf("unexpected inventory: %+v %v", snapshot, err)
	}
}

func TestReanalysisInventorySummaryAndFilePagesShareRevision(t *testing.T) {
	inventory := state.ERA5Inventory{Unverified: 51, Bytes: 512}
	for i := 0; i < 51; i++ {
		inventory.Files = append(inventory.Files, state.ERA5InventoryFile{
			Name: fmt.Sprintf("%02d.nc", i), Dataset: "era5:unclassified", Bytes: 10, State: "ok",
		})
	}
	inventory.Files = append(inventory.Files, state.ERA5InventoryFile{Name: "cams.nc", Dataset: "cams:cams-global-reanalysis-eac4", Bytes: 2, Verified: true})
	snapshot, err := prepareReanalysisInventorySnapshot(inventory)
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{}
	server.inventory.latest.Store(snapshot)
	request := func(query string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		server.reanalysisInventory(response, httptest.NewRequest(http.MethodGet, "/api/v1/reanalysis/inventory?"+query, nil))
		return response
	}
	var summary struct {
		state.ERA5Inventory
		Unclassified []unclassifiedInventorySummary `json:"unclassified"`
	}
	response := request("view=summary")
	if err := json.Unmarshal(response.Body.Bytes(), &summary); err != nil || response.Code != 200 || len(summary.Files) != 1 || len(summary.Unclassified) != 1 {
		t.Fatalf("unexpected inventory summary: %+v %v", summary, err)
	}
	group := summary.Unclassified[0]
	if group.Files != 51 || group.Bytes != 510 || summary.Bytes != inventory.Bytes {
		t.Fatalf("incorrect summary totals: %+v", summary)
	}
	for offset, want := range map[int]int{0: 50, 50: 1} {
		response = request(fmt.Sprintf("unclassified=%s&revision=%s&offset=%d", group.Dataset, group.Revision, offset))
		var page struct{ Files []unclassifiedInventoryFile }
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || response.Code != 200 || len(page.Files) != want || page.Files[0].Name != fmt.Sprintf("%02d.nc", offset) {
			t.Fatalf("wrong inventory page at %d: %+v %v", offset, page, err)
		}
	}
	if response := request("unclassified=era5:unclassified&revision=old&offset=50"); response.Code != http.StatusConflict {
		t.Fatalf("stale page returned HTTP %d", response.Code)
	}
}

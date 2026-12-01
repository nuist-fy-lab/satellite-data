package httpapi

import (
	"compress/gzip"
	"encoding/json"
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

package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/app"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

func TestCatalogueVersionAlternativesDoNotMergeSourcesOrSatellites(t *testing.T) {
	products := []model.Product{
		{ProductKey: "modis:c61", SourceID: "modis", Satellite: "Aqua", DataType: "MYD03", Version: "6.1", OfficialID: "c61"},
		{ProductKey: "modis:c7", SourceID: "modis", Satellite: "Aqua", DataType: "MYD03", Version: "7", OfficialID: "c7"},
		{ProductKey: "modis:terra", SourceID: "modis", Satellite: "Terra", DataType: "MYD03", Version: "7"},
		{ProductKey: "viirs:c7", SourceID: "viirs", Satellite: "Aqua", DataType: "MYD03", Version: "7"},
		{ProductKey: "modis:MYD06", SourceID: "modis", Satellite: "Aqua", DataType: "MYD06_L2", Version: "7"},
	}
	got := catalogVersionAlternatives(products)
	if len(got) != 2 {
		t.Fatalf("unrelated sources/products linked as versions: %+v", got)
	}
	want := []collectionVersion{{ProductKey: "modis:c7", Version: "7", OfficialID: "c7"}}
	if !reflect.DeepEqual(got["modis:c61"], want) {
		t.Fatalf("C6.1 version candidates: %+v", got["modis:c61"])
	}
	if !reflect.DeepEqual(got["modis:c7"], []collectionVersion{{ProductKey: "modis:c61", Version: "6.1", OfficialID: "c61"}}) {
		t.Fatalf("C7 version candidates: %+v", got["modis:c7"])
	}
}

func TestCatalogueVersionAlternativesKeepDistinctUnversionedCollections(t *testing.T) {
	products := []model.Product{
		{ProductKey: "viirs:old", SourceID: "viirs", Satellite: "Suomi NPP", DataType: "AERDB", Version: ""},
		{ProductKey: "viirs:new", SourceID: "viirs", Satellite: "Suomi NPP", DataType: "AERDB", Version: "2.1"},
	}
	got := catalogVersionAlternatives(products)
	if len(got["viirs:old"]) != 1 || got["viirs:old"][0].ProductKey != "viirs:new" {
		t.Fatalf("versionless variant should remain addressable by collection ID: %+v", got)
	}
}

func TestDownloadCatalogueExposesDatedModesAndVersionAlternatives(t *testing.T) {
	const earthcareCalVal = "earthcare:EarthCAREL2InstChecked_MAAP:AC__TC__2B"
	const earthcareCommissioning = "earthcare:EarthCAREL2Products_MAAP:AC__TC__2B"
	const earthcareOpen = "earthcare:EarthCAREL2Validated_MAAP:AC__TC__2B"
	const earthcareJAXA = "earthcare:GPortal:AC__TC__2B"
	store, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, tc := range []struct {
		source string
		items  []model.Product
	}{
		{"goes16", []model.Product{{ProductKey: "goes16:ABI-L1b-RadF", SourceID: "goes16", DataType: "ABI-L1b-RadF", Satellite: "GOES-16", Cadence: "10m"}}},
		{"modis", []model.Product{
			{ProductKey: "modis:C1379841358-LAADS", SourceID: "modis", DataType: "MYD03", Satellite: "Aqua", Version: "6.1"},
			{ProductKey: "modis:C3860236666-LAADS", SourceID: "modis", DataType: "MYD03", Satellite: "Aqua", Version: "7"},
		}},
		{"earthcare", []model.Product{
			{ProductKey: earthcareCalVal, SourceID: "earthcare", DataType: "AC__TC__2B", Satellite: "EarthCARE", Version: "2.0"},
			{ProductKey: earthcareCommissioning, SourceID: "earthcare", DataType: "AC__TC__2B", Satellite: "EarthCARE", Version: "2.0"},
			{ProductKey: earthcareOpen, SourceID: "earthcare", DataType: "AC__TC__2B", Satellite: "EarthCARE", Version: "4.0"},
			{ProductKey: earthcareJAXA, SourceID: "earthcare", DataType: "AC__TC__2B", Satellite: "EarthCARE", Version: "2.0"},
		}},
	} {
		if err := store.UpsertProducts(t.Context(), tc.source, tc.items); err != nil {
			t.Fatal(err)
		}
	}
	observed := time.Date(2026, time.January, 1, 0, 3, 0, 0, time.UTC)
	for key, ids := range map[string][]string{
		earthcareOpen: {"earthcare:ECA_EXBD_AC__TC__2B_example", "earthcare:ECA_EXBC_AC__TC__2B_example", "earthcare:unknown"},
		earthcareJAXA: {"earthcare:gportal:ECA_J_AC__TC__2BS_example_vCb"},
	} {
		var granules []model.Granule
		for _, id := range ids {
			granules = append(granules, model.Granule{ID: id, Start: observed})
		}
		if err := store.SaveOfficialBatch(t.Context(), state.WorkBatch{Product: key, Days: []string{observed.Format(time.DateOnly)}}, granules); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RefreshEarthCAREBaselines(t.Context()); err != nil {
		t.Fatal(err)
	}
	registry, err := app.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	New(registry, store, nil).ServeHTTP(response, httptest.NewRequest("GET", "/api/v1/downloads/catalog", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("catalog: %d %s", response.Code, response.Body.String())
	}
	var payload struct {
		Products []struct {
			ProductKey  string `json:"product_key"`
			TimeProfile struct {
				ObservedScanModes []struct {
					Date string `json:"date"`
					Mode string `json:"mode"`
				} `json:"observed_scan_modes"`
			} `json:"time_profile"`
			VersionAlternatives []collectionVersion `json:"version_alternatives"`
			CollectionFamily    string              `json:"collection_family"`
			SharedAssetFamily   string              `json:"shared_asset_family"`
			ProcessingBaselines []string            `json:"processing_baselines"`
			ProcessingVersions  []string            `json:"processing_versions"`
		} `json:"products"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Products) != 7 {
		t.Fatalf("catalog expected seven entries, got %+v", payload.Products)
	}
	for _, item := range payload.Products {
		switch item.ProductKey {
		case earthcareOpen, earthcareCommissioning, earthcareCalVal:
			if !reflect.DeepEqual(item.ProcessingBaselines, []string{"AD", "BA", "BC", "BD"}) {
				t.Fatalf("ESA indexed processing versions: %+v", item.ProcessingBaselines)
			}
		case earthcareJAXA:
			if len(item.ProcessingBaselines) != 0 || !reflect.DeepEqual(item.ProcessingVersions, []string{"vCb"}) {
				t.Fatalf("JAXA indexed processing versions: baselines=%v versions=%v", item.ProcessingBaselines, item.ProcessingVersions)
			}
		default:
			if len(item.ProcessingBaselines) != 0 {
				t.Fatalf("processing baseline leaked into another product: %+v", item)
			}
		}
		switch item.ProductKey {
		case "goes16:ABI-L1b-RadF":
			if len(item.TimeProfile.ObservedScanModes) != 3 || item.TimeProfile.ObservedScanModes[0].Mode != "M3" || len(item.VersionAlternatives) != 0 {
				t.Fatalf("incorrect historical scan observations: %+v", item)
			}
		case "modis:C1379841358-LAADS":
			if len(item.VersionAlternatives) != 1 || item.VersionAlternatives[0].ProductKey != "modis:C3860236666-LAADS" {
				t.Fatalf("collection6.1 lost collection7 alternative: %+v", item)
			}
		case "modis:C3860236666-LAADS":
			if len(item.VersionAlternatives) != 1 || item.VersionAlternatives[0].Version != "6.1" {
				t.Fatalf("collection7 lost collection6.1 alternative: %+v", item)
			}
		case earthcareCalVal, earthcareCommissioning, earthcareOpen:
			if item.CollectionFamily != "EarthCAREL2:AC__TC__2B" || item.SharedAssetFamily != item.CollectionFamily || len(item.VersionAlternatives) != 2 {
				t.Fatalf("ESA access collection grouped incorrectly: %+v", item)
			}
			for _, alternative := range item.VersionAlternatives {
				if alternative.ProductKey == item.ProductKey || alternative.ProductKey == earthcareJAXA {
					t.Fatalf("incorrect alternative for %s: %+v", item.ProductKey, alternative)
				}
			}
		case earthcareJAXA:
			if item.CollectionFamily != "" || item.SharedAssetFamily != "" || len(item.VersionAlternatives) != 0 {
				t.Fatalf("JAXA product was linked to ESA collections: %+v", item)
			}
		default:
			t.Fatalf("unexpected entry: %+v", item)
		}
	}
}

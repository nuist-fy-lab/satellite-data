package central

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
)

func TestADSUsesItsOwnBindingAndSharesOnlyPublicSchema(t *testing.T) {
	store := testStore(t)
	cdsCredentialID, cdsAccountID := addAccount(t, store, "era5", "cds", Secret{Token: "fixture-cds-token"})
	_, adsAccountID := addAccount(t, store, "cams", "ads", Secret{Token: "fixture-ads-token"})
	const (
		jobID     = "job-from-both-stores"
		assetHost = "object-store.os-api.cci2.ecmwf.int"
	)
	var schemaReads, submissions, assetReads int
	service := NewService(store, &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		host, token := r.URL.Hostname(), r.Header.Get("PRIVATE-TOKEN")
		switch {
		case host == assetHost && r.URL.Path == "/constraints.json":
			if token != "" {
				t.Error("token reached public constraints")
			}
			return reply(http.StatusOK, `[{"variable":["particulate_matter_2.5um"]},{"variable":["ozone"],"pressure_level":["850"]},{"variable":["ozone"],"model_level":["60"]}]`), nil
		case host == assetHost && r.URL.Path == "/result.zip":
			assetReads++
			if token != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Range") != "bytes=2-3" {
				t.Error("wrong headers on ADS asset request")
			}
			resp := reply(http.StatusPartialContent, "ab")
			resp.Header.Set("Content-Range", "bytes 2-3/128")
			return resp, nil
		case host == sourceaccess.ADSHost && strings.Contains(r.URL.Path, "/catalogue/"):
			if token != "" {
				t.Error("token reached public catalogue request")
			}
			return reply(http.StatusOK, `{"id":"cams-global-reanalysis-eac4","links":[{"rel":"constraints","href":"https://`+assetHost+`/constraints.json"}]}`), nil
		case host == sourceaccess.ADSHost && strings.HasSuffix(r.URL.Path, "/execution"):
			submissions++
			if token != "fixture-ads-token" {
				t.Error("submission did not use the ADS token")
			}
			var body struct {
				Inputs map[string]json.RawMessage `json:"inputs"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil ||
				string(body.Inputs["date"]) != `["2020-02-01/2020-02-29"]` || string(body.Inputs["data_format"]) != `"netcdf_zip"` {
				t.Errorf("invalid ADS inputs: %v", body.Inputs)
			}
			return reply(http.StatusCreated, fmt.Sprintf(`{"jobID":%q,"status":"accepted"}`, jobID)), nil
		case host == sourceaccess.ADSHost && strings.HasSuffix(r.URL.Path, "/results"):
			if token != "fixture-ads-token" {
				t.Error("result lookup did not use its bound ADS token")
			}
			return reply(http.StatusOK, `{"asset":{"value":{"href":"https://`+assetHost+`/result.zip?signature=fixture","file:size":128,"type":"application/zip"}}}`), nil
		case host == sourceaccess.ADSHost && strings.Contains(r.URL.Path, "/processes/"):
			schemaReads++
			if token != "" {
				t.Error("token reached public schema request")
			}
			return reply(http.StatusOK, `{"id":"cams-global-reanalysis-eac4","inputs":{"variable":{},"time":{},"data_format":{}}}`), nil
		default:
			t.Errorf("unexpected upstream endpoint %s", r.URL.Path)
			return reply(http.StatusNotFound, ""), nil
		}
	})})
	if err := store.SaveBinding(t.Context(), "era5", jobID, Binding{AccountID: cdsAccountID, CredentialID: cdsCredentialID}); err != nil {
		t.Fatal(err)
	}
	collection := "cams:" + copernicus.EAC4
	process, err := service.Process(t.Context(), collection)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2020, 2, 1, 0, 0, 0, 0, time.UTC)
	plan, _, err := copernicus.PlanOrderPart("cams", collection, start, start.AddDate(0, 1, 0),
		map[string]json.RawMessage{"variable": json.RawMessage(`["particulate_matter_2.5um"]`)}, process)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Submit(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	for source, accountID := range map[string]int64{"era5": cdsAccountID, "cams": adsAccountID} {
		binding, err := store.Binding(t.Context(), source, jobID)
		if err != nil || binding.AccountID != accountID {
			t.Fatalf("%s binding = %+v (%v)", source, binding, err)
		}
	}
	w := httptest.NewRecorder()
	url := "https://" + sourceaccess.ADSHost + "/api/retrieve/v1/jobs/" + jobID + "/download"
	r := httptest.NewRequest(http.MethodPost, "/v1/fetch", strings.NewReader(fmt.Sprintf(`{"source_id":"cams","url":%q,"range":"bytes=2-3"}`, url)))
	service.Gateway().ServeHTTP(w, r)
	if w.Code != http.StatusPartialContent || w.Body.String() != "ab" || schemaReads != 1 || submissions != 1 || assetReads != 1 {
		t.Fatalf("fetch status=%d schema=%d submission=%d asset=%d", w.Code, schemaReads, submissions, assetReads)
	}
}

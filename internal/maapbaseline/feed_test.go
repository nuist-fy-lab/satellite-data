package maapbaseline

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestTimeline(t *testing.T) {
	data := `Plotly.newPlot("id",[
 {"legendgrouptitle":{"text":"Available Baselines"},"x":[86400000,86400000,86400000,86400000,86400000],"y":["P","P","P","P","P"],"base":["2024-01-01T00:00:00","2026-01-01T00:00:00.000000","2026-02-01T00:00:00","2025-03-01T00:00:00","2026-03-01T00:00:00"],"customdata":[
 ["ACM_CAP_2B","9","AD","2024-01-01T00:00:00"],
 ["ACM_CAP_2B; AC__TC__2B","11","BD","2024-07-25T00:00:00"],
 ["ACM_CAP_2B; AC__TC__2B","12","BC","2026-02-01T00:00:00"],
 ["ACM_CAP_2B","10","BA","2025-03-01T00:00:00"],
 ["ACM_CAP_2B","12","BC","2026-02-01T00:00:00"]]},
 {"legendgrouptitle":{"text":"Unavailable Baselines"},"x":[86400000],"y":["P"],"base":["2026-04-01T00:00:00"],"customdata":[["ACM_CAP_2B","13","CA","2026-04-01T00:00:00"]]}
 ],{})`
	history := map[string][]Period{}
	raw, err := chartData([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	got, err := parse(raw, history)
	if err != nil {
		t.Fatal(err)
	}
	for _, product := range []string{"ACM_CAP_2B", "AC__TC__2B"} {
		rs := got[product]
		if product == "ACM_CAP_2B" {
			if len(rs) != 4 || rs[0].Code != "AD" || rs[1].Code != "BA" {
				t.Fatal(rs)
			}
			rs = rs[2:]
		}
		if len(rs) != 2 || rs[0].Code != "BD" || rs[0].ValidFrom != "2024-07-25" || rs[1].Code != "BC" {
			t.Fatal(rs)
		}
	}
	if r := history["ACM_CAP_2B"]; len(r) != 6 || r[5].Available || r[5].End != "2026-04-02" {
		t.Fatal(r)
	}
	if got["ACM_CAP_2B"][3].Deployment != "2026-03-01" {
		t.Fatal("duplicate selected")
	}
}

type transport func(*http.Request) (*http.Response, error)

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) { return t(r) }
func TestConditionalAndInvalidResponse(t *testing.T) {
	var f Feed
	f.current.Store(&Snapshot{Products: map[string][]Revision{"ACM_CAP_2B": {{Code: "BD"}}}, Stale: true})
	v := validator{etag: "tag"}
	status := 304
	client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != URL || r.Header.Get("If-None-Match") != "tag" {
			t.Fatal("invalid request")
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("Plotly.newPlot('id',[],{})"))}, nil
	})}
	if err := f.refresh(t.Context(), client, &v); err != nil || f.Snapshot().Stale || f.Snapshot().CheckedAt.IsZero() {
		t.Fatal("304 not applied", err)
	}
	before := f.Snapshot()
	status = 200
	if err := f.refresh(t.Context(), client, &v); err == nil || f.Snapshot() != before {
		t.Fatal("invalid data replaced snapshot")
	}
}

func TestOfficialFile(t *testing.T) {
	file := os.Getenv("MAAP_TIMELINE_FIXTURE")
	if file == "" {
		t.Skip("optional full-size ESA chart fixture")
	}
	f := Feed{path: filepath.Join(t.TempDir(), "timeline.json")}
	client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		body, err := os.Open(file)
		return &http.Response{StatusCode: 200, Body: body, Header: http.Header{}}, err
	})}
	if err := f.refresh(t.Context(), client, &validator{}); err != nil {
		t.Fatal(err)
	}
	snap := f.Snapshot()
	var restored Feed
	restored.restore(f.path)
	if cached := restored.Snapshot(); cached == nil || !cached.Stale || !reflect.DeepEqual(cached.Products, snap.Products) || !reflect.DeepEqual(cached.History, snap.History) {
		t.Fatal("lost last good chart across restart")
	}
	t.Log(len(snap.Products), snap.Products["ACM_CAP_2B"], snap.Products["CPR_NOM_1B"])
}

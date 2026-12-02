package viirs

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

func TestCloudPropertiesSearchUsesCurrentArchiveRevision(t *testing.T) {
	const first = "CLDPROP_L2_VIIRS_SNPP.A2026198.0400.011."
	const second = "CLDPROP_L2_VIIRS_SNPP.A2026198.0406.011."
	old := first + "2026198162814.nc"
	current := first + "2026223155723.nc"
	next := second + "2026223155750.nc"
	start := time.Date(2026, 7, 17, 4, 0, 0, 0, time.UTC)
	entry := func(id, name string, at time.Time) cmrGranule {
		return cmrGranule{ID: id, ProducerGranuleID: name, TimeStart: at.Format(time.RFC3339), TimeEnd: at.Add(6 * time.Minute).Format(time.RFC3339),
			Links: []cmrLink{{Rel: "/data#", Href: "https://data.laadsdaac.earthdatacloud.nasa.gov/" + name}}}
	}
	var payload granuleFeed
	payload.Feed.Entries = []cmrGranule{entry("old", old, start), entry("current", current, start), entry("old2", second+"2026198162803.nc", start.Add(6*time.Minute))}
	count := 0
	p := New(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var data []byte
		switch r.URL.Path {
		case "/search/granules.json":
			data, _ = json.Marshal(payload)
		case "/api/v2/content/details" + cloudPropertiesPath + "2026/198":
			count++
			data, _ = json.Marshal(map[string]any{"file_count": 2, "content": []archiveFile{{Name: current, Size: 321, ResourceType: "File", Status: "Online"}, {Name: next, Size: 456, ResourceType: "File", Status: "Online"}}})
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})})
	q := model.Query{CollectionID: "viirs:" + cloudPropertiesCollection, Start: start, End: start.Add(12 * time.Minute)}
	p.catalog = []model.Collection{{ID: q.CollectionID}}
	p.catalogTime = time.Now()
	got, err := p.Search(t.Context(), q)
	if err != nil || len(got) != 2 || count != 1 {
		t.Fatalf("got %v, err %v, directories %d", got, err, count)
	}
	for i, g := range got {
		name := []string{current, next}[i]
		if g.Assets[0].Name != name || !strings.HasSuffix(g.Assets[0].URL, "/"+name) || g.Assets[0].Size != []int64{321, 456}[i] {
			t.Fatalf("invalid asset %+v", g)
		}
	}
	if got[0].ID != "viirs:current" || got[1].ID != "viirs:laads:"+next || !strings.Contains(got[0].Metadata["granule_aliases"], "viirs:old") || got[1].Metadata["concept_id"] != "" {
		t.Fatalf("invalid revision identities: %+v", got)
	}
}

package earthcare

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

func TestJAXASearchPagesAndKeepsNativeProductRevision(t *testing.T) {
	const name = "ECA_J_AUX__3D_AXS_20260620T0006_20260620T0017_11700C_vCc"
	var records [2]jaxaRecord
	for i := range records {
		records[i].Identifier = name
		records[i].Start = "2026-06-20T00:06:38.123"
		records[i].End = "2026-06-20T00:17:41.000"
		records[i].Product.FileName = "product.gportal.jaxa.jp:/products/Standard/EarthCARE/CPR/AUX-3D/vC/2026/06/20/" + name + ".h5"
		records[i].Product.Size = "3087619"
		records[i].Product.Version = "vCc"
	}
	// The second page contains a different baseline.
	records[1].Identifier = strings.TrimSuffix(name, "vCc") + "vBb"
	records[1].Product.FileName = strings.Replace(records[1].Product.FileName, name, records[1].Identifier, 1)
	records[1].Product.Version = "vBb"
	var requests int
	p := New(&http.Client{Transport: catalogueTransport(func(req *http.Request) (*http.Response, error) {
		q := req.URL.Query()
		if req.URL.Host != "csw.gportal.jaxa.jp" || q.Get("datasetId") != "16104001" ||
			q.Get("startTime") != "2026-06-19T23:40:00Z" || q.Get("startIndex") != []string{"1", "2"}[requests] {
			t.Fatalf("unexpected JAXA catalogue request: %s", req.URL)
		}
		page, err := json.Marshal(map[string]any{
			"properties": map[string]int{"numberOfRecordsMatched": 2},
			"features":   []any{map[string]any{"properties": records[requests]}},
		})
		requests++
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(page)))}, err
	})})
	start := time.Date(2026, 6, 20, 0, 10, 0, 0, time.UTC)
	result, err := p.Search(t.Context(), model.Query{
		CollectionID: "earthcare:GPortal:AUX__3D", Start: start, End: start.Add(time.Hour), ProcessingBaseline: "CC",
	})
	if err != nil || requests != 2 || len(result) != 1 {
		t.Fatalf("unexpected CSW result: %+v requests=%d err=%v", result, requests, err)
	}
	g := result[0]
	a := g.Assets[0]
	if g.ID != "earthcare:gportal:"+name || g.Metadata["processing_version"] != "vCc" ||
		a.Name != name+".h5" || a.Size != 3087619 || a.AuthRef != "earthcare" ||
		a.URL != "sftp://sftp.gportal.jaxa.jp/product/Standard/EarthCARE/CPR/AUX-3D/vC/2026/06/20/"+name+".h5" {
		t.Fatalf("unexpected CSW granule: %+v", g)
	}
}

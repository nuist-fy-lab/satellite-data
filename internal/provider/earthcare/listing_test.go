package earthcare

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestListMAAPDayUsesOfficialStartAndAllPages(t *testing.T) {
	const second = "https://catalog.maap.eo.esa.int/catalogue/search?startRecord=3"
	feature := func(id, start string) string {
		return fmt.Sprintf(`{"id":%q,"properties":{"start_datetime":%q}}`, id, start)
	}
	matched := 4
	p := New(&http.Client{Transport: catalogueTransport(func(req *http.Request) (*http.Response, error) {
		body := `[` + feature("ECA_EXBC_ATL_NOM_1B_20260810T235959Z_20260811T010000Z_12055C", "2026-08-11T00:00:01.000Z") + `,` +
			feature("ECA_EXCA_ATL_NOM_1B_20260811T010000Z_20260811T020000Z_12055D", "2026-08-11T01:00:00.000Z") + `],
			"links":[{"rel":"next","href":"` + second + `"}]`
		if req.URL.Query().Get("startRecord") == "3" {
			// The first item belongs to the previous day, the second has no edition.
			body = `[` + feature("ECA_EXBC_ATL_NOM_1B_20260810T233000Z_20260811T003000Z_12055B", "2026-08-10T23:30:00.000Z") + `,` +
				feature("something-else", "2026-08-11T02:00:00.000Z") + `]`
		} else if q := req.URL.Query(); q.Get("collections") != "EarthCAREL1Validated_MAAP" || q.Get("fields") != listingFields ||
			q.Get("datetime") != "2026-08-11T00:00:00Z/2026-08-12T00:00:00Z" {
			t.Errorf("unexpected query %s", req.URL.RawQuery)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(
			fmt.Sprintf(`{"numberMatched":%d,"features":%s}`, matched, body)))}, nil
	})})
	day := time.Date(2026, 8, 11, 0, 0, 0, 0, time.UTC)
	items, err := p.ListMAAPDay(t.Context(), "EarthCAREL1Validated_MAAP", day)
	if err != nil || len(items) != 2 {
		t.Fatalf("%+v %v", items, err)
	}
	if got := items[0]; got.Product != "ATL_NOM_1B" || got.Code != "BC" || got.Observation != "2026-08-11T00:00:01Z/12055C" {
		t.Fatalf("first item %+v", got)
	}
	matched = 5
	if _, err := p.ListMAAPDay(t.Context(), "EarthCAREL1Validated_MAAP", day); err == nil {
		t.Fatal("a short listing must not count as complete")
	}
}

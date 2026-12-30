package daylist

import (
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

type transport func(*http.Request) (int, string)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) {
	status, body := f(r)
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func lister(f transport) *Lister {
	l := New(&http.Client{Transport: f})
	l.backoff = time.Microsecond
	return l
}

func day(text string) int {
	at, err := time.Parse(time.DateOnly, text)
	if err != nil {
		panic(err)
	}
	return Day(at)
}

func text(runs Runs) string {
	var out []string
	for _, r := range runs {
		out = append(out, Date(r[0]).Format(time.DateOnly)+"/"+Date(r[1]).Format(time.DateOnly))
	}
	return strings.Join(out, " ")
}

func TestRuns(t *testing.T) {
	runs := FromDays(map[int]bool{5: true, 3: true, 4: true, 9: true})
	if !slices.Equal(runs, Runs{{3, 5}, {9, 9}}) || !slices.Equal(Unpack(runs.Pack()), runs) || !slices.Equal(runs.Pack(), []int{3, 3, 3, 1}) {
		t.Fatalf("runs %v packed %v", runs, runs.Pack())
	}
	// A newer listing may add days, remove days and return older ones too.
	if got := runs.Update(5, Runs{{1, 1}, {6, 7}}); !slices.Equal(got, Runs{{3, 4}, {6, 7}}) {
		t.Fatalf("update %v", got)
	}
}

func TestArchive(t *testing.T) {
	for key, want := range map[string]string{
		"goes18:ABI-L1b-RadF": NOAA, "iasi-ng:EO:EUM:DAT:0442": EUMETSAT, "sentinel:2:S2MSI1C": CDSE,
		"earthcare:EarthCAREL2Validated_MAAP:ACM_CAP_2B": MAAP, "earthcare:GPortal:ATL_NOM_1B": "",
		"era5:reanalysis-era5-land": "", "cams:cams-global-reanalysis-eac4": "",
	} {
		source, _, _ := strings.Cut(key, ":")
		if got := Archive(model.Product{ProductKey: key, SourceID: source}); got != want {
			t.Errorf("%s listed by %q, want %q", key, got, want)
		}
	}
}

func TestNOAAReadsBothLayouts(t *testing.T) {
	folders := map[string][]string{
		"RadF/": {"2000", "2024", "2025"}, "RadF/2024/": {"366"}, "RadF/2025/": {"001", "003"},
		"FLDK/": {"2024"}, "FLDK/2024/": {"01", "02"}, "FLDK/2024/02/": {"28", "29"},
	}
	l := lister(func(r *http.Request) (int, string) {
		prefix := r.URL.Query().Get("prefix")
		names, ok := folders[prefix]
		if !ok || r.URL.Host != "noaa-goes16.s3.amazonaws.com" {
			t.Errorf("unexpected request %s", r.URL)
		}
		body := "<ListBucketResult>"
		for _, name := range names {
			body += "<CommonPrefixes><Prefix>" + prefix + name + "/</Prefix></CommonPrefixes>"
		}
		return 200, body + "</ListBucketResult>"
	})
	list := func(id string, first int) string {
		runs, err := l.Days(t.Context(), model.Product{SourceID: "goes16", OfficialID: id}, first, day("2025-12-31"))
		if err != nil {
			t.Fatal(err)
		}
		return text(runs)
	}
	if got := list("RadF", 0); got != "2024-12-31/2025-01-01 2025-01-03/2025-01-03" {
		t.Fatal(got)
	}
	// January lies before the requested days, so it is not opened.
	if got := list("FLDK", day("2024-02-29")); got != "2024-02-29/2024-02-29" {
		t.Fatal(got)
	}
}

func TestNASAIntervalsEndBeforeTheLastDay(t *testing.T) {
	calls := 0
	l := lister(func(r *http.Request) (int, string) {
		if calls++; calls == 1 {
			return 503, ""
		}
		if q := r.URL.Query(); q.Get("concept_id") != "C1-LAADS" || q.Get("interval") != "day" || q.Get("end_date") != "2024-03-06T00:00:00Z" {
			t.Errorf("query %s", r.URL.RawQuery)
		}
		at := func(d string) int { return day(d) * 86400 }
		return 200, fmt.Sprintf(`[{"concept-id":"C1-LAADS","intervals":[[%d,%d,9],[%d,%d,1]]}]`, at("2024-03-01"), at("2024-03-03"), at("2024-03-05"), at("2024-03-06"))
	})
	product := model.Product{SourceID: "modis", Metadata: map[string]string{"concept_id": "C1-LAADS"}}
	runs, err := l.Days(t.Context(), product, 0, day("2024-03-05"))
	if err != nil || text(runs) != "2024-03-01/2024-03-02 2024-03-05/2024-03-05" || calls != 2 {
		t.Fatalf("%s after %d calls: %v", text(runs), calls, err)
	}
	refused := lister(func(*http.Request) (int, string) { calls++; return 400, "" })
	if calls = 0; true {
		if _, err := refused.Days(t.Context(), product, 0, 1); err == nil || calls != 1 {
			t.Fatalf("a rejected request ran %d times: %v", calls, err)
		}
	}
}

func TestEUMETSATWalksTheCalendar(t *testing.T) {
	l := lister(func(r *http.Request) (int, string) {
		link := func(rel string, titles ...string) (int, string) {
			var out []string
			for _, title := range titles {
				out = append(out, `{"title":"`+title+`","rel":"`+rel+`"}`)
			}
			return 200, `{"links":[` + strings.Join(out, ",") + `]}`
		}
		_, path, _ := strings.Cut(r.URL.EscapedPath(), "/collections/EO%3AEUM%3ADAT%3A0662/dates")
		switch path {
		case "":
			return link("collection/year", "2023", "2024")
		case "/2024":
			return link("year/month", "01", "02")
		case "/2024/02":
			return link("month/day", "01", "02", "04")
		}
		t.Errorf("unexpected request %s", r.URL)
		return 404, ""
	})
	runs, err := l.Days(t.Context(), model.Product{SourceID: "mtg", OfficialID: "EO:EUM:DAT:0662"}, day("2024-02-02"), day("2024-12-31"))
	if err != nil || text(runs) != "2024-02-02/2024-02-02 2024-02-04/2024-02-04" {
		t.Fatalf("%s %v", text(runs), err)
	}
}

var windowText = regexp.MustCompile(`Start ge (\S+) and ContentDate/Start lt ([^\s)]+)\)`)

func TestSentinelFindsEveryDay(t *testing.T) {
	// Frequent files, one file a day outside the sampled minutes, a gap, then
	// a ten-day composite.
	var files []span
	add := func(at string, step, length time.Duration, n int) {
		start, err := time.Parse(time.RFC3339, at)
		if err != nil {
			t.Fatal(err)
		}
		for i := range n {
			var s span
			s.ContentDate.Start = start.Add(time.Duration(i) * step)
			s.ContentDate.End = s.ContentDate.Start.Add(length)
			files = append(files, s)
		}
	}
	add("2024-01-02T00:00:00Z", 5*time.Minute, 5*time.Minute, 20*288)
	add("2024-01-22T03:00:00Z", 24*time.Hour, time.Minute, 5)
	add("2024-06-01T00:00:00Z", time.Hour, 10*24*time.Hour, 1)
	calls := 0
	l := lister(func(r *http.Request) (int, string) {
		calls++
		q := r.URL.Query()
		if !strings.Contains(q.Get("$filter"), "'L2__NO2___'") || !strings.Contains(q.Get("$filter"), "startswith(Name,'S5P_')") {
			t.Errorf("filter %s", q.Get("$filter"))
		}
		var top int
		fmt.Sscan(q.Get("$top"), &top)
		var out []string
		for _, f := range files {
			for _, w := range windowText.FindAllStringSubmatch(q.Get("$filter"), -1) {
				from, _ := time.Parse(time.RFC3339, w[1])
				to, _ := time.Parse(time.RFC3339, w[2])
				if s := f.ContentDate.Start; !s.Before(from) && s.Before(to) && len(out) < top {
					out = append(out, `{"ContentDate":{"Start":"`+s.Format(time.RFC3339)+`","End":"`+f.ContentDate.End.Format(time.RFC3339)+`"}}`)
				}
			}
		}
		return 200, `{"value":[` + strings.Join(out, ",") + `]}`
	})
	product := model.Product{SourceID: "sentinel", ProductKey: "sentinel:5P:L2__NO2___"}
	runs, err := l.Days(t.Context(), product, 0, day("2024-06-20"))
	if err != nil || text(runs) != "2024-01-02/2024-01-26 2024-06-01/2024-06-10" {
		t.Fatalf("%s %v", text(runs), err)
	}
	if calls > 25 {
		t.Fatalf("%d requests for six months", calls)
	}
}

func TestCloudSatDaysAndClimatologies(t *testing.T) {
	refs := func(names ...string) (int, string) {
		body := `<catalog xmlns="http://www.unidata.ucar.edu/namespaces/thredds/InvCatalog/v1.0"><dataset name="top">`
		for _, name := range names {
			if strings.HasSuffix(name, ".nc") {
				body += `<dataset name="` + name + `"/>`
			} else {
				body += `<catalogRef name="` + name + `"/>`
			}
		}
		return 200, body + `</dataset></catalog>`
	}
	l := lister(func(r *http.Request) (int, string) {
		_, path, _ := strings.Cut(r.URL.Path, "/cloudsat-data/")
		switch path {
		case "2B-GEOPROF.P1_R05/catalog.xml":
			return refs("2010", "2011")
		case "2B-GEOPROF.P1_R05/2010/catalog.xml":
			return refs("001", "002")
		case "2B-GEOPROF.P1_R05/2011/catalog.xml":
			return refs("010")
		case "3F-RMCP.R05_V0002/catalog.xml":
			return refs("annual", "monthly")
		case "3F-RMCP.R05_V0002/monthly/catalog.xml":
			return refs("2010-02_CS_3F-RMCP_5x5_R05_V0002_U001.nc", "2010-04_CS_3F-RMCP_5x5_R05_V0002_U001.nc")
		}
		t.Errorf("unexpected request %s", r.URL)
		return 404, ""
	})
	for id, want := range map[string]string{
		"2B-GEOPROF.P1_R05": "2010-01-01/2010-01-02 2011-01-10/2011-01-10",
		"3F-RMCP.R05_V0002": "2010-02-01/2010-02-28 2010-04-01/2010-04-30",
	} {
		runs, err := l.Days(t.Context(), model.Product{SourceID: "cloudsat", OfficialID: id}, 0, day("2024-01-01"))
		if err != nil || text(runs) != want {
			t.Fatalf("%s: %s %v", id, text(runs), err)
		}
	}
}

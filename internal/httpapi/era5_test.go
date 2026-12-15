package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/authstore"
	"github.com/nuist-fy-lab/satellite-data/internal/central"
	"github.com/nuist-fy-lab/satellite-data/internal/era5daily"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

func TestERA5CDSLimitsAdminUpdate(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	store, err := state.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	auth, err := authstore.Open(filepath.Join(dir, "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer auth.Close()
	session := func(role string) string {
		t.Helper()
		user, err := auth.CreateUser(ctx, role, "fixture-test-password", role)
		if err != nil {
			t.Fatal(err)
		}
		token, err := auth.CreateSession(ctx, user.ID, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	admin, reader := session("admin"), session("user")
	handler := NewWithAuth(provider.NewRegistry(), store, nil, auth, time.Hour)
	for _, tc := range []struct {
		method, token, origin, body string
		status                      int
		limits                      state.ERA5CDSLimits
	}{
		{"GET", "", "", "", 401, state.ERA5CDSLimits{}},
		{"GET", admin, "", "", 200, state.ERA5CDSLimits{Queue: 2, Upstream: 3}},
		{"PUT", reader, "", `{"queue_limit":3}`, 403, state.ERA5CDSLimits{}},
		{"PUT", admin, "https://other.example", `{"queue_limit":3}`, 403, state.ERA5CDSLimits{}},
		{"PUT", admin, "", `{"queue_limit":9}`, 400, state.ERA5CDSLimits{}},
		{"PUT", admin, "http://example.com", `{"queue_limit":3}`, 200, state.ERA5CDSLimits{Queue: 3, Upstream: 4}},
		{"GET", admin, "", "", 200, state.ERA5CDSLimits{Queue: 3, Upstream: 4}},
	} {
		req := httptest.NewRequest(tc.method, "/api/v1/era5/cds-limits", strings.NewReader(tc.body))
		req.Header.Set("Origin", tc.origin)
		if tc.token != "" {
			req.AddCookie(&http.Cookie{Name: accessSessionCookie, Value: tc.token})
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != tc.status {
			t.Fatalf("%s %s returned %d, want %d: %s", tc.method, tc.body, res.Code, tc.status, res.Body)
		}
		if tc.status == 200 {
			var limits state.ERA5CDSLimits
			if err := json.Unmarshal(res.Body.Bytes(), &limits); err != nil || limits != tc.limits {
				t.Fatalf("limits = %+v, want %+v: %v", limits, tc.limits, err)
			}
		}
	}
}

func TestERA5CalendarServesPersistedCoverageWithoutOpeningArchive(t *testing.T) {
	dir := t.TempDir()
	runtime := &era5daily.Runtime{Root: filepath.Join(dir, "missing-archive"), Python: filepath.Join(dir, "missing-python")}
	index := filepath.Join(dir, "era5-calendar.json")
	fixture, err := json.Marshal(map[string]any{
		"global": true, "root": runtime.Root, "levels": era5daily.PressureLevels,
		"files": json.RawMessage(`{
  "specific_humidity": {"2024-02-29": {"file":"PressureLayer/Q/2024/20240229.Q.nc", "masks":{"500":4097,"850":1}}},
  "boundary_layer_height": {"2025-01-01": {"file":"SingleLayer/BLH/2025/20250101.BLH.nc","masks":{"0":16777215}}}
}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(index, fixture, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	runtime.StartCalendarIndex(ctx, index)
	s := &Server{central: &central.Service{DailyArchive: runtime}}
	read := func(query string, result any) {
		t.Helper()
		w := httptest.NewRecorder()
		s.era5DailyInventory(w, httptest.NewRequest(http.MethodGet, "/api/v1/era5/daily?"+query, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", query, w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), result); err != nil {
			t.Fatal(err)
		}
	}
	var summary struct {
		era5daily.CalendarSummary
		Variables []era5daily.Variable `json:"variables"`
		Levels    []int                `json:"levels"`
	}
	read("view=summary&group=all", &summary)
	if summary.Year != 2025 || len(summary.Years) != 2 || len(summary.Variables) != len(era5daily.Variables) || len(summary.Levels) != len(era5daily.PressureLevels) {
		t.Fatalf("unexpected initial summary: %+v", summary)
	}
	read("view=summary&group=pressure", &summary)
	q := summary.Days["2024-02-29"]["specific_humidity"]
	if summary.Year != 2024 || len(summary.Years) != 1 || q.Hours != 2 || q.Levels[500] != 2 || q.Levels[850] != 1 {
		t.Fatalf("unexpected pressure summary: %+v", summary)
	}
	var day era5daily.DayDetail
	read("variable=specific_humidity&day=2024-02-29", &day)
	if day.File != "PressureLayer/Q/2024/20240229.Q.nc" || len(day.Hours) != 2 || len(day.Hours[0]) != 2 || len(day.Hours[12]) != 1 {
		t.Fatalf("unexpected hourly coverage: %+v", day)
	}
	var legacy struct {
		Days []era5daily.DayDetail `json:"days"`
	}
	read("variable=specific_humidity&year=2024&month=2", &legacy)
	if len(legacy.Days) != 1 || legacy.Days[0].Day != day.Day {
		t.Fatalf("unexpected legacy response: %+v", legacy)
	}
}

type cdsTransport func(*http.Request) (*http.Response, error)

func (f cdsTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestERA5RequiresAdminAndNeverUsesTheDownloaderForSubmissions(t *testing.T) {
	dir := t.TempDir()
	store, err := state.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	auth, err := authstore.Open(filepath.Join(dir, "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer auth.Close()
	user, err := auth.CreateUser(t.Context(), "admin", "correct horse battery staple", "admin")
	if err != nil {
		t.Fatal(err)
	}
	session, err := auth.CreateSession(t.Context(), user.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	client := &http.Client{Transport: cdsTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		body := `{"id":"reanalysis-era5-single-levels","inputs":{"variable":{}}}`
		code := http.StatusOK
		if r.Method == http.MethodPost {
			body = `{"jobID":"request-1","status":"accepted"}`
			code = http.StatusAccepted
		} else if strings.HasSuffix(r.URL.Path, "/results") {
			body = `{"asset":{"value":{"href":"https://cds.example/download?signature=private","file:size":128,"type":"application/x-netcdf"}}}`
		} else if strings.HasSuffix(r.URL.Path, "/jobs/request-1") {
			body = `{"jobID":"request-1","status":"successful"}`
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	p := copernicus.New(copernicus.ERA5, client)
	vault, err := central.OpenVault(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	access, err := central.OpenStore(filepath.Join(dir, "access.db"), vault)
	if err != nil {
		t.Fatal(err)
	}
	defer access.Close()
	handler := NewWithAuth(provider.NewRegistry(p), store, nil, auth, time.Hour, central.NewService(access, client))
	body := `{"collection":"era5:reanalysis-era5-single-levels","inputs":{"variable":["2m_temperature"]}}`
	for _, endpoint := range []struct{ method, url string }{
		{http.MethodPost, "/api/v1/era5/requests"},
		{http.MethodGet, "/api/v1/era5/requests/request-1"},
		{http.MethodGet, "/api/v1/era5/requests/request-1/result"},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(endpoint.method, endpoint.url, strings.NewReader(body)))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("unauthorized status=%d", w.Code)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("unauthorized access reached CDS")
	}
	request := func(origin string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/era5/requests", strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: accessSessionCookie, Value: session})
		r.Header.Set("Content-Type", "application/json")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		return r
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, request("https://other.example"))
	if w.Code != http.StatusForbidden || calls.Load() != 0 {
		t.Fatal("cross-origin mutation accepted")
	}
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, request(""))
	if w.Code != http.StatusServiceUnavailable || calls.Load() != 0 {
		t.Fatalf("unconfigured token: status=%d calls=%d", w.Code, calls.Load())
	}
	credential, err := access.UpsertCredential(t.Context(), central.CredentialSpec{Alias: "CDS", Kind: "cds", Secret: central.Secret{Token: "test-only-placeholder"}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := access.UpsertAccount(t.Context(), central.AccountSpec{Alias: "ERA5", SourceID: "era5", CredentialID: &credential.ID, Enabled: true, ProxyMode: "direct"}); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, request(""))
	if w.Code != http.StatusAccepted || w.Header().Get("Location") != "/api/v1/era5/requests/request-1" || calls.Load() != 2 {
		t.Fatalf("submission: status=%d calls=%d body=%s", w.Code, calls.Load(), w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "test-only-placeholder") {
		t.Fatal("unsafe job response")
	}
	_, adminKey, err := auth.CreateAPIKey(t.Context(), user.ID, "admin CLI")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := auth.CreateUser(t.Context(), "reader", "correct horse battery staple", "user")
	if err != nil {
		t.Fatal(err)
	}
	_, readerKey, err := auth.CreateAPIKey(t.Context(), reader.ID, "reader CLI")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{readerKey, ""} {
		for _, endpoint := range []struct{ method, path string }{
			{http.MethodPost, "/api/v1/era5/requests"},
			{http.MethodGet, "/api/v1/era5/requests/request-1"},
			{http.MethodGet, "/api/v1/era5/requests/request-1/result"},
		} {
			r := httptest.NewRequest(endpoint.method, endpoint.path, strings.NewReader(body))
			if key != "" {
				r.Header.Set("Authorization", "Bearer "+key)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			want := http.StatusForbidden
			if key == "" {
				want = http.StatusUnauthorized
			}
			if w.Code != want {
				t.Fatalf("key reached %s: status=%d", endpoint.path, w.Code)
			}
		}
	}
	if calls.Load() != 2 {
		t.Fatal("nonadmin request reached CDS")
	}
	for _, endpoint := range []struct {
		method, path string
		status       int
	}{
		{http.MethodPost, "/api/v1/era5/requests", http.StatusAccepted},
		{http.MethodGet, "/api/v1/era5/requests/request-1", http.StatusOK},
		{http.MethodGet, "/api/v1/era5/requests/request-1/result", http.StatusOK},
	} {
		r := httptest.NewRequest(endpoint.method, endpoint.path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+adminKey)
		r.AddCookie(&http.Cookie{Name: accessSessionCookie, Value: session})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != endpoint.status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("admin CLI %s: status=%d body=%s", endpoint.path, w.Code, w.Body.String())
		}
	}
	if calls.Load() != 5 {
		t.Fatalf("expected the second submit to reuse the public schema before two polls: calls=%d", calls.Load())
	}
	cross := httptest.NewRequest(http.MethodPost, "/api/v1/era5/requests", strings.NewReader(body))
	cross.Header.Set("Authorization", "Bearer "+adminKey)
	cross.Header.Set("Origin", "https://other.example")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, cross)
	if w.Code != http.StatusForbidden || calls.Load() != 5 {
		t.Fatal("cross-origin CLI submission reached CDS")
	}
	for _, path := range []string{"/api/v1/me/api-keys", "/api/v1/access/pools", "/api/v1/era5/requests/request-1/extra"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer "+adminKey)
		r.AddCookie(&http.Cookie{Name: accessSessionCookie, Value: session})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("admin CLI reached %s status=%d", path, w.Code)
		}
	}
}

func TestERA5CatalogueDaysDoNotQueueIndexWork(t *testing.T) {
	store, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	product := model.Product{ProductKey: "era5:reanalysis-era5-single-levels", SourceID: "era5", Metadata: map[string]string{"availability_mode": "on-demand"}}
	if err := store.UpsertProducts(t.Context(), "era5", []model.Product{product}); err != nil {
		t.Fatal(err)
	}
	handler := New(provider.NewRegistry(copernicus.New(copernicus.ERA5, nil)), store)
	for _, endpoint := range []struct{ method, url string }{
		{http.MethodGet, "/api/day?product=" + product.ProductKey + "&day=2025-01-01"},
		{http.MethodPost, "/api/index?product=" + product.ProductKey + "&start=2025-01-01&end=2025-01-02"},
		{http.MethodGet, "/api/v1/search?source=era5&collection=" + product.ProductKey + "&start=2025-01-01&end=2025-01-02"},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(endpoint.method, endpoint.url, nil))
		if w.Code != http.StatusConflict {
			t.Fatalf("endpoint %s: status=%d body=%s", endpoint.url, w.Code, w.Body.String())
		}
	}
	batch, err := store.ClaimBatch(t.Context(), 7)
	if err != nil || len(batch.Days) != 0 {
		t.Fatalf("implicit CDS index work: %#v err=%v", batch, err)
	}
}

func TestERA5ColdCalendarGroupSummaries(t *testing.T) {
	dir := t.TempDir()
	runtime := &era5daily.Runtime{Root: dir}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	runtime.StartCalendarIndex(ctx, filepath.Join(dir, "index.json"))
	s := &Server{central: &central.Service{DailyArchive: runtime}}
	for _, group := range []string{"all", "single", "pressure"} {
		w := httptest.NewRecorder()
		s.era5DailyInventory(w, httptest.NewRequest(http.MethodGet, "/api/v1/era5/daily?view=summary&group="+group, nil))
		var summary era5daily.CalendarSummary
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &summary) != nil || !summary.Building || summary.Days == nil {
			t.Fatalf("%s: %s", group, w.Body.String())
		}
	}
}

func TestERA5CalendarLiveGEE(t *testing.T) {
	store, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()
	start := time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 1)
	inputs := map[string]json.RawMessage{era5daily.Mode: json.RawMessage("true"), "variable": json.RawMessage(`["specific_humidity"]`), "pressure_level": json.RawMessage(`["850"]`)}
	collection := era5daily.PressureCollection
	if _, err := store.EnqueueERA5Order(ctx, collection, start, end, inputs); err != nil {
		t.Fatal(err)
	}
	order, ok, err := store.ClaimERA5DailyRequest(ctx, collection)
	if err != nil || !ok {
		t.Fatal(err)
	}
	ok, err = store.ReserveERA5Batch(ctx, order, state.OnDemandPart{Start: start, End: end, Stage: "gee_pending", Submission: copernicus.Submission{Inputs: inputs}})
	if err != nil || !ok {
		t.Fatal(err)
	}
	part, ok, err := store.ClaimERA5Batch(ctx, "gee")
	if err != nil || !ok {
		t.Fatal(err)
	}
	runtime := &era5daily.Runtime{}
	s := &Server{store: store, central: &central.Service{DailyArchive: runtime}}
	r := httptest.NewRequest(http.MethodGet, "/api/v1/era5/daily", nil)
	check := func(want string) {
		t.Helper()
		items := s.era5CalendarActivity(r, era5daily.Variables, 2024, 2)
		if want == "" && len(items) == 0 {
			return
		}
		rows := items["2024-02-29"]
		if len(items) != 1 || len(rows) != 1 || rows[0].Variable != "specific_humidity" || rows[0].Status != want || len(rows[0].Levels) != 1 || rows[0].Levels[0] != "850" {
			t.Fatalf("want %q: %+v", want, items)
		}
	}
	check("")
	progress, finish := runtime.StartGEE(order.ID, part.ID, era5daily.Batch{Start: "2024-02-29", End: "2024-03-01"})
	check("downloading")
	progress.Archive()
	check("processing")
	finish()
	check("")
}

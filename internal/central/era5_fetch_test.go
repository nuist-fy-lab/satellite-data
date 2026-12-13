package central

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/nuist-fy-lab/satellite-data/internal/egress"
	"github.com/nuist-fy-lab/satellite-data/internal/era5daily"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
)

func TestGEERasterClientNegotiatesHTTP1AfterOAuthHTTP2(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Received-Protocol", r.Proto)
		w.WriteHeader(http.StatusNoContent)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()

	oauth := server.Client()
	checkProtocol := func(client *http.Client, protocol string) {
		t.Helper()
		res, err := client.Get(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if received := res.Header.Get("X-Received-Protocol"); received != protocol || res.Proto != protocol {
			t.Fatalf("wanted %s, got client %s and server %s", protocol, res.Proto, received)
		}
	}
	checkProtocol(oauth, "HTTP/2.0")
	raster := geeRasterClient(oauth)
	defer raster.CloseIdleConnections()
	checkProtocol(raster, "HTTP/1.1")
	checkProtocol(oauth, "HTTP/2.0")
}

func TestGEERasterReusesConnectionsAcrossRequests(t *testing.T) {
	var connections atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "response")
	}))
	server.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
		connections.Add(1)
		return ctx
	}
	server.StartTLS()
	t.Cleanup(server.Close)
	t.Setenv("SATELLITE_GEE_PROXIES", "socks5://127.0.0.1:17981")
	service := NewService(nil, server.Client())
	for range 2 {
		client, _, release, err := service.geeRoute(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Get(server.URL)
		if err != nil {
			release()
			t.Fatal(err)
		}
		_, err = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		release()
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := connections.Load(); got != 1 {
		t.Fatalf("expected one reused TLS connection, got %d", got)
	}
}

func TestCDSFetchUsesBoundIdentityAndNeverForwardsProviderToken(t *testing.T) {
	t.Setenv("SATELLITE_CDS_CRM_EGRESS", "1")
	s := testStore(t)
	_, _ = addAccount(t, s, "era5", "cds", Secret{Token: "fixture-cds-token"})
	assetRequests := 0
	host := "object-store.os-api.cci2.ecmwf.int"
	service := NewService(s)
	service.ConfigureDownloadEgress(&egress.Config{Routes: []egress.Route{
		{ID: "direct", Proxy: "socks5://127.0.0.1:14880", PublicIP: "192.0.2.1"},
		{ID: "east-hpc", Proxy: "socks5://127.0.0.1:17985", PublicIP: "198.51.100.1"},
	}})
	service.clientFactory = func(proxy *url.URL) *http.Client {
		return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Hostname() == "cds.climate.copernicus.eu" {
				if proxy != nil {
					t.Error("CDS control request used the transfer proxy")
				}
				if strings.Contains(r.URL.Path, "/results") {
					if r.Header.Get("PRIVATE-TOKEN") != "fixture-cds-token" {
						t.Error("result lookup lost the bound credential")
					}
					return reply(http.StatusOK, `{"asset":{"value":{"href":"https://`+host+`/cache/result.nc?signature=fixture","file:size":128,"type":"application/x-netcdf"}}}`), nil
				}
				if r.Method == http.MethodPost {
					return reply(http.StatusAccepted, `{"jobID":"job-1","status":"accepted"}`), nil
				}
				return reply(http.StatusOK, `{"id":"reanalysis-era5-single-levels","inputs":{"variable":{}}}`), nil
			}
			assetRequests++
			if proxy == nil || proxy.Port() != "17985" {
				t.Error("CDS asset bypassed the CRM transfer proxy")
			}
			if r.URL.Hostname() != "object-store.os-api.cci2.ecmwf.int" || r.Header.Get("PRIVATE-TOKEN") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				t.Error("provider credential reached asset storage")
			}
			if r.Header.Get("Range") != "bytes=0-3" {
				t.Error("Range not forwarded")
			}
			response := reply(http.StatusPartialContent, "CDF1")
			response.Header.Set("Content-Range", "bytes 0-3/128")
			return response, nil
		})}
	}
	if _, err := service.Submit(t.Context(), copernicus.Submission{CollectionID: "era5:reanalysis-era5-single-levels", Inputs: map[string]json.RawMessage{"variable": json.RawMessage(`["2m_temperature"]`)}}); err != nil {
		t.Fatal(err)
	}
	request := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/v1/fetch", strings.NewReader(`{"source_id":"era5","url":"https://cds.climate.copernicus.eu/api/retrieve/v1/jobs/job-1/download","range":"bytes=0-3"}`))
		w := httptest.NewRecorder()
		service.Gateway().ServeHTTP(w, r)
		return w
	}
	w := request()
	if w.Code != http.StatusPartialContent || w.Body.String() != "CDF1" || assetRequests != 1 {
		t.Fatalf("bound CDS fetch: %d %s", w.Code, w.Body.String())
	}
	host = "127.0.0.1"
	w = request()
	if w.Code != http.StatusBadGateway || assetRequests != 1 || strings.Contains(w.Body.String(), "fixture-cds-token") {
		t.Fatal("unsafe CDS asset host was fetched or exposed")
	}
}

func TestGEERasterUsesSelectedEgressAndCountsAsERA5(t *testing.T) {
	t.Setenv("SATELLITE_GEE_PROXIES", "socks5://127.0.0.1:17981,socks5://127.0.0.1:17982")
	service := NewService(nil)
	service.ConfigureDownloadEgress(&egress.Config{Routes: []egress.Route{
		{ID: "vwan3", Proxy: "socks5://127.0.0.1:14883", PublicIP: "192.0.2.3"},
	}})
	raster := testGEERaster()
	var routePorts []string
	service.clientFactory = func(proxy *url.URL) *http.Client {
		if proxy == nil || (proxy.Port() != "17981" && proxy.Port() != "17982") {
			t.Fatalf("unexpected GEE raster outlet: %v", proxy)
		}
		return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Hostname() != "earthengine.googleapis.com" {
				t.Errorf("unexpected GEE host: %s", r.URL.Hostname())
			}
			routePorts = append(routePorts, proxy.Port())
			status := service.DownloadEgressStatus()[1]
			if status.ActiveTransfers != 1 || status.ActiveBySrc["era5"] != 1 || status.ActiveBySrc["gee"] != 0 {
				t.Errorf("GEE connection absent from ERA5 outlet: %+v", status)
			}
			if proxy.Port() == "17981" {
				return reply(http.StatusBadGateway, "proxy failure"), nil
			}
			return reply(http.StatusOK, raster), nil
		})}
	}
	runtime := &era5daily.Runtime{FailureLog: filepath.Join(t.TempDir(), "failure.jsonl")}
	batch := era5daily.Batch{Start: "2024-01-01", Variable: era5daily.Variables[0], Hours: []int{0}, Levels: []int{0}}
	progress, complete := runtime.StartGEE(1, 2, batch)
	defer complete()
	if err := service.fetchERA5Hour(t.Context(), "fixture-project", &oauth2.Token{AccessToken: "fixture"},
		time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), batch, t.TempDir(), progress); err != nil {
		t.Fatal(err)
	}
	if len(routePorts) != 2 || routePorts[0] != "17981" || routePorts[1] != "17982" {
		t.Fatalf("raster did not retry through a healthy proxy: %v", routePorts)
	}
	raw, err := os.ReadFile(runtime.FailureLog)
	if err != nil {
		t.Fatal(err)
	}
	for _, sensitive := range []string{"fixture", "proxy failure", "earthengine.googleapis.com", "192.0.2.3"} {
		if strings.Contains(string(raw), sensitive) {
			t.Fatal("sensitive request detail in journal")
		}
	}
	var failed, recovered era5daily.GEEFailure
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	if decoder.Decode(&failed) != nil || decoder.Decode(&recovered) != nil || failed.Status != 502 || failed.Route != "gee-proxy-17981" || failed.Outcome != "retry" || failed.Attempt != 1 || recovered.Attempt != 2 || recovered.Outcome != "recovered" || recovered.Route != "gee-proxy-17982" {
		t.Fatalf("incorrect failure history: %+v %+v", failed, recovered)
	}
	status := service.DownloadEgressStatus()[1]
	if status.ActiveTransfers != 0 || status.ActiveBySrc["era5"] != 0 || runtime.GEEActivity()[0].Bytes != int64(len(raster)) {
		t.Fatalf("GEE transfer not metered or released: %+v", status)
	}
}

func TestGEEFailureReasonsRedactBody(t *testing.T) {
	for _, tc := range []struct {
		status        int
		message, want string
	}{
		{400, "Image.select: Band pattern 'private' did not match any bands", "band_mismatch"},
		{400, "Image.load: asset private not found", "image_missing_or_inaccessible"},
		{403, "quota exceeded for private", "resource_exhausted"},
		{429, "private", "rate_limited"},
		{400, "private", "http_error"},
	} {
		res := reply(tc.status, `{"error":{"message":"`+tc.message+`"}}`)
		err := geeResponseError(res)
		res.Body.Close()
		if got := geeFailureReason(t.Context(), err, tc.status, "gee-proxy-17981"); got != tc.want || strings.Contains(err.Error(), "private") {
			t.Fatalf("got %s: %v", got, err)
		}
	}
}

func TestGEERequiresExplicitProxy(t *testing.T) {
	t.Setenv("SATELLITE_GEE_PROXIES", "")
	t.Setenv("SATELLITE_GEE_PROXY", "")
	service := NewService(nil)
	service.ConfigureDownloadEgress(&egress.Config{Routes: []egress.Route{{ID: "vwan3", Proxy: "socks5://127.0.0.1:14883"}}})
	for _, raster := range []bool{false, true} {
		if _, _, _, err := service.geeRoute(t.Context(), raster); err == nil {
			t.Fatal("GEE used the generic pool without a configured proxy")
		}
	}
}

func TestCDSRelayCapacityAndTransportReuse(t *testing.T) {
	t.Setenv("SATELLITE_CDS_CRM_EGRESS", "1")
	t.Setenv("SATELLITE_USE_ENV_PROXY", "0")
	s := NewService(nil)
	cfg := &egress.Config{Routes: []egress.Route{{ID: "east-hpc", Proxy: "http://127.0.0.1:17980", PublicIP: "192.0.2.1"}}}
	s.ConfigureDownloadEgress(cfg)
	pool := s.fetchEgress("era5")
	if pool == s.egress || cfg.Limit("era5") != 2 {
		t.Fatal("CRM capacity leaked into shared routes")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	for range 8 {
		route, release, err := pool.Acquire(ctx, "era5")
		if err != nil || route.ID != "east-hpc" {
			t.Fatal(route.ID, err)
		}
		defer release()
	}
	cancel()
	if _, release, err := pool.Acquire(ctx, "era5"); err == nil {
		release()
		t.Fatal("unbounded CRM connections")
	}
	var connections atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 1 {
			t.Error("multiplexed transfer")
		}
		_, _ = io.WriteString(w, "ok")
	}))
	server.EnableHTTP2 = true
	server.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context { connections.Add(1); return ctx }
	server.StartTLS()
	defer server.Close()
	tr := s.cdsTransport("account-route", nil)
	tr.TLSClientConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	defer tr.CloseIdleConnections()
	for range 2 {
		client := http.Client{Transport: s.cdsTransport("account-route", nil)}
		res, err := client.Get(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	if connections.Load() != 1 || tr == s.cdsTransport("other-account", nil) {
		t.Fatal("transport reuse or isolation failed")
	}
}

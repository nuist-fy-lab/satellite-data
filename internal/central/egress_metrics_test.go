package central

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDownloadProxyEgressStatusUsesPrivateCollectorSnapshot(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "sat-proxy-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	path := filepath.Join(root, "metrics.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := make(chan *ProxyEgressStatus, 1)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/snapshot" {
			http.NotFound(w, r)
			return
		}
		next := <-snapshot
		if next == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(next)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	svc := &Service{}
	if got := svc.DownloadProxyEgressStatus(); got != nil {
		t.Fatal("unconfigured collector should have no data")
	}
	svc.ConfigureProxyEgressMetrics(path)
	recent := ProxyEgressStatus{SampledAt: time.Now(), Nodes: []ProxyEgress{{Protocol: "vless", Active: 3}, {Protocol: "hysteria2", Active: 1}},
		Paths: []ProxyWAN{{ProxyEgress: ProxyEgress{Protocol: "hysteria2", Active: 1}, WAN: "vwan7", Healthy: true, Slots: 2}}}
	snapshot <- &recent
	svc.refreshProxyEgressStatus(t.Context())
	if got := svc.DownloadProxyEgressStatus(); got == nil || len(got.Nodes) != 2 || got.Nodes[0].Active != 3 ||
		len(got.Paths) != 1 || got.Paths[0].WAN != "vwan7" || got.Paths[0].Slots != 2 {
		t.Fatalf("unexpected collector response: %+v", got)
	}
	recent.Paths[0].Slots = 7
	snapshot <- &recent
	svc.refreshProxyEgressStatus(t.Context())
	if got := svc.DownloadProxyEgressStatus(); got == nil || len(got.Paths) != 0 {
		t.Fatal("invalid WAN metrics should be dropped without losing protocol totals")
	}
	snapshot <- nil
	svc.refreshProxyEgressStatus(t.Context())
	if got := svc.DownloadProxyEgressStatus(); got == nil || !got.SampledAt.Equal(recent.SampledAt) {
		t.Fatal("collector failure discarded the last fresh snapshot")
	}
	stale := recent
	stale.SampledAt = recent.SampledAt.Add(-time.Minute)
	svc.proxySnapshot.Store(&stale)
	if got := svc.DownloadProxyEgressStatus(); got != nil {
		t.Fatal("stale metrics were accepted")
	}
}

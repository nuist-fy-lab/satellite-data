package egress

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestSlowRouteDoesNotFillWhenFasterRouteIsFull(t *testing.T) {
	p, now := newTimedPool(&Config{Routes: []Route{
		{ID: "fast", PublicIP: "192.0.2.1"},
		{ID: "slow", PublicIP: "192.0.2.2"},
	}, PerIPLimits: map[string]int{"modis": 2}}, time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC))
	for id, speed := range map[string]float64{"fast": 500000, "slow": 40000} {
		m := p.metricLocked("modis", id)
		m.hasSample, m.emaBps, m.lastObserved = true, speed, *now
	}
	take := func(want string) func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		route, release, err := p.Acquire(ctx, "modis")
		if err != nil || route.ID != want {
			t.Fatalf("got %q, want %q, err=%v", route.ID, want, err)
		}
		return release
	}
	first, second := take("fast"), take("fast")
	defer second()
	slow := take("slow")
	defer slow()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	if route, release, err := p.Acquire(ctx, "modis"); err == nil {
		release()
		t.Fatalf("assigned another route while fast is full and slow has its one slot: %s", route.ID)
	}
	if !p.Snapshot()[1].SlowBySource["modis"] {
		t.Fatal("expected slow-route status for MODIS")
	}
	first()
	take("fast")()
	// A cooled fast route is excluded from the comparison, so the remaining
	// working route can temporarily run at its configured limit.
	p.MarkNetworkFailure("modis", "fast")
	take("slow")()
	if p.Snapshot()[1].SlowBySource["modis"] {
		t.Fatal("slow-route limit persisted after the fast route cooled down")
	}
}

func writeFixture(t *testing.T, cfg Config) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "egress.json")
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadCountsPublicIPsAndRejectsUnsafeProxies(t *testing.T) {
	cfg := Config{Routes: []Route{
		{ID: "vwan1", Proxy: "socks5://127.0.0.1:13881", PublicIP: "58.212.61.218"},
		{ID: "vwan2", Proxy: "socks5://127.0.0.1:13882", PublicIP: "58.212.61.218"},
		{ID: "vwan3", Proxy: "socks5://127.0.0.1:13883", PublicIP: "58.212.60.213"},
	}}
	loaded, err := Load(writeFixture(t, cfg))
	if err != nil || loaded.UniquePublicIPs() != 2 {
		t.Fatalf("loaded=%+v err=%v", loaded, err)
	}
	for _, proxy := range []string{
		"socks5://8.8.8.8:1080", "socks5://user:pass@127.0.0.1:13881", "http://127.0.0.1:13881", "socks5://127.0.0.1:0", "socks5://127.0.0.1:65536",
	} {
		bad := cfg
		bad.Routes = append([]Route(nil), cfg.Routes...)
		bad.Routes[0].Proxy = proxy
		if _, err := Load(writeFixture(t, bad)); err == nil {
			t.Errorf("accepted unsafe proxy %q", proxy)
		}
	}
}

func TestSharedPublicIPUsesOneSourceQuota(t *testing.T) {
	cfg := &Config{Routes: []Route{
		{ID: "a", Proxy: "socks5://127.0.0.1:13881", PublicIP: "58.212.61.218"},
		{ID: "b", Proxy: "socks5://127.0.0.1:13882", PublicIP: "58.212.61.218"},
		{ID: "c", Proxy: "socks5://127.0.0.1:13883", PublicIP: "58.212.60.213"},
	}, PerIPLimits: map[string]int{"modis": 1}}
	p := NewPool(cfg)
	first, releaseFirst, err := p.Acquire(context.Background(), "modis")
	if err != nil || first.ID != "a" {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	second, releaseSecond, err := p.Acquire(context.Background(), "modis")
	if err != nil || second.ID != "c" {
		t.Fatalf("second=%+v err=%v", second, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 230*time.Millisecond)
	defer cancel()
	if _, release, err := p.Acquire(ctx, "modis"); err == nil {
		release()
		t.Fatal("duplicate public IP bypassed quota")
	}
	releaseFirst()
	third, releaseThird, err := p.Acquire(context.Background(), "modis")
	if err != nil || third.PublicIP != first.PublicIP {
		t.Fatalf("third=%+v err=%v", third, err)
	}
	releaseSecond()
	releaseThird()
	for _, item := range p.Snapshot() {
		if item.ActiveBySrc["modis"] != 0 {
			t.Fatalf("quota leaked: %+v", item)
		}
	}
}

func TestNetworkFailureCoolsOnlyOneRoute(t *testing.T) {
	p := NewPool(&Config{Routes: []Route{
		{ID: "one", Proxy: "socks5://127.0.0.1:13881", PublicIP: "58.212.61.218"},
		{ID: "two", Proxy: "socks5://127.0.0.1:13882", PublicIP: "58.212.60.213"},
	}})
	p.MarkNetworkFailure("goes", "one")
	r, release, err := p.Acquire(context.Background(), "goes")
	if err != nil || r.ID != "two" {
		t.Fatalf("route=%+v err=%v", r, err)
	}
	release()
}

func newTimedPool(cfg *Config, start time.Time) (*Pool, *time.Time) {
	p := NewPool(cfg)
	clock := start
	p.now = func() time.Time { return clock }
	return p, &clock
}

func TestAcquirePrefersFasterRoutesForSource(t *testing.T) {
	start := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	p, clock := newTimedPool(&Config{
		Routes: []Route{
			{ID: "fast", Proxy: "socks5://127.0.0.1:13880", PublicIP: "198.51.100.1"},
			{ID: "slow", Proxy: "socks5://127.0.0.1:13881", PublicIP: "198.51.100.2"},
		},
		PerIPLimits: map[string]int{"goes": 2, "modis": 2},
	}, start)

	r1, rel1, err := p.Acquire(context.Background(), "goes")
	if err != nil || r1.ID != "fast" {
		t.Fatalf("expected unmeasured fast first, got %+v err=%v", r1, err)
	}
	*clock = clock.Add(2 * time.Second)
	p.RecordSourceBytes("goes", "fast", 2*(500<<10))
	rel1()

	r2, rel2, err := p.Acquire(context.Background(), "goes")
	if err != nil || r2.ID != "slow" {
		t.Fatalf("expected unmeasured slow second, got %+v err=%v", r2, err)
	}
	*clock = clock.Add(2 * time.Second)
	p.RecordSourceBytes("goes", "slow", 2*(40<<10))
	rel2()

	// Both fast transfers should prefer "fast" up to its per-IP limit (2) before spilling to "slow".
	g1, gRel1, err := p.Acquire(context.Background(), "goes")
	if err != nil || g1.ID != "fast" {
		t.Fatalf("goes pick 1=%+v err=%v", g1, err)
	}
	g2, gRel2, err := p.Acquire(context.Background(), "goes")
	if err != nil || g2.ID != "fast" {
		t.Fatalf("goes pick 2=%+v err=%v", g2, err)
	}
	g3, gRel3, err := p.Acquire(context.Background(), "goes")
	if err != nil || g3.ID != "slow" {
		t.Fatalf("goes pick 3 (spill)=%+v err=%v", g3, err)
	}
	gRel1()
	gRel2()
	gRel3()

	// Source isolation: slow "slow" for goes must not affect modis when modis measures "slow" as faster.
	m1, mRel1, err := p.Acquire(context.Background(), "modis")
	if err != nil || m1.ID != "fast" {
		t.Fatalf("modis explore 1=%+v err=%v", m1, err)
	}
	*clock = clock.Add(2 * time.Second)
	p.RecordSourceBytes("modis", "fast", 2*(30<<10))
	mRel1()

	m2, mRel2, err := p.Acquire(context.Background(), "modis")
	if err != nil || m2.ID != "slow" {
		t.Fatalf("modis explore 2=%+v err=%v", m2, err)
	}
	*clock = clock.Add(2 * time.Second)
	p.RecordSourceBytes("modis", "slow", 2*(400<<10))
	mRel2()

	mPick, mPickRel, err := p.Acquire(context.Background(), "modis")
	if err != nil || mPick.ID != "slow" {
		t.Fatalf("modis should prefer slow route (faster for modis), got %+v err=%v", mPick, err)
	}
	mPickRel()

	gPick, gPickRel, err := p.Acquire(context.Background(), "goes")
	if err != nil || gPick.ID != "fast" {
		t.Fatalf("goes should still prefer fast route, got %+v err=%v", gPick, err)
	}
	gPickRel()
}

func TestAcquireProbesStaleSlowRouteAndPromotesRecovery(t *testing.T) {
	start := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	p, clock := newTimedPool(&Config{
		Routes: []Route{
			{ID: "fast", Proxy: "socks5://127.0.0.1:13880", PublicIP: "198.51.100.1"},
			{ID: "slow1", Proxy: "socks5://127.0.0.1:13881", PublicIP: "198.51.100.2"},
			{ID: "slow2", Proxy: "socks5://127.0.0.1:13882", PublicIP: "198.51.100.3"},
		},
		PerIPLimits: map[string]int{"goes": 2},
	}, start)

	for _, sample := range []struct {
		wantID string
		kbps   int
	}{
		{"fast", 500},
		{"slow1", 40},
		{"slow2", 40},
	} {
		r, rel, err := p.Acquire(context.Background(), "goes")
		if err != nil || r.ID != sample.wantID {
			t.Fatalf("initial explore got %+v want %s err=%v", r, sample.wantID, err)
		}
		*clock = clock.Add(2 * time.Second)
		p.RecordSourceBytes("goes", sample.wantID, 2*(sample.kbps<<10))
		rel()
	}

	// Keep fast fresh at +1m so only slow1 and slow2 become stale (>= 2m).
	*clock = start.Add(1 * time.Minute)
	keepFresh, keepFreshRel, err := p.Acquire(context.Background(), "goes")
	if err != nil || keepFresh.ID != "fast" {
		t.Fatalf("expected fast before staleness, got %+v err=%v", keepFresh, err)
	}
	*clock = clock.Add(2 * time.Second)
	p.RecordSourceBytes("goes", "fast", 2*(500<<10))
	keepFreshRel()

	// After sourceRouteProbeInterval (2m), the oldest idle stale route (slow1) is probed once.
	*clock = start.Add(2*time.Minute + 10*time.Second)
	probe, probeRel, err := p.Acquire(context.Background(), "goes")
	if err != nil || probe.ID != "slow1" {
		t.Fatalf("expected stale probe of slow1, got %+v err=%v", probe, err)
	}

	// During sourceProbeCooldown (15s), slow2 is not probed; fast route is selected instead.
	*clock = start.Add(2*time.Minute + 15*time.Second)
	duringCooldown, duringRel, err := p.Acquire(context.Background(), "goes")
	if err != nil || duringCooldown.ID != "fast" {
		t.Fatalf("expected fast during probe cooldown, got %+v err=%v", duringCooldown, err)
	}
	duringRel()

	// Simulate slow1 recovering to high throughput (~2500 KiB/s -> EMA exceeds fast's 500 KiB/s).
	*clock = start.Add(2*time.Minute + 20*time.Second)
	p.RecordSourceBytes("goes", "slow1", 10*(2500<<10))
	probeRel()

	// Within probe cooldown so slow2 isn't probed; recovered slow1 now outranks fast.
	*clock = start.Add(2*time.Minute + 21*time.Second)
	promoted, promotedRel, err := p.Acquire(context.Background(), "goes")
	if err != nil || promoted.ID != "slow1" {
		t.Fatalf("expected recovered slow1 to outrank fast, got %+v err=%v", promoted, err)
	}
	promotedRel()
}

func TestAcquireDecaysStalledActiveRoute(t *testing.T) {
	start := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	p, clock := newTimedPool(&Config{
		Routes: []Route{
			{ID: "routeA", Proxy: "socks5://127.0.0.1:13880", PublicIP: "198.51.100.1"},
			{ID: "routeB", Proxy: "socks5://127.0.0.1:13881", PublicIP: "198.51.100.2"},
		},
		PerIPLimits: map[string]int{"goes": 4},
	}, start)

	rA, relA, err := p.Acquire(context.Background(), "goes")
	if err != nil || rA.ID != "routeA" {
		t.Fatalf("init routeA=%+v err=%v", rA, err)
	}
	*clock = clock.Add(2 * time.Second)
	p.RecordSourceBytes("goes", "routeA", 2*(500<<10))
	relA()

	rB, relB, err := p.Acquire(context.Background(), "goes")
	if err != nil || rB.ID != "routeB" {
		t.Fatalf("init routeB=%+v err=%v", rB, err)
	}
	*clock = clock.Add(2 * time.Second)
	p.RecordSourceBytes("goes", "routeB", 2*(400<<10))
	relB()

	// Acquire routeA and stall with 0 bytes transferred for 40s.
	*clock = clock.Add(1 * time.Second)
	stalled, stalledRel, err := p.Acquire(context.Background(), "goes")
	if err != nil || stalled.ID != "routeA" {
		t.Fatalf("expected routeA before stall, got %+v err=%v", stalled, err)
	}
	*clock = clock.Add(40 * time.Second)

	next, nextRel, err := p.Acquire(context.Background(), "goes")
	if err != nil || next.ID != "routeB" {
		t.Fatalf("expected stalled routeA to decay below routeB, got %+v err=%v", next, err)
	}
	nextRel()
	stalledRel()
}

func TestMODISBackupProbesAndSwitchesUsingActualThroughput(t *testing.T) {
	logs := captureEgressLogs(t)
	p, now := newTimedPool(&Config{
		Routes: []Route{
			{ID: "direct", PublicIP: "198.51.100.1"},
			{ID: "backup", PublicIP: "198.51.100.2", Backup: true, Sources: []string{"modis"}},
		},
		PerIPLimits: map[string]int{"modis": 3},
	}, time.Date(2026, 11, 24, 1, 0, 0, 0, time.UTC))
	take := func(source, want string) func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		route, release, err := p.Acquire(ctx, source)
		if err != nil || route.ID != want {
			t.Fatalf("acquire %s: got %s, want %s, err=%v", source, route.ID, want, err)
		}
		return release
	}
	sample := func(route string, release func(), n int) {
		*now = now.Add(2 * time.Second)
		p.RecordSourceBytes("modis", route, n)
		release()
	}
	if got := p.cfg.UniquePublicIPs(); got != 1 {
		t.Fatalf("backup increased the worker ceiling: %d", got)
	}
	take("viirs", "direct")()
	sample("direct", take("modis", "direct"), 4<<20)
	sample("backup", take("modis", "backup"), 1<<20)
	take("modis", "direct")()

	if entry := logs.find(t, "download egress selected", "backup_probe"); entry["event_at"] != "2026-11-24T01:00:02Z" ||
		entry["source"] != "modis" || entry["route"] != "backup" || entry["primary_route"] != "direct" || entry["backup"] != true {
		t.Fatalf("incorrect backup probe event: %v", entry)
	}

	// Slow primary samples and an occasional fresh trial make the faster backup eligible.
	*now = now.Add(3 * time.Minute)
	sample("direct", take("modis", "direct"), 32<<10)
	sample("backup", take("modis", "backup"), 16<<20)
	sample("backup", take("modis", "backup"), 16<<20)
	take("viirs", "direct")()
	entry := logs.find(t, "download egress selected", "backup_faster")
	backupSpeed, backupMeasured := entry["estimated_mbps_per_connection"].(float64)
	primarySpeed, primaryMeasured := entry["primary_estimated_mbps_per_connection"].(float64)
	if !backupMeasured || !primaryMeasured || backupSpeed <= primarySpeed*backupMinSpeedRatio || entry["ip_concurrency_limit"] != float64(3) {
		t.Fatalf("incorrect speed comparison: %v", entry)
	}
	if bytes.Contains(logs.Bytes(), []byte("198.51.100.")) {
		t.Fatal("route logs exposed a public IP")
	}

	// The primary is still re-probed and wins again when it recovers.
	*now = now.Add(3 * time.Minute)
	sample("direct", take("modis", "direct"), 256<<20)
	sample("backup", take("modis", "backup"), 1<<20)
	take("modis", "direct")()
}

func TestFailedBackupProbeDoesNotCaptureFollowingTransfers(t *testing.T) {
	logs := captureEgressLogs(t)
	p, now := newTimedPool(&Config{Routes: []Route{
		{ID: "direct", PublicIP: "198.51.100.1"},
		{ID: "backup", PublicIP: "198.51.100.2", Backup: true, Sources: []string{"modis"}},
	}}, time.Date(2026, 11, 24, 1, 0, 0, 0, time.UTC))
	r, release, err := p.Acquire(t.Context(), "modis")
	if err != nil || r.ID != "direct" {
		t.Fatalf("first route: %s %v", r.ID, err)
	}
	*now = now.Add(time.Second)
	p.RecordSourceBytes("modis", r.ID, 1024)
	release()
	probe, done, err := p.Acquire(t.Context(), "modis")
	if err != nil || probe.ID != "backup" {
		t.Fatalf("probe route: %s %v", probe.ID, err)
	}
	p.MarkNetworkFailure("modis", probe.ID)
	entry := logs.find(t, "download egress cooldown", "upstream_request_failed")
	if entry["scope"] != "route" || entry["source"] != "modis" || entry["route"] != "backup" ||
		entry["blocked_until"] != now.Add(2*time.Minute).Format(time.RFC3339) {
		t.Fatalf("incorrect route cooldown event: %v", entry)
	}
	done()
	*now = now.Add(time.Minute)
	after, done, err := p.Acquire(t.Context(), "modis")
	if err != nil || after.ID != "direct" {
		t.Fatalf("route after failed probe: %s %v", after.ID, err)
	}
	done()
}

func TestSnapshotUsesActualRouteCountsAndSourceRates(t *testing.T) {
	p, now := newTimedPool(&Config{Routes: []Route{
		{ID: "direct", PublicIP: "198.51.100.1"},
		{ID: "vwan1", PublicIP: "198.51.100.1"},
	}}, time.Date(2026, 11, 24, 1, 0, 0, 0, time.UTC))
	first, done, err := p.Acquire(t.Context(), "modis")
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	second, doneSecond, err := p.Acquire(t.Context(), "modis")
	if err != nil {
		t.Fatal(err)
	}
	defer doneSecond()
	if first.ID == second.ID {
		t.Fatal("expected two measured route identities")
	}
	p.Snapshot()
	*now = now.Add(5 * time.Second)
	p.RecordSourceBytes("modis", first.ID, 625000)
	p.RecordSourceBytes("modis", second.ID, 1250000)
	got := p.Snapshot()
	for i, want := range []float64{1, 2} {
		row := got[i]
		rate := row.RatesBySource["modis"]
		if row.ActiveBySrc["modis"] != 1 || row.ActiveTransfers != 1 {
			t.Fatalf("shared IP duplicated active counts on %s: %+v", row.ID, row)
		}
		if rate.DownloadMbps == nil || rate.SmoothedMbps == nil || *rate.DownloadMbps != want || *rate.SmoothedMbps != want {
			t.Fatalf("unexpected rate on %s: %+v", row.ID, rate)
		}
	}
}

func TestBackupProviderFailureIsIsolated(t *testing.T) {
	logs := captureEgressLogs(t)
	p, now := newTimedPool(&Config{Routes: []Route{
		{ID: "direct", PublicIP: "198.51.100.1"},
		{ID: "backup", PublicIP: "198.51.100.2", Backup: true, Sources: []string{"modis", "viirs"}},
	}}, time.Date(2026, 11, 24, 1, 0, 0, 0, time.UTC))
	take := func(source, want string) func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		route, release, err := p.Acquire(ctx, source)
		if err != nil || route.ID != want {
			t.Fatalf("acquire %s: got %s, want %s, err=%v", source, route.ID, want, err)
		}
		return release
	}
	for _, source := range []string{"modis", "viirs"} {
		release := take(source, "direct")
		*now = now.Add(2 * time.Second)
		p.RecordSourceBytes(source, "direct", 100000)
		release()
	}
	failed := take("modis", "backup")
	p.MarkSourceFailure("modis", "backup", 429)
	entry := logs.find(t, "download egress cooldown", "upstream_http_status")
	if entry["scope"] != "source" || entry["source"] != "modis" || entry["route"] != "backup" ||
		entry["http_status"] != float64(429) || entry["blocked_until"] != now.Add(2*time.Minute).Format(time.RFC3339) {
		t.Fatalf("incorrect source cooldown event: %v", entry)
	}
	failed()
	take("modis", "direct")()
	take("viirs", "backup")()
	s := p.Snapshot()[1]
	if s.Blocked || !s.BlockedBySource["modis"] || s.BlockedBySource["viirs"] {
		t.Fatalf("incorrect backup cooldown: %+v", s)
	}
}

func TestSourceNetworkFailureCoolsOnlyTheFailedSource(t *testing.T) {
	p, now := newTimedPool(&Config{Routes: []Route{
		{ID: "east-hpc", PublicIP: "192.0.2.1"},
		{ID: "direct", PublicIP: "192.0.2.2"},
	}}, time.Date(2026, 11, 24, 1, 0, 0, 0, time.UTC))
	for _, source := range []string{"earthcare", "modis"} {
		m := p.metricLocked(source, "east-hpc")
		m.hasSample, m.emaBps, m.lastObserved = true, 10<<20, *now
	}
	p.MarkSourceNetworkFailure("earthcare", "east-hpc")
	if !p.Snapshot()[0].BlockedBySource["earthcare"] || p.Snapshot()[0].BlockedBySource["modis"] {
		t.Fatalf("network failure was not isolated by source: %+v", p.Snapshot()[0])
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	if route, release, err := p.Acquire(ctx, "earthcare"); err == nil {
		release()
		t.Fatalf("earthcare fell back after East-HPC failure: route=%+v", route)
	}
	route, release, err := p.Acquire(t.Context(), "modis")
	if err != nil || route.ID != "east-hpc" {
		t.Fatalf("healthy source lost East-HPC after another source failed: route=%+v err=%v", route, err)
	}
	release()
}

func TestEarthCAREFailureCooldownIsShort(t *testing.T) {
	p, now := newTimedPool(&Config{Routes: []Route{{ID: "east-hpc", PublicIP: "192.0.2.1"}}}, time.Date(2026, 11, 24, 1, 0, 0, 0, time.UTC))
	p.MarkSourceNetworkFailure("earthcare", "east-hpc")
	metric := p.metricLocked("earthcare", "east-hpc")
	if want := now.Add(5 * time.Second); !metric.blockedUntil.Equal(want) {
		t.Fatalf("EarthCARE network cooldown=%v, want %v", metric.blockedUntil, want)
	}
	p.MarkSourceFailure("earthcare", "east-hpc", 504)
	if want := now.Add(5 * time.Second); !metric.blockedUntil.Equal(want) {
		t.Fatalf("EarthCARE HTTP cooldown=%v, want %v", metric.blockedUntil, want)
	}
}

func TestPrimaryHTTPFailureCoolsOnlyTheFailedSource(t *testing.T) {
	p, _ := newTimedPool(&Config{Routes: []Route{
		{ID: "east-hpc", PublicIP: "192.0.2.1"},
		{ID: "direct", PublicIP: "192.0.2.2"},
	}}, time.Date(2026, 11, 24, 1, 0, 0, 0, time.UTC))
	p.MarkSourceFailure("earthcare", "east-hpc", 504)
	rows := p.Snapshot()
	if !rows[0].BlockedBySource["earthcare"] || rows[0].BlockedBySource["modis"] {
		t.Fatalf("primary HTTP failure was not isolated: %+v", rows[0])
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	if route, release, err := p.Acquire(ctx, "earthcare"); err == nil {
		release()
		t.Fatalf("EarthCARE fell back after 504: route=%+v", route)
	}
}

type egressLogBuffer struct{ bytes.Buffer }

func captureEgressLogs(t *testing.T) *egressLogBuffer {
	t.Helper()
	buffer := &egressLogBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(buffer, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return buffer
}

func (b *egressLogBuffer) find(t *testing.T, message, reason string) map[string]any {
	t.Helper()
	for line := range bytes.Lines(b.Bytes()) {
		var entry map[string]any
		if err := json.Unmarshal(line, &entry); err != nil {
			t.Fatal(err)
		}
		if entry["msg"] == message && entry["reason"] == reason {
			return entry
		}
	}
	t.Fatalf("missing %q (reason %q)", message, reason)
	return nil
}

func TestAdaptiveRelayPreferenceForAllSources(t *testing.T) {
	for _, tc := range []struct {
		name            string
		source          string
		age             time.Duration
		speed           float64
		blocked, shared bool
		want            string
	}{
		{"cold", "modis", 0, -1, false, false, "east-hpc"},
		{"recover before older probe", "viirs", 3 * time.Minute, 1, false, false, "east-hpc"},
		{"EarthCARE warmup", "earthcare", 0, -1, false, false, "east-hpc"},
		{"ERA5 warmup", "era5", 0, -1, false, false, "east-hpc"},
		{"GOES keeps existing routing", "goes", 0, -1, false, false, "direct"},
		{"measured leader", "modis", 0, 20, false, false, "east-hpc"},
		{"slow relay remains preferred for non-GOES", "viirs", 0, 1, false, false, "east-hpc"},
		{"cooldown", "modis", 0, 20, true, false, "direct"},
		{"shared budget", "viirs", 0, 20, false, true, "direct"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			routes := []Route{{ID: "direct", PublicIP: "192.0.2.1"}, {ID: "east-hpc", PublicIP: "192.0.2.2"}, {ID: "other", PublicIP: "192.0.2.3"}}
			if tc.shared {
				routes[2].PublicIP = routes[1].PublicIP
			}
			p, now := newTimedPool(&Config{Routes: routes, PerIPLimits: map[string]int{tc.source: 2}}, time.Now())
			p.active[tc.source] = map[string]int{}
			if tc.shared {
				p.active[tc.source][routes[2].budgetKey(false)] = 2
			}
			if tc.blocked {
				p.blocked["east-hpc"] = now.Add(time.Minute)
			}
			if tc.speed >= 0 {
				for id, speed := range map[string]float64{"direct": 5, "east-hpc": tc.speed, "other": 1} {
					m := p.metricLocked(tc.source, id)
					m.emaBps, m.hasSample, m.lastObserved = speed, true, *now
					if id == "east-hpc" {
						m.lastObserved = now.Add(-tc.age)
					}
					if id == "direct" && (tc.speed > 5 || tc.age > 0) {
						m.lastObserved = now.Add(-5 * time.Minute)
					}
				}
			}
			choice, ok := p.selectRouteLocked(tc.source, 2, *now)
			if !ok || routes[choice.index].ID != tc.want {
				t.Fatalf("got %+v, want %s", choice, tc.want)
			}
		})
	}
}

func TestEastHPCIsSelectedWhenHealthyForEarthCARE(t *testing.T) {
	p, now := newTimedPool(&Config{Routes: []Route{
		{ID: "direct", PublicIP: "192.0.2.1"},
		{ID: "east-hpc", PublicIP: "192.0.2.2"},
	}}, time.Date(2026, 11, 24, 1, 0, 0, 0, time.UTC))
	m := p.metricLocked("earthcare", "east-hpc")
	m.hasSample, m.emaBps, m.lastObserved = true, 5<<20, *now
	route, release, err := p.Acquire(t.Context(), "earthcare")
	if err != nil || route.ID != "east-hpc" {
		t.Fatalf("healthy East-HPC was not selected: route=%+v err=%v", route, err)
	}
	release()
	if !p.Snapshot()[1].PreferredBySrc["earthcare"] {
		t.Fatal("healthy East-HPC was not reported as preferred")
	}
}

func TestLAADSRelayWarmup(t *testing.T) {
	for _, source := range []string{"modis", "viirs"} {
		t.Run(source, func(t *testing.T) {
			p, _ := newTimedPool(&Config{Routes: []Route{{ID: "direct", PublicIP: "192.0.2.1"}, {ID: "east-hpc", PublicIP: "192.0.2.2"}}}, time.Now())
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			for i, want := range []string{"east-hpc", "east-hpc", "east-hpc", "direct"} {
				r, release, err := p.Acquire(ctx, source)
				if err != nil || r.ID != want {
					t.Fatalf("request %d: got %s, %v", i, r.ID, err)
				}
				if i == 0 {
					release()
				} else {
					defer release()
				}
			}
		})
	}
}

func TestReloadConfigUpdatesPerIPLimitWithoutChangingRoutes(t *testing.T) {
	routes := []Route{{ID: "east-hpc", Proxy: "socks5://127.0.0.1:17980", PublicIP: "192.0.2.1"}}
	p := NewPool(&Config{Routes: routes, PerIPLimits: map[string]int{"earthcare": 2}})
	next := &Config{Routes: slices.Clone(routes), PerIPLimits: map[string]int{"earthcare": 4}}
	if err := p.ReloadConfig(next); err != nil {
		t.Fatal(err)
	}
	if got := p.cfg.Limit("earthcare"); got != 4 {
		t.Fatalf("EarthCARE per-IP limit=%d, want 4", got)
	}
	changedRoute := &Config{Routes: []Route{{ID: "other", Proxy: routes[0].Proxy, PublicIP: routes[0].PublicIP}}, PerIPLimits: map[string]int{"earthcare": 4}}
	if err := p.ReloadConfig(changedRoute); err == nil {
		t.Fatal("route topology change should be rejected during hot reload")
	}
}

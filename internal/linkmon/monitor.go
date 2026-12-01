package linkmon

import (
	"context"
	"errors"
	"math"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
	"golang.org/x/net/proxy"
)

type Target struct {
	SourceID string `json:"source_id"`
	Name     string `json:"name"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
}

var defaultTargets = []Target{
	{SourceID: "goes16", Name: "GOES-16", Host: "storage.googleapis.com", Port: 443},
	{SourceID: "goes17", Name: "GOES-17", Host: "storage.googleapis.com", Port: 443},
	{SourceID: "goes18", Name: "GOES-18", Host: "storage.googleapis.com", Port: 443},
	{SourceID: "goes19", Name: "GOES-19", Host: "storage.googleapis.com", Port: 443},
	{SourceID: "himawari8", Name: "Himawari-8", Host: "noaa-himawari8.s3.amazonaws.com", Port: 443},
	{SourceID: "himawari9", Name: "Himawari-9", Host: "noaa-himawari9.s3.amazonaws.com", Port: 443},
	{SourceID: "modis", Name: "MODIS", Host: "ladsweb.modaps.eosdis.nasa.gov", Port: 443},
	{SourceID: "viirs", Name: "VIIRS", Host: "ladsweb.modaps.eosdis.nasa.gov", Port: 443},
	{SourceID: "mtg", Name: "MTG", Host: "api.eumetsat.int", Port: 443},
	{SourceID: "iasi", Name: "IASI / Metop", Host: "api.eumetsat.int", Port: 443},
	{SourceID: "iasi-ng", Name: "IASI-NG / Metop-SG", Host: "api.eumetsat.int", Port: 443},
	{SourceID: "earthcare", Name: "EarthCARE", Host: "catalog.maap.eo.esa.int", Port: 443},
	{SourceID: "calipso", Name: "CALIPSO", Host: "data.asdc.earthdata.nasa.gov", Port: 443},
	{SourceID: "gpm", Name: "GPM", Host: sourceaccess.GESDISCDataHost, Port: 443},
	{SourceID: "sentinel", Name: "Copernicus Sentinel", Host: sourceaccess.CDSEDownloadHost, Port: 443},
	{SourceID: "era5", Name: "ERA5 CDS", Host: "cds.climate.copernicus.eu", Port: 443},
	{SourceID: "cams", Name: "CAMS ADS", Host: "ads.atmosphere.copernicus.eu", Port: 443},
}

func Targets() []Target {
	return append([]Target(nil), defaultTargets...)
}

type Monitor struct {
	store       *state.Store
	interval    time.Duration
	timeout     time.Duration
	attempts    int
	targets     []Target
	proxyDialer proxy.ContextDialer
}

func New(store *state.Store, directProxy string) (*Monitor, error) {
	m := &Monitor{
		store:    store,
		interval: 15 * time.Second,
		timeout:  2500 * time.Millisecond,
		attempts: 4,
		targets:  Targets(),
	}
	if directProxy != "" {
		u, err := url.Parse(directProxy)
		if err != nil {
			return nil, err
		}
		dialer, err := proxy.FromURL(u, &net.Dialer{KeepAlive: -1})
		if err != nil {
			return nil, err
		}
		var ok bool
		m.proxyDialer, ok = dialer.(proxy.ContextDialer)
		if !ok {
			return nil, errors.New("link monitor proxy requires a context-aware dialer")
		}
	}
	return m, nil
}

func (m *Monitor) Run(ctx context.Context) {
	if m == nil || m.store == nil {
		return
	}
	go func() {
		m.probeAll(ctx)
		ticker := time.NewTicker(m.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.probeAll(ctx)
			}
		}
	}()
	go func() {
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				cleanup, cancel := context.WithTimeout(ctx, 30*time.Second)
				_ = m.store.DeleteLinkSamplesBefore(cleanup, time.Now().UTC().Add(-8*24*time.Hour))
				cancel()
			}
		}
	}()
}

func (m *Monitor) probeAll(ctx context.Context) {
	var wg sync.WaitGroup
	groups := map[string][]Target{}
	for _, target := range m.targets {
		key := net.JoinHostPort(target.Host, portString(target.Port))
		groups[key] = append(groups[key], target)
	}
	for _, targets := range groups {
		targets := targets
		wg.Add(1)
		go func() {
			defer wg.Done()
			sample := m.probe(ctx, targets[0])
			for _, target := range targets {
				sample.SourceID = target.SourceID
				_ = m.store.RecordLinkSample(context.WithoutCancel(ctx), sample)
			}
		}()
	}
	wg.Wait()
}

func (m *Monitor) probe(ctx context.Context, target Target) state.LinkSample {
	latencies := make([]float64, 0, m.attempts)
	resolvedIP := ""
	lastError := ""
	address := net.JoinHostPort(target.Host, portString(target.Port))
	dialer := m.proxyDialer
	if dialer == nil {
		dialer = &net.Dialer{KeepAlive: -1}
	}
	for attempt := 0; attempt < m.attempts; attempt++ {
		if ctx.Err() != nil {
			break
		}
		attemptCtx, cancel := context.WithTimeout(ctx, m.timeout)
		started := time.Now()
		conn, err := dialer.DialContext(attemptCtx, "tcp", address)
		elapsed := time.Since(started)
		cancel()
		if err != nil {
			lastError = err.Error()
		} else {
			latencies = append(latencies, float64(elapsed.Microseconds())/1000)
			// The socket peer is the SOCKS listener in proxy mode. The
			// proxy resolves the hostname and does not report the target IP.
			if resolvedIP == "" && m.proxyDialer == nil {
				resolvedIP = remoteIP(conn.RemoteAddr())
			}
			_ = conn.Close()
		}
		if attempt+1 < m.attempts {
			select {
			case <-ctx.Done():
				return sampleFromLatencies(target, latencies, resolvedIP, lastError, m.attempts)
			case <-time.After(75 * time.Millisecond):
			}
		}
	}
	return sampleFromLatencies(target, latencies, resolvedIP, lastError, m.attempts)
}

func sampleFromLatencies(target Target, latencies []float64, resolvedIP, lastError string, attempts int) state.LinkSample {
	successes := len(latencies)
	sample := state.LinkSample{
		SourceID:     target.SourceID,
		SampledAt:    time.Now().UTC(),
		TargetHost:   target.Host,
		ResolvedIP:   resolvedIP,
		LossPct:      100 * float64(attempts-successes) / float64(attempts),
		SuccessCount: successes,
		AttemptCount: attempts,
		LastError:    lastError,
	}
	if successes > 0 {
		value := mean(latencies)
		sample.LatencyMS = &value
	}
	if successes > 1 {
		value := jitter(latencies)
		sample.JitterMS = &value
	}
	return sample
}

func mean(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	var total float64
	for _, value := range values {
		total += value
	}
	return total / float64(len(values))
}

func jitter(values []float64) float64 {
	if len(values) < 2 {
		return 0
	}
	var total float64
	for i := 1; i < len(values); i++ {
		total += math.Abs(values[i] - values[i-1])
	}
	return total / float64(len(values)-1)
}

func remoteIP(addr net.Addr) string {
	if addr == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err == nil {
		return host
	}
	return strings.TrimSpace(addr.String())
}

func portString(port int) string {
	if port <= 0 {
		port = 443
	}
	return strconv.Itoa(port)
}

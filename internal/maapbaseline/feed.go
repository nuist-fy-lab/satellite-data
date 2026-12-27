// Package maapbaseline reads the structured Plotly dataset published by ESA.
// Only data is decoded. The surrounding scripts and HTML are never executed.
package maapbaseline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

const URL = "https://portal.maap.eo.esa.int/ini/EarthCARE/baseline/ec_baselines.html"
const maxBytes = 12 << 20

type Revision struct {
	Code       string `json:"code"`
	Deployment string `json:"deployment"`
	ValidFrom  string `json:"valid_from"`
}

type Period struct {
	Revision
	Processor string `json:"processor"`
	Version   string `json:"version"`
	End       string `json:"end"`
	Available bool   `json:"available"`
}
type Snapshot struct {
	History   map[string][]Period   `json:"history"`
	CheckedAt time.Time             `json:"checked_at"`
	Products  map[string][]Revision `json:"products"`
	Stale     bool                  `json:"stale"`
}
type Feed struct {
	current atomic.Pointer[Snapshot]
	path    string
}

func (f *Feed) Snapshot() *Snapshot { return f.current.Load() }

var productCode = regexp.MustCompile(`^[A-Z0-9_]{10}$`)
var baselineCode = regexp.MustCompile(`^[A-Z]{2}$`)

func chartData(page []byte) (json.RawMessage, error) {
	var traces json.RawMessage
	// The document includes Plotly's own source before the final chart call.
	i := bytes.LastIndex(page, []byte("Plotly.newPlot("))
	if i < 0 {
		return nil, errors.New("missing timeline")
	}
	_, data, ok := bytes.Cut(page[i:], []byte(","))
	if !ok || json.NewDecoder(bytes.NewReader(data)).Decode(&traces) != nil {
		return nil, errors.New("invalid timeline")
	}
	return traces, nil
}

func parse(data []byte, history map[string][]Period) (map[string][]Revision, error) {
	var traces []struct {
		Legend     struct{ Text string } `json:"legendgrouptitle"`
		Base       []string
		X          []int64
		Y          []string
		CustomData [][]string
	}
	if err := json.Unmarshal(data, &traces); err != nil {
		return nil, err
	}
	out := map[string][]Revision{}
	for _, trace := range traces {
		available := trace.Legend.Text == "Available Baselines"
		if !available && trace.Legend.Text != "Unavailable Baselines" {
			continue
		}
		if len(trace.Base) != len(trace.CustomData) || len(trace.X) != len(trace.Base) || len(trace.Y) != len(trace.Base) {
			return nil, errors.New("inconsistent timeline columns")
		}
		for j, row := range trace.CustomData {
			if len(row) < 4 || !baselineCode.MatchString(row[2]) {
				return nil, errors.New("invalid baseline")
			}
			deployed, err := time.Parse("2006-01-02T15:04:05", trace.Base[j])
			if err != nil {
				return nil, errors.New("invalid deployment date")
			}
			valid, err := time.Parse("2006-01-02T15:04:05", row[3])
			if err != nil {
				return nil, errors.New("invalid validity date")
			}
			rev := Revision{row[2], deployed.Format(time.DateOnly), valid.Format(time.DateOnly)}
			if trace.X[j] <= 0 || trace.X[j] > 100*365*86400000 {
				return nil, errors.New("invalid timeline duration")
			}
			end := deployed.Add(time.Duration(trace.X[j]) * time.Millisecond).Format(time.DateOnly)
			for _, raw := range strings.Split(row[0], ";") {
				k := strings.TrimSpace(raw)
				if !productCode.MatchString(k) {
					return nil, errors.New("invalid product")
				}
				if _, ok := out[k]; !ok {
					out[k] = []Revision{}
				}
				history[k] = append(history[k], Period{rev, trace.Y[j], row[1], end, available})
				if available {
					out[k] = append(out[k], rev)
				}
			}
		}
	}
	for k, revs := range out {
		slices.SortFunc(revs, func(a, b Revision) int {
			if a.Deployment != b.Deployment {
				return strings.Compare(a.Deployment, b.Deployment)
			}
			return strings.Compare(a.Code, b.Code)
		})
		// Some processors can be deployed more than once under the same code.
		latest := make([]Revision, 0, len(revs))
		for i := len(revs) - 1; i >= 0; i-- {
			if !slices.ContainsFunc(latest, func(r Revision) bool { return r.Code == revs[i].Code }) {
				latest = append(latest, revs[i])
			}
		}
		slices.Reverse(latest)
		out[k] = latest
	}
	return out, nil
}

type validator struct{ etag, modified string }

func (f *Feed) refresh(ctx context.Context, client *http.Client, v *validator) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, URL, nil)
	if err != nil {
		return err
	}
	if v.etag != "" {
		req.Header.Set("If-None-Match", v.etag)
	}
	if v.modified != "" {
		req.Header.Set("If-Modified-Since", v.modified)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	old := f.Snapshot()
	if resp.StatusCode == http.StatusNotModified && old != nil {
		f.current.Store(&Snapshot{CheckedAt: time.Now().UTC(), Products: old.Products, History: old.History})
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("timeline HTTP %d", resp.StatusCode)
	}
	page, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return err
	}
	if len(page) > maxBytes {
		return errors.New("oversized timeline")
	}
	data, err := chartData(page)
	if err != nil {
		return err
	}
	if err := f.publish(data, time.Now().UTC(), false); err != nil {
		return err
	}
	*v = validator{resp.Header.Get("ETag"), resp.Header.Get("Last-Modified")}
	return nil
}

func (f *Feed) publish(data []byte, at time.Time, restored bool) error {
	old := f.Snapshot()
	history := map[string][]Period{}
	products, err := parse(data, history)
	if err != nil {
		return err
	}
	// Never publish a different chart or a truncated response over the last good feed.
	if len(products) < 30 {
		return errors.New("incomplete MAAP timeline")
	}
	previous := fallback
	if old != nil {
		previous = old.Products
	}
	for key := range previous {
		if _, ok := products[key]; !ok {
			return errors.New("missing MAAP product")
		}
	}
	if !restored && f.path != "" {
		if err := saveChart(f.path, data); err != nil {
			return err
		}
	}
	if !restored && (old == nil || old.Stale) {
		slog.Info("MAAP baseline timeline synchronized", "products", len(products))
	}
	f.current.Store(&Snapshot{CheckedAt: at, Products: products, History: history, Stale: restored})
	return nil
}

// Start synchronizes over the route of the given EarthCARE client. Nil uses
// the process default.
func (f *Feed) Start(ctx context.Context, path string, route *http.Client) {
	f.restore(path)
	f.path = path
	go f.run(ctx, feedClient(route))
}

func feedClient(route *http.Client) *http.Client {
	client := &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if route != nil {
		client.Transport = route.Transport
	}
	return client
}

func (f *Feed) run(ctx context.Context, client *http.Client) {
	var v validator
	for {
		var delay time.Duration
		if err := f.refresh(ctx, client, &v); err != nil && ctx.Err() == nil {
			if old := f.Snapshot(); old != nil && !old.Stale {
				copy := *old
				copy.Stale = true
				f.current.Store(&copy)
			}
			slog.Warn("MAAP timeline refresh failed; retaining previous selection")
			delay = 30 * time.Minute
		}
		if delay == 0 {
			delay = untilSync(time.Now())
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

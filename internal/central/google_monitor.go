package central

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

type GoogleServiceSample struct {
	ServiceID  string    `json:"service_id"`
	State      string    `json:"state"`
	CheckedAt  time.Time `json:"checked_at"`
	LatencyMS  int64     `json:"latency_ms"`
	HTTPStatus int       `json:"http_status,omitempty"`
}

type googleServiceProbe struct {
	id, endpoint, method, form string
	status                     int
	acceptError                func(json.RawMessage) bool
}

var googleServiceProbes = [...]googleServiceProbe{
	{
		id: "google-oauth", endpoint: googleTokenURL, method: http.MethodPost,
		form: "grant_type=urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Ajwt-bearer", status: http.StatusBadRequest,
		acceptError: func(raw json.RawMessage) bool {
			var code string
			return json.Unmarshal(raw, &code) == nil && (code == "invalid_request" || code == "invalid_grant")
		},
	},
	{
		id: "earth-engine", method: http.MethodGet,
		endpoint: earthEngineURL + "/v1/projects/earthengine-public/assets/ECMWF/ERA5_LAND/HOURLY",
		status:   http.StatusUnauthorized,
		acceptError: func(raw json.RawMessage) bool {
			var reply struct {
				Status string `json:"status"`
			}
			return json.Unmarshal(raw, &reply) == nil && reply.Status == "UNAUTHENTICATED"
		},
	},
}

func (s *Service) GoogleServiceSamples() []GoogleServiceSample {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.googleSamples)
}

// RunGoogleServiceMonitor measures service reachability on the GEE route.
// The requests deliberately omit credentials and validate Google's response.
func (s *Service) RunGoogleServiceMonitor(ctx context.Context) {
	s.geeOnce.Do(s.configureGEE)
	if s.geeConfigErr != nil {
		slog.Warn("configure Google service monitor", "error", s.geeConfigErr)
	}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		s.collectGoogleServices(ctx, nil)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) collectGoogleServices(ctx context.Context, client *http.Client) {
	samples := make([]GoogleServiceSample, len(googleServiceProbes))
	var probes sync.WaitGroup
	for i, probe := range googleServiceProbes {
		probes.Go(func() {
			if client != nil {
				samples[i] = probe.sample(ctx, client)
				return
			}
			probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			selected, _, release, err := s.geeRoute(probeCtx, false)
			if err == nil {
				defer release()
			}
			samples[i] = probe.sample(probeCtx, selected)
		})
	}
	probes.Wait()
	s.mu.Lock()
	s.googleSamples = samples
	s.mu.Unlock()
}

func (probe googleServiceProbe) sample(ctx context.Context, client *http.Client) (sample GoogleServiceSample) {
	start := time.Now()
	sample.ServiceID = probe.id
	defer func() {
		sample.CheckedAt = time.Now().UTC()
		sample.LatencyMS = time.Since(start).Milliseconds()
	}()
	if client == nil {
		sample.State = "configuration_error"
		return
	}
	req, err := http.NewRequestWithContext(ctx, probe.method, probe.endpoint, strings.NewReader(probe.form))
	if err != nil {
		sample.State = "configuration_error"
		return
	}
	if probe.form != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := client.Do(req)
	if err != nil {
		sample.State = "unreachable"
		if errors.Is(err, context.DeadlineExceeded) {
			sample.State = "timeout"
		}
		return
	}
	defer resp.Body.Close()
	sample.HTTPStatus = resp.StatusCode
	sample.State = "unexpected_response"
	var body struct {
		Error json.RawMessage `json:"error"`
	}
	if resp.StatusCode == probe.status {
		err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&body)
		if err == nil && probe.acceptError(body.Error) {
			sample.State = "ok"
		} else if errors.Is(err, context.DeadlineExceeded) {
			sample.State = "timeout"
		}
	}
	return
}

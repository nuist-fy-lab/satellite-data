package central

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/nuist-fy-lab/satellite-data/internal/era5daily"
)

// FetchDailyERA5 returns the hours read from the Earth Engine catalogue. The
// caller can archive them before submitting the remaining hours to CDS.
func (s *Service) FetchDailyERA5(ctx context.Context, batch era5daily.Batch, staging string, progress *era5daily.GEEProgress) (map[int]string, error) {
	files := make(map[int]string, len(batch.Hours))
	credentials, err := s.Store.Pools(ctx)
	if err != nil {
		progress.RecordFailure(era5daily.GEEFailure{Reason: "credential_store", Outcome: "fetch_failed"})
		return files, err
	}
	var ids []int64
	for _, credential := range credentials.Credentials {
		if credential.Kind == geeCredentialKind && credential.Enabled {
			ids = append(ids, credential.ID)
		}
	}
	if len(ids) == 0 {
		progress.RecordFailure(era5daily.GEEFailure{Reason: "no_enabled_credential", Outcome: "fetch_failed"})
		return files, errors.New("no enabled GEE credential")
	}
	slices.Sort(ids)
	account, project, err := s.geeAccount(ctx, ids[0])
	if err != nil {
		progress.RecordFailure(era5daily.GEEFailure{Reason: "account_configuration", Outcome: "fetch_failed"})
		return files, err
	}
	token, err := s.fetchGEEToken(ctx, account)
	if err != nil {
		progress.RecordFailure(era5daily.GEEFailure{Reason: "oauth_exchange", Outcome: "fetch_failed"})
		return files, err
	}
	day, err := time.Parse(time.DateOnly, batch.Start)
	if err != nil {
		return files, err
	}
	var workers sync.WaitGroup
	var mu sync.Mutex
	var downloadError error
	for _, hour := range batch.Hours {
		workers.Go(func() {
			err := s.fetchERA5Hour(ctx, project, token, day.Add(time.Duration(hour)*time.Hour), batch, staging, progress)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				downloadError = err
			} else {
				files[hour] = filepath.Join(staging, fmt.Sprintf("%02d.npy", hour))
			}
		})
	}
	workers.Wait()
	return files, downloadError
}

func (s *Service) fetchGEEToken(ctx context.Context, account geeServiceAccount) (*oauth2.Token, error) {
	key := sha256.Sum256([]byte(account.ClientEmail + "\x00" + account.PrivateKeyID + "\x00" + account.PrivateKey))
	s.geeTokenMu.Lock()
	defer s.geeTokenMu.Unlock()
	if s.geeTokenKey == key && s.geeToken.Valid() && time.Until(s.geeToken.Expiry) > 2*time.Minute {
		return s.geeToken, nil
	}
	client, routeID, release, err := s.geeRoute(ctx, false)
	if err != nil {
		return nil, err
	}
	defer release()
	token, err := geeAccessToken(ctx, account, client)
	if errors.Is(err, errGEETokenExchange) && ctx.Err() == nil {
		s.geeEgress.MarkNetworkFailure(geeControlTraffic, routeID)
	}
	if err == nil {
		s.geeTokenKey, s.geeToken = key, token
	}
	return token, err
}

func (s *Service) fetchERA5Hour(ctx context.Context, project string, token *oauth2.Token, at time.Time, batch era5daily.Batch, staging string, progress *era5daily.GEEProgress) error {
	var err error
	defer func() { progress.FinishHour(err == nil) }()
	for attempt := 0; ; attempt++ {
		var status int
		var route string
		status, route, err = s.requestERA5Hour(ctx, project, token, at, batch, staging, progress)
		transient := status == 0 || status == http.StatusOK || status == http.StatusTooManyRequests || status >= 500
		event := era5daily.GEEFailure{Hours: []int{at.Hour()}, Attempt: attempt + 1, Status: status, Route: route}
		if err == nil {
			if attempt > 0 {
				event.Reason, event.Outcome = "retry", "recovered"
				progress.RecordFailure(event)
			}
			return nil
		}
		event.Reason = geeFailureReason(ctx, err, status, route)
		event.Outcome = "retry"
		if !transient || attempt == 2 || ctx.Err() != nil || s.geeConfigErr != nil {
			event.Outcome = "fetch_failed"
		}
		progress.RecordFailure(event)
		if event.Outcome == "fetch_failed" {
			return err
		}
		timer := time.NewTimer(time.Duration(1<<attempt) * time.Second)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			err = ctx.Err()
			return err
		}
	}
}

var (
	errGEENetwork    = errors.New("GEE ERA5 pixel request failed")
	errGEETimeout    = errors.New("GEE ERA5 pixel request timed out")
	errGEEPayload    = errors.New("GEE ERA5 payload is not a supported NPY raster")
	errGEEIncomplete = errors.New("GEE ERA5 raster incomplete")
)

type geeHTTPError struct {
	status int
	reason string
}

func (e *geeHTTPError) Error() string {
	return fmt.Sprintf("GEE ERA5 pixel request returned HTTP %d (%s)", e.status, e.reason)
}

// The upstream message may include project identifiers. Keep only known categories.
func geeResponseError(response *http.Response) error {
	var body struct {
		Error struct {
			Message string
			Status  string
		}
	}
	_ = json.NewDecoder(io.LimitReader(response.Body, 8192)).Decode(&body)
	msg := strings.ToLower(body.Error.Message)
	reason := "http_error"
	switch {
	case strings.Contains(msg, "band pattern") && strings.Contains(msg, "did not match"):
		reason = "band_mismatch"
	case strings.Contains(msg, "image.load") && strings.Contains(msg, "not found"):
		reason = "image_missing_or_inaccessible"
	case strings.Contains(msg, "quota") || body.Error.Status == "RESOURCE_EXHAUSTED":
		reason = "resource_exhausted"
	case response.StatusCode == http.StatusTooManyRequests:
		reason = "rate_limited"
	case response.StatusCode == http.StatusForbidden:
		reason = "access_denied"
	case response.StatusCode == http.StatusUnauthorized:
		reason = "unauthorized"
	case response.StatusCode >= 500:
		reason = "upstream_unavailable"
	}
	return &geeHTTPError{response.StatusCode, reason}
}

func geeFailureReason(ctx context.Context, err error, status int, route string) string {
	var response *geeHTTPError
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "batch_timeout"
	case ctx.Err() != nil:
		return "cancelled"
	case route == "":
		return "proxy_unavailable"
	case errors.Is(err, errGEETimeout):
		return "request_timeout"
	case errors.Is(err, errGEENetwork):
		return "network"
	case errors.Is(err, errGEEPayload):
		return "invalid_npy"
	case errors.Is(err, errGEEIncomplete):
		return "incomplete_raster"
	case errors.As(err, &response):
		return response.reason
	case status >= 300:
		return "http_error"
	default:
		return "local_io"
	}
}

func (s *Service) requestERA5Hour(ctx context.Context, project string, token *oauth2.Token, at time.Time, batch era5daily.Batch, staging string, progress *era5daily.GEEProgress) (int, string, error) {
	select {
	case s.geeRequests <- struct{}{}:
		defer func() { <-s.geeRequests }()
	case <-ctx.Done():
		return 0, "", ctx.Err()
	}
	client, routeID, release, err := s.geeRoute(ctx, true)
	if err != nil {
		return 0, "", err
	}
	defer release()
	progress.StartRequest()
	defer progress.FinishRequest()
	file := filepath.Join(staging, fmt.Sprintf("%02d.npy", at.Hour()))
	status, err := geeERA5Pixels(ctx, client, project, token, at, batch.Variable, batch.Levels, file, progress, func(n int) {
		s.geeEgress.RecordSourceBytes(geeTraffic, routeID, n)
	})
	if ctx.Err() == nil {
		switch {
		case status >= 500:
			s.geeEgress.MarkSourceFailure(geeTraffic, routeID, status)
		case status == 0 && err != nil:
			client.CloseIdleConnections()
			s.geeEgress.MarkNetworkFailure(geeTraffic, routeID)
		}
	}
	return status, routeID, err
}

func geeRasterClient(client *http.Client) *http.Client {
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		return client
	}
	raster := transport.Clone()
	raster.Protocols = new(http.Protocols)
	raster.Protocols.SetHTTP1(true)
	// The OAuth transport may already advertise h2 in its TLS configuration.
	// Set the wire protocols as well as the protocols handled by net/http.
	if raster.TLSClientConfig != nil {
		raster.TLSClientConfig.NextProtos = []string{"http/1.1"}
	}
	raster.TLSNextProto = nil
	isolated := *client
	isolated.Transport = raster
	return &isolated
}

func geeERA5Pixels(ctx context.Context, client *http.Client, project string, token *oauth2.Token, at time.Time, variable era5daily.Variable, levels []int, file string, progress io.Writer, record func(int)) (int, error) {
	value := func(v any) any { return map[string]any{"constantValue": v} }
	call := func(name string, arguments map[string]any) any {
		return map[string]any{"functionInvocationValue": map[string]any{"functionName": name, "arguments": arguments}}
	}
	var bands, masks []string
	for _, level := range levels {
		band := variable.Band
		if level != 0 {
			band += fmt.Sprintf("_%dhPa", level)
		}
		bands, masks = append(bands, band), append(masks, band+"_valid")
	}
	sort.Strings(bands)
	sort.Strings(masks)
	image := call("Image.load", map[string]any{"id": value("ECMWF/ERA5/HOURLY/" + at.UTC().Format("20060102T15"))})
	selected := call("Image.select", map[string]any{"input": image, "bandSelectors": value(bands)})
	mask := call("Image.rename", map[string]any{"input": call("Image.mask", map[string]any{"image": selected}), "names": value(masks)})
	root := call("Image.addBands", map[string]any{"dstImg": selected, "srcImg": mask})
	payload, err := json.Marshal(map[string]any{
		"expression": map[string]any{"result": "0", "values": map[string]any{"0": root}},
		"fileFormat": "NPY",
		"grid": map[string]any{"crsCode": "EPSG:4326", "dimensions": map[string]int{"width": 1440, "height": 481},
			"affineTransform": map[string]float64{"scaleX": .25, "scaleY": -.25, "translateX": -180.125, "translateY": 60.125}},
	})
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, earthEngineURL+"/v1/projects/"+project+"/image:computePixels", bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	token.SetAuthHeader(req)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		var network net.Error
		if errors.As(err, &network) && network.Timeout() {
			return 0, errGEETimeout
		}
		return 0, errGEENetwork
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, geeResponseError(resp)
	}
	const maxBytes = 16 << 20
	body := bufio.NewReader(io.LimitReader(resp.Body, maxBytes+1))
	magic, err := body.Peek(len("\x93NUMPY"))
	if err != nil || !bytes.Equal(magic, []byte("\x93NUMPY")) {
		return resp.StatusCode, errGEEPayload
	}
	out, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return resp.StatusCode, err
	}
	written, err := io.Copy(out, io.TeeReader(body, rasterBytes{progress, record}))
	closeErr := out.Close()
	if err != nil || closeErr != nil || written > maxBytes {
		_ = os.Remove(file)
		return resp.StatusCode, fmt.Errorf("%w after %d bytes", errGEEIncomplete, written)
	}
	return resp.StatusCode, nil
}

type rasterBytes struct {
	progress io.Writer
	record   func(int)
}

func (r rasterBytes) Write(chunk []byte) (int, error) {
	r.record(len(chunk))
	return r.progress.Write(chunk)
}

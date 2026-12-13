package central

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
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
	"syscall"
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
				if slices.Contains(batch.Caps, hour) {
					files[hour] += ".north"
				}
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
		event := era5daily.GEEFailure{Hours: []int{at.Hour()}, Attempt: attempt + 1}
		status, route, err = s.requestERA5Hour(ctx, project, token, at, batch, staging, progress, &event)
		transient := status == 0 || status == http.StatusOK || status == http.StatusTooManyRequests || status >= 500
		event.Status, event.Route = status, route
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

type geeRasterError string

func (e geeRasterError) Error() string { return string(e) }

var (
	errGEENetwork = errors.New("GEE ERA5 pixel request failed")
	errGEETimeout = errors.New("GEE ERA5 pixel request timed out")
)

const (
	errGEEPayload    geeRasterError = "invalid_npy"
	errGEEIncomplete geeRasterError = "incomplete_raster"
	errGEEShape      geeRasterError = "invalid_npy_shape"
	errGEEDtype      geeRasterError = "invalid_npy_dtype"
	errGEEBands      geeRasterError = "invalid_npy_bands"
	errGEEExcess     geeRasterError = "extra_raster_bytes"
	errGEETooLarge   geeRasterError = "raster_too_large"
	errGEEOpen       geeRasterError = "local_open"
	errGEEWrite      geeRasterError = "local_write"
	errGEEClose      geeRasterError = "local_close"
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
	var raster geeRasterError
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
	case errors.As(err, &raster):
		return string(raster)
	case errors.As(err, &response):
		return response.reason
	case status >= 300:
		return "http_error"
	default:
		return "local_io"
	}
}

func (s *Service) requestERA5Hour(ctx context.Context, project string, token *oauth2.Token, at time.Time, batch era5daily.Batch, staging string, progress *era5daily.GEEProgress, event *era5daily.GEEFailure) (int, string, error) {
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
	start := time.Now()
	fetch := func(name string, height int, top float64) (int, error) {
		event.Received, event.Expected = 0, 0
		return geeERA5Pixels(ctx, client, project, token, at, batch.Variable, batch.Levels, name, height, top, progress, event, func(n int) {
			s.geeEgress.RecordSourceBytes(geeTraffic, routeID, n)
		})
	}
	var status int
	if slices.Contains(batch.Caps, at.Hour()) {
		status, err = fetch(file+".north", geeCapHeight, 90.125)
		if err == nil {
			status, err = fetch(file+".north.south", geeCapHeight, -60.125)
		}
	} else {
		status, err = fetch(file, geeHeight, 90.125)
	}
	event.DurationMS = time.Since(start).Milliseconds()
	if ctx.Err() == nil {
		switch {
		case status >= 500:
			s.geeEgress.MarkSourceFailure(geeTraffic, routeID, status)
		case errors.Is(err, errGEENetwork) || errors.Is(err, errGEETimeout):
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

func geeERA5Pixels(ctx context.Context, client *http.Client, project string, token *oauth2.Token, at time.Time, variable era5daily.Variable, levels []int, file string, height int, top float64, progress io.Writer, event *era5daily.GEEFailure, record func(int)) (int, error) {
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
		"grid": map[string]any{"crsCode": "EPSG:4326", "dimensions": map[string]int{"width": geeWidth, "height": height},
			"affineTransform": map[string]float64{"scaleX": .25, "scaleY": -.25, "translateX": -180.125, "translateY": top}},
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
		return 0, geeTransportError(err, event)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, geeResponseError(resp)
	}
	return resp.StatusCode, saveGEERaster(resp.Body, file, bands, height, event, rasterBytes{progress, record})
}

// Only emit fixed codes. The underlying URL error may contain project or proxy details.
func geeTransportError(err error, event *era5daily.GEEFailure) error {
	var network net.Error
	var dns *net.DNSError
	var op *net.OpError
	var cert *tls.CertificateVerificationError
	var tlsRecord tls.RecordHeaderError
	switch {
	case errors.As(err, &network) && network.Timeout():
		event.Detail = "timeout"
		return errGEETimeout
	case errors.As(err, &dns):
		event.Detail = "dns"
	case errors.Is(err, syscall.ECONNRESET):
		event.Detail = "connection_reset"
	case errors.Is(err, syscall.ECONNREFUSED):
		event.Detail = "connection_refused"
	case errors.Is(err, syscall.EPIPE):
		event.Detail = "broken_pipe"
	case errors.Is(err, io.ErrUnexpectedEOF):
		event.Detail = "unexpected_eof"
	case errors.Is(err, io.EOF):
		event.Detail = "eof"
	case errors.As(err, &cert) || errors.As(err, &tlsRecord) || strings.Contains(err.Error(), "tls:"):
		event.Detail = "tls"
	case errors.As(err, &op) && (op.Op == "proxyconnect" || strings.Contains(op.Op, "socks")):
		event.Detail = "proxy_connect"
	default:
		event.Detail = "transport_other"
	}
	return errGEENetwork
}

func saveGEERaster(body io.Reader, file string, bands []string, height int, event *era5daily.GEEFailure, meter io.Writer) error {
	out, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return errGEEOpen
	}
	err = copyGEERaster(body, out, bands, height, event, meter)
	if closeErr := out.Close(); closeErr != nil && err == nil {
		err = errGEEClose
	}
	if err != nil {
		_ = os.Remove(file)
	}
	return err
}

// Capture write errors separately from HTTP body errors, including during header reads.
type geeRasterWriter struct {
	out   io.Writer
	event *era5daily.GEEFailure
	err   error
}

func (w *geeRasterWriter) Write(p []byte) (int, error) {
	w.event.Received += int64(len(p))
	n, err := w.out.Write(p)
	if n != len(p) && err == nil {
		err = io.ErrShortWrite
	}
	w.err = err
	return n, err
}

func copyGEERaster(body io.Reader, out io.Writer, bands []string, height int, event *era5daily.GEEFailure, meter io.Writer) error {
	writer := &geeRasterWriter{out: io.MultiWriter(meter, out), event: event}
	r := io.TeeReader(io.LimitReader(body, geeMaxBytes+1), writer)
	expected, err := geeNPYSize(r, bands, height)
	event.Expected = expected
	if err == nil && expected <= geeMaxBytes && writer.err == nil {
		_, err = io.Copy(io.Discard, r)
	}
	var raster geeRasterError
	switch {
	case writer.err != nil:
		return errGEEWrite
	case errors.As(err, &raster):
		return err
	case err != nil:
		return geeTransportError(err, event)
	case expected > geeMaxBytes || event.Received > geeMaxBytes:
		return errGEETooLarge
	case event.Received < expected:
		return errGEEIncomplete
	case event.Received > expected:
		return errGEEExcess
	}
	return nil
}

type rasterBytes struct {
	progress io.Writer
	record   func(int)
}

func (r rasterBytes) Write(chunk []byte) (int, error) {
	r.record(len(chunk))
	return r.progress.Write(chunk)
}

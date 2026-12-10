package central

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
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
		return files, err
	}
	var ids []int64
	for _, credential := range credentials.Credentials {
		if credential.Kind == geeCredentialKind && credential.Enabled {
			ids = append(ids, credential.ID)
		}
	}
	if len(ids) == 0 {
		return files, errors.New("no enabled GEE credential")
	}
	slices.Sort(ids)
	account, project, err := s.geeAccount(ctx, ids[0])
	if err != nil {
		return files, err
	}
	client, err := s.geeHTTPClient()
	if err != nil {
		return files, err
	}
	client.Timeout = 2 * time.Minute
	defer client.CloseIdleConnections()
	token, err := geeAccessToken(ctx, account, client)
	if err != nil {
		return files, err
	}
	rasterClient := geeRasterClient(client)
	if rasterClient != client {
		defer rasterClient.CloseIdleConnections()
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
			err := s.fetchERA5Hour(ctx, rasterClient, project, token, day.Add(time.Duration(hour)*time.Hour), batch, staging, progress)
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

func (s *Service) fetchERA5Hour(ctx context.Context, fallback *http.Client, project string, token *oauth2.Token, at time.Time, batch era5daily.Batch, staging string, progress *era5daily.GEEProgress) error {
	var err error
	defer func() { progress.FinishHour(err == nil) }()
	for attempt := 0; ; attempt++ {
		var status int
		status, err = s.requestERA5Hour(ctx, fallback, project, token, at, batch, staging, progress)
		if status != http.StatusTooManyRequests || attempt == 2 {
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

func (s *Service) requestERA5Hour(ctx context.Context, fallback *http.Client, project string, token *oauth2.Token, at time.Time, batch era5daily.Batch, staging string, progress *era5daily.GEEProgress) (int, error) {
	select {
	case s.geeRequests <- struct{}{}:
		defer func() { <-s.geeRequests }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	client := fallback
	var routeID string
	if s.egress != nil {
		route, release, err := s.egress.Acquire(ctx, "gee")
		if err != nil {
			return 0, err
		}
		defer release()
		routeID = route.ID
		proxy, err := url.Parse(route.Proxy)
		if err != nil {
			return 0, errors.New("invalid GEE download egress")
		}
		base := *fallback
		if s.clientFactory == nil {
			base.Transport = newRouteTransport(proxy)
		} else {
			base.Transport = s.clientFactory(proxy).Transport
		}
		client = geeRasterClient(&base)
		defer client.CloseIdleConnections()
	}
	progress.StartRequest()
	defer progress.FinishRequest()
	file := filepath.Join(staging, fmt.Sprintf("%02d.npy", at.Hour()))
	status, err := geeERA5Pixels(ctx, client, project, token, at, batch.Variable, batch.Levels, file, progress, func(n int) {
		s.egress.RecordSourceBytes("gee", routeID, n)
	})
	switch {
	case status >= 500:
		s.egress.MarkSourceFailure("gee", routeID, status)
	case status == 0 && err != nil && ctx.Err() == nil:
		s.egress.MarkSourceFailure("gee", routeID, http.StatusBadGateway)
	}
	return status, err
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
		return 0, errors.New("GEE ERA5 pixel request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, fmt.Errorf("GEE ERA5 pixel request returned HTTP %d", resp.StatusCode)
	}
	const maxBytes = 16 << 20
	body := bufio.NewReader(io.LimitReader(resp.Body, maxBytes+1))
	magic, err := body.Peek(len("\x93NUMPY"))
	if err != nil || !bytes.Equal(magic, []byte("\x93NUMPY")) {
		return resp.StatusCode, errors.New("GEE ERA5 payload is not a supported NPY raster")
	}
	out, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return resp.StatusCode, err
	}
	written, err := io.Copy(out, io.TeeReader(body, rasterBytes{progress, record}))
	closeErr := out.Close()
	if err != nil || closeErr != nil || written > maxBytes {
		_ = os.Remove(file)
		return resp.StatusCode, fmt.Errorf("GEE ERA5 raster incomplete after %d bytes", written)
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

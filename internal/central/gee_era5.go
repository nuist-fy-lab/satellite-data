package central

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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
	limit := make(chan struct{}, 4)
	var mu sync.Mutex
	var downloadError error
	for _, hour := range batch.Hours {
		limit <- struct{}{}
		workers.Go(func() {
			defer func() { <-limit }()
			progress.StartHour()
			file := filepath.Join(staging, fmt.Sprintf("%02d.npy", hour))
			err := geeERA5Pixels(ctx, rasterClient, project, token, day.Add(time.Duration(hour)*time.Hour), batch.Variable, batch.Levels, file, progress)
			progress.FinishHour(err == nil)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				downloadError = err
			} else {
				files[hour] = file
			}
		})
	}
	workers.Wait()
	return files, downloadError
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

func geeERA5Pixels(ctx context.Context, client *http.Client, project string, token *oauth2.Token, at time.Time, variable era5daily.Variable, levels []int, file string, progress io.Writer) error {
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
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, earthEngineURL+"/v1/projects/"+project+"/image:computePixels", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	token.SetAuthHeader(req)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("GEE ERA5 pixel request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GEE ERA5 pixel request returned HTTP %d", resp.StatusCode)
	}
	const maxBytes = 16 << 20
	raster, err := io.ReadAll(io.TeeReader(io.LimitReader(resp.Body, maxBytes+1), progress))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("GEE ERA5 raster timed out after %d bytes", len(raster))
		}
		return fmt.Errorf("GEE ERA5 raster transfer interrupted after %d bytes", len(raster))
	}
	if len(raster) > maxBytes || !bytes.HasPrefix(raster, []byte("\x93NUMPY")) {
		return errors.New("GEE ERA5 payload is not a supported NPY raster")
	}
	return os.WriteFile(file, raster, 0600)
}

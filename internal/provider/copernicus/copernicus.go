package copernicus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
)

const (
	ERA5 = "era5"
	CAMS = "cams"
	EAC4 = "cams-global-reanalysis-eac4"
)

type dataset struct {
	id, level, cadence, instrument, resolution string
	gridDegrees                                float64
	fieldsPerJob                               int
}

// Field limits are from the ECMWF CDS and ADS documentation. Orders also
// bound the estimated grid volume independently of the number of fields.
var datasets = map[string][]dataset{
	ERA5: {
		{"reanalysis-era5-single-levels", "single-levels", "1h", "ERA5", "0.25 degrees (reanalysis)", 0.25, ERA5FieldLimit},
		{"reanalysis-era5-pressure-levels", "pressure-levels", "1h", "ERA5", "0.25 degrees (reanalysis)", 0.25, ERA5FieldLimit},
		{"reanalysis-era5-single-levels-monthly-means", "single-levels", "monthly", "ERA5", "0.25 degrees (reanalysis)", 0.25, 100000},
		{"reanalysis-era5-pressure-levels-monthly-means", "pressure-levels", "monthly", "ERA5", "0.25 degrees (reanalysis)", 0.25, 100000},
		{"reanalysis-era5-land", "land", "1h", "ERA5-Land", "0.1 degrees", 0.1, 12000},
		{"reanalysis-era5-land-monthly-means", "land", "monthly", "ERA5-Land", "0.1 degrees", 0.1, 100000},
	},
	CAMS: {{EAC4, "single/pressure/model levels", "3h", "CAMS EAC4", "0.75 degrees", 0.75, 100000}},
}

func SupportsSource(source string) bool { return len(datasets[source]) > 0 }

func APIHost(source string) string {
	switch source {
	case ERA5:
		return sourceaccess.CDSHost
	case CAMS:
		return sourceaccess.ADSHost
	}
	return ""
}

func storeName(source string) string {
	if source == CAMS {
		return "ADS"
	}
	return "CDS"
}

func lookupDataset(collectionID string) (string, dataset, error) {
	source, id, hasPrefix := strings.Cut(collectionID, ":")
	if hasPrefix {
		for _, item := range datasets[source] {
			if item.id == id {
				return source, item, nil
			}
		}
	} else {
		for source, items := range datasets {
			for _, item := range items {
				if item.id == collectionID {
					return source, item, nil
				}
			}
		}
	}
	return "", dataset{}, provider.ErrUnsupportedCollection
}

func CollectionSource(collectionID string) (string, error) {
	source, _, err := lookupDataset(collectionID)
	return source, err
}

var ErrCredentialsRequired = errors.New("Copernicus Personal Access Token is not configured; configure an account in Data Access and accept the dataset licence")
var ErrInvalidRequest = errors.New("invalid Copernicus request")

type Provider struct {
	client      *http.Client
	source      string
	base        string
	token       string
	processes   *processCache
	mu          sync.Mutex
	catalog     []model.Collection
	catalogTime time.Time
}

func New(source string, client *http.Client) *Provider {
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	return &Provider{client: client, source: source, base: "https://" + APIHost(source) + "/api", processes: &processCache{entries: make(map[string]cachedProcess)}}
}

// WithToken gives a centre-owned route access to the public schema cache.
// The route's credential and transport stay scoped to API operations.
func (p *Provider) WithToken(client *http.Client, token string) *Provider {
	return &Provider{client: client, source: p.source, base: p.base, token: token, processes: p.processes}
}

func (p *Provider) Source() model.Source {
	access, _ := sourceaccess.ForRoute(p.source)
	name := storeName(p.source)
	return model.Source{
		ID: p.source, Name: access.Name, Tier: model.TierToken,
		Method:       name + " STAC catalogue + authenticated asynchronous subset requests",
		Capabilities: []model.Capability{model.CapabilityCatalog, model.CapabilityRetrieval, model.CapabilityDownload},
		Description:  "ECMWF reanalysis. Catalogue and request schemas are public. Retrieval requires a central " + name + " account and accepted licences.",
	}
}

type catalogCollection struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	License string `json:"license"`
	Links   []struct {
		Rel  string `json:"rel"`
		Href string `json:"href"`
	} `json:"links"`
	Extent struct {
		Temporal struct {
			Interval [][]*string `json:"interval"`
		} `json:"temporal"`
	} `json:"extent"`
}

func (p *Provider) Collections(ctx context.Context) ([]model.Collection, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.catalog) > 0 && time.Since(p.catalogTime) < 6*time.Hour {
		return cloneCatalog(p.catalog), nil
	}
	items := datasets[p.source]
	out := make([]model.Collection, len(items))
	errs := make([]error, len(items))
	var wg sync.WaitGroup
	for n, dataset := range items {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var item catalogCollection
			if err := p.request(ctx, http.MethodGet, p.base+"/catalogue/v1/collections/"+dataset.id, nil, "", &item); err != nil {
				errs[n] = err
				return
			}
			if item.ID != dataset.id || item.Title == "" {
				errs[n] = errors.New(storeName(p.source) + " catalogue returned an invalid collection")
				return
			}
			metadata := map[string]string{
				"official_id": item.ID, "title": item.Title, "licence": item.License,
				"area_type": "global", "spatial_resolution": dataset.resolution,
				"data_kind": "reanalysis", "availability_mode": "on-demand",
				"catalogue_url":      p.base + "/catalogue/v1/collections/" + item.ID,
				"request_schema_url": p.base + "/retrieve/v1/processes/" + item.ID,
			}
			if len(item.Extent.Temporal.Interval) > 0 {
				interval := item.Extent.Temporal.Interval[0]
				if len(interval) == 2 {
					for k, key := range []string{"temporal_start", "temporal_end"} {
						if interval[k] != nil {
							metadata[key] = *interval[k]
						}
					}
				}
			}
			out[n] = model.Collection{
				ID: p.source + ":" + item.ID, SourceID: p.source, Satellite: "ECMWF",
				Instrument: dataset.instrument, Level: dataset.level, Product: item.ID,
				Cadence: dataset.cadence, Metadata: metadata,
			}
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	p.catalog, p.catalogTime = out, time.Now()
	return cloneCatalog(out), nil
}

func cloneCatalog(in []model.Collection) []model.Collection {
	out := append([]model.Collection(nil), in...)
	for n := range out {
		out[n].Metadata = make(map[string]string, len(in[n].Metadata))
		for key, value := range in[n].Metadata {
			out[n].Metadata[key] = value
		}
	}
	return out
}

func (p *Provider) datasetID(collectionID string) (string, error) {
	source, item, err := lookupDataset(collectionID)
	if err != nil || source != p.source {
		return "", provider.ErrUnsupportedCollection
	}
	return item.id, nil
}

func (p *Provider) Search(_ context.Context, q model.Query) ([]model.Granule, error) {
	if err := provider.ValidateQuery(q); err != nil {
		return nil, err
	}
	if _, err := p.datasetID(q.CollectionID); err != nil {
		return nil, err
	}
	return nil, provider.ErrOnDemand
}

type Process struct {
	ID               string                     `json:"id"`
	Inputs           map[string]json.RawMessage `json:"inputs"`
	VariablesByLevel map[string][]string        `json:"variables_by_level,omitempty"`
	constraints      []levelConstraint
}

type processCache struct {
	mu      sync.Mutex
	entries map[string]cachedProcess
}

type cachedProcess struct {
	process Process
	at      time.Time
}

func (p *Provider) Process(ctx context.Context, collectionID string) (Process, error) {
	id, err := p.datasetID(collectionID)
	if err != nil {
		return Process{}, err
	}
	p.processes.mu.Lock()
	cached, ok := p.processes.entries[id]
	p.processes.mu.Unlock()
	if ok && time.Since(cached.at) < time.Hour {
		return cached.process.clone(), nil
	}
	var process Process
	if err := p.request(ctx, http.MethodGet, p.base+"/retrieve/v1/processes/"+id, nil, "", &process); err != nil {
		return Process{}, err
	}
	if process.ID != id || len(process.Inputs) == 0 {
		return Process{}, errors.New(storeName(p.source) + " returned an invalid request schema")
	}
	if p.source == CAMS {
		if err := p.loadEAC4Constraints(ctx, &process); err != nil {
			return Process{}, err
		}
		if _, ok := process.Inputs["date"]; !ok {
			process.Inputs["date"] = adsDateField
		}
	}
	p.processes.mu.Lock()
	p.processes.entries[id] = cachedProcess{process: process, at: time.Now()}
	p.processes.mu.Unlock()
	return process.clone(), nil
}

func (p Process) clone() Process {
	p.Inputs = maps.Clone(p.Inputs)
	for key, raw := range p.Inputs {
		p.Inputs[key] = append(json.RawMessage(nil), raw...)
	}
	p.VariablesByLevel = maps.Clone(p.VariablesByLevel)
	for key, values := range p.VariablesByLevel {
		p.VariablesByLevel[key] = append([]string(nil), values...)
	}
	return p
}

// ERA5FieldLimit is the documented ceiling for hourly ERA5. CDS may accept less.
const ERA5FieldLimit = 120000

type Submission struct {
	CollectionID string                     `json:"collection"`
	Inputs       map[string]json.RawMessage `json:"inputs"`
}

// Jobs live upstream. Polling is explicit, so queued requests do not occupy a
// synchronous search worker and submission is never retried automatically.
type Job struct {
	ID        string `json:"jobID"`
	ProcessID string `json:"processID,omitempty"`
	Status    string `json:"status"`
	Created   string `json:"created,omitempty"`
	Started   string `json:"started,omitempty"`
	Finished  string `json:"finished,omitempty"`
	Updated   string `json:"updated,omitempty"`
}

var ErrSubmissionUncertain = errors.New("Copernicus submission outcome is uncertain; inspect upstream requests before resubmitting")

func (p *Provider) Submit(ctx context.Context, submission Submission) (Job, error) {
	id, err := p.datasetID(submission.CollectionID)
	if err != nil {
		return Job{}, err
	}
	if len(submission.Inputs) == 0 {
		return Job{}, fmt.Errorf("%w: inputs are required", ErrInvalidRequest)
	}
	if p.token == "" {
		return Job{}, ErrCredentialsRequired
	}
	process, err := p.Process(ctx, id)
	if err != nil {
		return Job{}, err
	}
	for name := range submission.Inputs {
		if _, ok := process.Inputs[name]; !ok {
			return Job{}, fmt.Errorf("%w: unsupported input field", ErrInvalidRequest)
		}
	}
	var job Job
	err = p.request(ctx, http.MethodPost, p.base+"/retrieve/v1/processes/"+id+"/execution", struct {
		Inputs map[string]json.RawMessage `json:"inputs"`
	}{submission.Inputs}, p.token, &job)
	if err != nil {
		var response *HTTPError
		if !errors.As(err, &response) || response.Status >= 500 {
			return Job{}, fmt.Errorf("%w: %v", ErrSubmissionUncertain, err)
		}
	}
	if err == nil && (!ValidJobID(job.ID) || job.Status == "" || (job.ProcessID != "" && job.ProcessID != id)) {
		return Job{}, ErrSubmissionUncertain
	}
	return job, err
}

// Estimate is the size CDS assigns to a request and the most it accepts.
type Estimate struct {
	Cost  float64 `json:"cost"`
	Limit float64 `json:"limit"`
}

// EstimateCost asks the data store to size a request without submitting it.
func (p *Provider) EstimateCost(ctx context.Context, submission Submission) (Estimate, error) {
	id, err := p.datasetID(submission.CollectionID)
	if err != nil {
		return Estimate{}, err
	}
	var estimate Estimate
	err = p.request(ctx, http.MethodPost, p.base+"/retrieve/v1/processes/"+id+"/costing", struct {
		Inputs map[string]json.RawMessage `json:"inputs"`
	}{submission.Inputs}, p.token, &estimate)
	if err == nil && (estimate.Cost <= 0 || estimate.Limit <= 0) {
		err = errors.New(storeName(p.source) + " returned an invalid request estimate")
	}
	return estimate, err
}

var validJobID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

func ValidJobID(id string) bool { return validJobID.MatchString(id) }

func (p *Provider) Job(ctx context.Context, id string) (Job, error) {
	return p.jobRequest(ctx, http.MethodGet, id)
}

func (p *Provider) CancelJob(ctx context.Context, id string) (Job, error) {
	return p.jobRequest(ctx, http.MethodDelete, id)
}

func (p *Provider) jobRequest(ctx context.Context, method, id string) (Job, error) {
	if !ValidJobID(id) {
		return Job{}, fmt.Errorf("%w: invalid job id", ErrInvalidRequest)
	}
	if p.token == "" {
		return Job{}, ErrCredentialsRequired
	}
	var job Job
	err := p.request(ctx, method, p.base+"/retrieve/v1/jobs/"+id, nil, p.token, &job)
	if err == nil && (job.ID != id || job.Status == "") {
		err = errors.New(storeName(p.source) + " returned an invalid job")
	}
	return job, err
}

func (p *Provider) Result(ctx context.Context, id string) (model.Asset, error) {
	if !ValidJobID(id) {
		return model.Asset{}, fmt.Errorf("%w: invalid job id", ErrInvalidRequest)
	}
	if p.token == "" {
		return model.Asset{}, ErrCredentialsRequired
	}
	var result struct {
		Asset struct {
			Value struct {
				URL  string `json:"href"`
				Size int64  `json:"file:size"`
				Type string `json:"type"`
			} `json:"value"`
		} `json:"asset"`
	}
	if err := p.request(ctx, http.MethodGet, p.base+"/retrieve/v1/jobs/"+id+"/results", nil, p.token, &result); err != nil {
		return model.Asset{}, err
	}
	value := result.Asset.Value
	u, err := url.Parse(value.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || value.Size <= 0 {
		return model.Asset{}, errors.New(storeName(p.source) + " returned an invalid result asset")
	}
	return model.Asset{ID: p.source + ":" + id, Name: path.Base(u.Path), URL: value.URL, Size: value.Size, MediaType: value.Type}, nil
}

func IsObjectStoreURL(u *url.URL) bool {
	return u != nil && u.Scheme == "https" && u.User == nil && (u.Port() == "" || u.Port() == "443") &&
		(u.Hostname() == "object-store.os-api.cci1.ecmwf.int" || u.Hostname() == "object-store.os-api.cci2.ecmwf.int")
}

type HTTPError struct {
	RequestTooLarge bool
	Status          int
	Store           string
}

func (e *HTTPError) Error() string {
	name := e.Store
	if name == "" {
		name = "CDS"
	}
	if e.RequestTooLarge {
		return fmt.Sprintf("%s returned HTTP %d (request cost limit exceeded)", name, e.Status)
	}
	return fmt.Sprintf("%s returned HTTP %d (check token, accepted licences and request parameters)", name, e.Status)
}

func (p *Provider) request(ctx context.Context, method, endpoint string, body any, token string, target any) error {
	name := storeName(p.source)
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return errors.New("invalid " + name + " request JSON")
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return errors.New("invalid " + name + " API endpoint")
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("PRIVATE-TOKEN", token)
	}
	// PRIVATE-TOKEN is not one of net/http's protected redirect headers.
	client := *p.client
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New(name + " API network request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		failure := &HTTPError{Status: resp.StatusCode, Store: name}
		if p.source == ERA5 && method == http.MethodPost && strings.HasSuffix(endpoint, "/execution") && (resp.StatusCode == 400 || resp.StatusCode == 403 || resp.StatusCode == 413 || resp.StatusCode == 422) {
			// Keep upstream text out of logs and persisted batch errors.
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
			reason := strings.ToLower(string(body))
			failure.RequestTooLarge = strings.Contains(reason, "cost limits exceeded") || strings.Contains(reason, "your request is too large")
		}
		return failure
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(target); err != nil {
		return errors.New(name + " API returned invalid JSON")
	}
	return nil
}

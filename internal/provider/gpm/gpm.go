package gpm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
)

const cmrBase = "https://cmr.earthdata.nasa.gov/search/"

var (
	collectionID = regexp.MustCompile(`^C[0-9]+-GES_DISC$`)
	granuleID    = regexp.MustCompile(`^G[0-9]+-GES_DISC$`)
)

type Provider struct {
	client *http.Client
}

func New(client *http.Client) *Provider {
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	return &Provider{client: client}
}

func (p *Provider) Source() model.Source {
	return model.Source{
		ID:           "gpm",
		Name:         "GPM",
		Tier:         model.TierToken,
		Method:       "NASA CMR discovery + GES DISC Earthdata Login protected HTTPS",
		Capabilities: []model.Capability{model.CapabilityCatalog, model.CapabilitySearch, model.CapabilityDownload},
		Description:  "GPM Core Observatory and IMERG precipitation products.",
	}
}

type cmrGranule struct {
	ID           string    `json:"id"`
	CollectionID string    `json:"collection_concept_id"`
	Filename     string    `json:"producer_granule_id"`
	TimeStart    string    `json:"time_start"`
	TimeEnd      string    `json:"time_end"`
	SizeMiB      string    `json:"granule_size"`
	Links        []cmrLink `json:"links"`
}

type cmrLink struct {
	Rel       string `json:"rel"`
	Href      string `json:"href"`
	Inherited bool   `json:"inherited"`
}

func (p *Provider) Search(ctx context.Context, q model.Query) ([]model.Granule, error) {
	if err := provider.ValidateQuery(q); err != nil {
		return nil, err
	}
	conceptID, ok := strings.CutPrefix(q.CollectionID, "gpm:")
	if !ok || !collectionID.MatchString(conceptID) {
		return nil, provider.ErrUnsupportedCollection
	}
	values := url.Values{
		"collection_concept_id": {conceptID},
		"temporal":              {q.Start.UTC().Format(time.RFC3339Nano) + "," + q.End.UTC().Format(time.RFC3339Nano)},
		"sort_key[]":            {"start_date"},
	}
	items, err := searchCMR[cmrGranule](ctx, p.client, "granules", values)
	if err != nil {
		return nil, err
	}
	out := make([]model.Granule, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if item.CollectionID != conceptID || !granuleID.MatchString(item.ID) {
			return nil, fmt.Errorf("CMR returned invalid GPM granule identity for %s", conceptID)
		}
		start, startErr := time.Parse(time.RFC3339Nano, item.TimeStart)
		end, endErr := time.Parse(time.RFC3339Nano, item.TimeEnd)
		if startErr != nil || endErr != nil || !end.After(start) {
			return nil, fmt.Errorf("GPM granule %s has invalid CMR coverage", item.ID)
		}
		if seen[item.ID] || !start.Before(q.End) || !end.After(q.Start) {
			continue
		}
		asset, ok := item.asset()
		if !ok {
			return nil, fmt.Errorf("GPM granule %s has no native GES DISC HTTPS asset", item.ID)
		}
		seen[item.ID] = true
		out = append(out, model.Granule{
			ID:           "gpm:" + item.ID,
			SourceID:     "gpm",
			CollectionID: q.CollectionID,
			Start:        start.UTC(),
			End:          end.UTC(),
			Assets:       []model.Asset{asset},
		})
	}
	return out, nil
}

func (item cmrGranule) asset() (model.Asset, bool) {
	for _, link := range item.Links {
		if link.Inherited || !strings.HasSuffix(link.Rel, "/data#") {
			continue
		}
		u, err := url.Parse(link.Href)
		if err != nil || u.Scheme != "https" || u.Hostname() != sourceaccess.GESDISCDataHost ||
			u.User != nil || (u.Port() != "" && u.Port() != "443") || !strings.HasPrefix(u.Path, "/data/GPM_") {
			continue
		}
		name := path.Base(u.Path)
		if (item.Filename != "" && name != item.Filename) || strings.ContainsAny(name, "/\\") {
			continue
		}
		var mediaType string
		switch strings.ToLower(path.Ext(name)) {
		case ".hdf5", ".h5":
			mediaType = "application/x-hdf"
		case ".nc", ".nc4":
			mediaType = "application/x-netcdf"
		default:
			continue
		}
		return model.Asset{
			ID: name, Name: name, URL: link.Href, AuthRef: "earthdata",
			Size: provider.CMRGranuleSize(item.SizeMiB), MediaType: mediaType,
		}, true
	}
	return model.Asset{}, false
}

func searchCMR[T any](ctx context.Context, client *http.Client, kind string, values url.Values) ([]T, error) {
	const pageSize = 500
	values.Set("page_size", strconv.Itoa(pageSize))
	endpoint := cmrBase + kind + ".json?" + values.Encode()
	after := ""
	var items []T
	for page := 0; page < 100; page++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Client-Id", "nuist-fy-lab-satellite-data")
		if after != "" {
			req.Header.Set("CMR-Search-After", after)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK || strings.EqualFold(resp.Header.Get("CMR-Timed-Out"), "true") {
			resp.Body.Close()
			return nil, fmt.Errorf("CMR %s search incomplete (HTTP %d)", kind, resp.StatusCode)
		}
		var payload struct {
			Feed struct {
				Items []T `json:"entry"`
			} `json:"feed"`
		}
		err = json.NewDecoder(resp.Body).Decode(&payload)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("decode CMR %s: %w", kind, err)
		}
		if payload.Feed.Items == nil {
			return nil, fmt.Errorf("CMR %s response has no entry array", kind)
		}
		items = append(items, payload.Feed.Items...)
		hits, countErr := strconv.Atoi(resp.Header.Get("CMR-Hits"))
		next := resp.Header.Get("CMR-Search-After")
		if countErr == nil && len(items) >= hits ||
			countErr != nil && len(payload.Feed.Items) < pageSize {
			return items, nil
		}
		if next == "" || next == after || len(payload.Feed.Items) == 0 {
			return nil, fmt.Errorf("CMR %s pagination did not advance", kind)
		}
		after = next
	}
	return nil, fmt.Errorf("CMR %s exceeded the pagination limit", kind)
}

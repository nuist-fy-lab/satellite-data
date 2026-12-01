// Package sentinel discovers current Copernicus Sentinel products through CDSE OData.
package sentinel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
)

const (
	catalogueHost = "catalogue.dataspace.copernicus.eu"
	productsPath  = "/odata/v1/Products"
	productsURL   = "https://" + catalogueHost + productsPath
	searchWindow  = 6 * time.Hour
)

var productName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

type Provider struct {
	client *http.Client
}

func New(client *http.Client) *Provider {
	if client == nil {
		client = &http.Client{Timeout: 45 * time.Second}
	}
	return &Provider{client: client}
}

func (*Provider) Source() model.Source {
	return model.Source{
		ID:           "sentinel",
		Name:         "Copernicus Sentinel",
		Tier:         model.TierToken,
		Method:       "Copernicus Data Space OData + OAuth2 HTTPS",
		Capabilities: []model.Capability{model.CapabilityCatalog, model.CapabilitySearch, model.CapabilityDownload},
		Description:  "Standard observation products from current Sentinel‑1, Sentinel‑2, Sentinel‑3, Sentinel‑5P and Sentinel‑6 platforms.",
	}
}

func (*Provider) Collections(context.Context) ([]model.Collection, error) {
	var out []model.Collection
	for _, mission := range missions {
		for _, product := range mission.products {
			out = append(out, mission.collection(product))
		}
	}
	return out, nil
}

type observation struct {
	ID            string `json:"Id"`
	Name          string `json:"Name"`
	ContentLength int64  `json:"ContentLength"`
	ContentDate   struct {
		Start time.Time `json:"Start"`
		End   time.Time `json:"End"`
	} `json:"ContentDate"`
}

func (p *Provider) Search(ctx context.Context, q model.Query) ([]model.Granule, error) {
	if err := provider.ValidateQuery(q); err != nil {
		return nil, err
	}
	mission, product, ok := findProduct(q.CollectionID)
	if !ok {
		return nil, provider.ErrUnsupportedCollection
	}
	var out []model.Granule
	seen := make(map[string]bool)
	// Keep OData offsets small for global catalogues with many tiles per day.
	for start := q.Start.UTC(); start.Before(q.End); {
		end := start.Add(searchWindow)
		if end.After(q.End) {
			end = q.End.UTC()
		}
		items, err := p.searchWindow(ctx, mission, product, start, end)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			granule, ok := item.granule(q, mission)
			if ok && !seen[granule.ID] {
				seen[granule.ID] = true
				out = append(out, granule)
			}
		}
		start = end
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Start.Equal(out[j].Start) {
			return out[i].ID < out[j].ID
		}
		return out[i].Start.Before(out[j].Start)
	})
	return out, nil
}

func (p *Provider) searchWindow(ctx context.Context, mission missionSpec, product productSpec, start, end time.Time) ([]observation, error) {
	filter := mission.filter(product) + " and Online eq true" +
		" and ContentDate/Start ge " + start.Add(-product.lookback()).Format(time.RFC3339Nano) +
		" and ContentDate/Start lt " + end.Format(time.RFC3339Nano) +
		" and ContentDate/End ge " + start.Format(time.RFC3339Nano)
	query := url.Values{
		"$filter":  {filter},
		"$select":  {"Id,Name,ContentLength,ContentDate"},
		"$orderby": {"ContentDate/Start asc,Id asc"},
		"$top":     {"1000"},
	}
	endpoint := productsURL + "?" + query.Encode()
	var items []observation
	seen := make(map[string]bool)
	for endpoint != "" {
		if seen[endpoint] || len(seen) >= 64 {
			return nil, fmt.Errorf("Sentinel catalogue pagination did not finish for %s", mission.collectionID(product))
		}
		seen[endpoint] = true
		page, next, err := p.page(ctx, endpoint)
		if err != nil {
			return nil, err
		}
		items = append(items, page...)
		endpoint = next
	}
	return items, nil
}

func (p *Provider) page(ctx context.Context, endpoint string) ([]observation, string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", err
	}
	request.Header.Set("Accept", "application/json")
	response, err := p.client.Do(request)
	if err != nil {
		return nil, "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("Sentinel OData search returned HTTP %d", response.StatusCode)
	}
	var payload struct {
		Value []observation `json:"value"`
		Next  string        `json:"@odata.nextLink"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&payload); err != nil {
		return nil, "", fmt.Errorf("decode Sentinel catalogue: %w", err)
	}
	if payload.Value == nil {
		return nil, "", fmt.Errorf("Sentinel OData response is missing products")
	}
	if payload.Next == "" {
		return payload.Value, "", nil
	}
	next, err := request.URL.Parse(payload.Next)
	if err != nil || next.Scheme != "https" || next.Hostname() != catalogueHost || next.Path != productsPath ||
		(next.Port() != "" && next.Port() != "443") || next.User != nil || next.Fragment != "" {
		return nil, "", fmt.Errorf("invalid Sentinel OData continuation URL")
	}
	return payload.Value, next.String(), nil
}

func (item observation) granule(q model.Query, mission missionSpec) (model.Granule, bool) {
	start, end := item.ContentDate.Start.UTC(), item.ContentDate.End.UTC()
	if start.IsZero() || end.Before(start) || !start.Before(q.End) || (start.Before(q.Start) && !end.After(q.Start)) {
		return model.Granule{}, false
	}
	if !productName.MatchString(item.Name) || !mission.includesPlatform(item.Name) {
		return model.Granule{}, false
	}
	assetURL := sourceaccess.CDSEProductURL(item.ID)
	if assetURL == "" {
		return model.Granule{}, false
	}
	name, mediaType := item.Name, "application/zip"
	if strings.HasSuffix(name, ".nc") {
		mediaType = "application/x-netcdf"
	} else if !strings.HasSuffix(name, ".zip") {
		name += ".zip"
	}
	return model.Granule{
		ID:           "sentinel:" + item.ID,
		SourceID:     "sentinel",
		CollectionID: q.CollectionID,
		Start:        start,
		End:          end,
		Assets: []model.Asset{{
			ID: item.ID, Name: name, URL: assetURL, AuthRef: "cdse", Size: max(0, item.ContentLength), MediaType: mediaType,
		}},
	}, true
}

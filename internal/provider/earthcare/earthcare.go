package earthcare

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/earthcarearchive"
	"github.com/nuist-fy-lab/satellite-data/internal/maapbaseline"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
)

const catalogBase = "https://catalog.maap.eo.esa.int/catalogue"

// searchFields trims catalogue items to about a quarter of their size; the
// server does not compress them. Properties are listed because featureGranule
// reads a fixed set. Assets are only excluded by name, so a new kind of data
// asset still reaches scienceAssets.
const searchFields = "id,collection,type,assets," +
	"properties.start_datetime,properties.end_datetime,properties.datetime," +
	"properties.product:type,properties.processing:level,properties.version,properties.sat:absolute_orbit," +
	"-assets.metadata_ogc_10_157r4,-assets.metadata_ogc_17_003r2,-assets.metadata_iso_19139," +
	"-assets.thumbnail,-assets.quicklook_jpeg,-assets.enclosure_h5.alternate,-assets.enclosure_hdr.alternate"

// catalogueWait bounds the wait for response headers. Healthy MAAP queries
// answer within a few seconds; a stalled connection would otherwise hold one
// of the few query slots for the whole client timeout.
const catalogueWait = 20 * time.Second

type Provider struct {
	client *http.Client
	wait   time.Duration

	catalogMu   sync.Mutex
	catalog     []model.Collection
	catalogTime time.Time
}

func New(client *http.Client) *Provider {
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	return &Provider{client: client, wait: catalogueWait}
}

type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b cancelBody) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}

// getMAAP repeats a query once, over the same route, when no response starts.
func (p *Provider) getMAAP(ctx context.Context, target string) (*http.Response, error) {
	for attempt := 1; ; attempt++ {
		resp, err := p.tryMAAP(ctx, target)
		if err == nil || attempt == 2 || ctx.Err() != nil {
			return resp, err
		}
	}
}

func (p *Provider) tryMAAP(ctx context.Context, target string) (*http.Response, error) {
	attemptCtx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, target, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Accept", "application/geo+json")
	timer := time.AfterFunc(p.wait, cancel)
	resp, err := p.client.Do(req)
	expired := !timer.Stop()
	if err == nil && !expired {
		resp.Body = cancelBody{resp.Body, cancel}
		return resp, nil
	}
	cancel()
	if resp != nil {
		resp.Body.Close()
	}
	if expired && ctx.Err() == nil {
		return nil, fmt.Errorf("ESA MAAP catalogue did not answer within %s", p.wait)
	}
	return nil, err
}

func (p *Provider) Source() model.Source {
	return model.Source{
		ID:     "earthcare",
		Name:   "EarthCARE",
		Tier:   model.TierToken,
		Method: "ESA MAAP STAC / HTTPS and JAXA G-Portal CSW / SFTP",
		Capabilities: []model.Capability{
			model.CapabilityCatalog,
			model.CapabilitySearch,
			model.CapabilityDownload,
		},
		Description: "Public discovery with ESA MAAP and JAXA G-Portal. Each distributor uses its own credential and collections.",
	}
}

type seriesCatalog struct {
	Features []struct {
		ID         string         `json:"id"`
		Properties map[string]any `json:"properties"`
	} `json:"features"`
}

func (p *Provider) Collections(ctx context.Context) ([]model.Collection, error) {
	p.catalogMu.Lock()
	defer p.catalogMu.Unlock()
	if len(p.catalog) > 0 && time.Since(p.catalogTime) < 6*time.Hour {
		return append([]model.Collection(nil), p.catalog...), nil
	}
	values := url.Values{
		"platform": {"EarthCARE"},
		"limit":    {"100"},
		"mode":     {"owc"},
	}
	resp, err := p.getMAAP(ctx, catalogBase+"/collections?"+values.Encode())
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("ESA MAAP collection catalogue returned HTTP %d", resp.StatusCode)
	}
	var payload seriesCatalog
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode ESA MAAP collection catalogue: %w", err)
	}
	out := make([]model.Collection, 0, 128)
	for _, feature := range payload.Features {
		seriesID := propertyString(feature.Properties, "identifier")
		title := propertyString(feature.Properties, "title")
		if seriesID == "" {
			continue
		}
		productTypes := earthcareProductTypes(feature.Properties)
		// Product filters return these types even where MAAP omits them
		// from the collection's category labels.
		switch seriesID {
		case "JAXAL2Products_MAAP", "JAXAL2Validated_MAAP", "JAXAL2InstChecked_MAAP":
			productTypes = append(productTypes,
				"AC__CLP_2B", "ACM_CLP_2B", "ALL_RAD_2B", "ATL_CLA_2A",
				"CPR_CLP_2A", "CPR_ECO_2A", "MSI_CLP_2A",
			)
		case "EarthCAREL2Validated_MAAP":
			productTypes = append(productTypes, "ACM_CAP_2B", "ACM_COM_2B", "ACM_RT__2B", "ALL_3D__2B", "ALL_DF__2B", "BMA_FLX_2B")
		case "EarthCAREAuxiliary_MAAP":
			productTypes = append(productTypes, "AUX_ORBPRE", "AUX_ORBRES", "GEO_ATTOBS", "GEO_ORBOBS")
		case "EarthCAREOrbitData_MAAP":
			productTypes = append(productTypes, "AUX_ORBPRE")
		}
		sort.Strings(productTypes)
		productTypes = slices.Compact(productTypes)
		if len(productTypes) == 0 {
			out = append(out, model.Collection{
				ID:         "earthcare:" + seriesID,
				SourceID:   "earthcare",
				Satellite:  "EarthCARE",
				Instrument: "EarthCARE",
				Level:      earthcareSeriesLevel(seriesID, title),
				Product:    seriesID,
				Cadence:    "event",
				Metadata: map[string]string{
					"official_id":     seriesID,
					"stac_collection": seriesID,
					"title":           title,
					"distributor":     "ESA MAAP",
					"version_info":    propertyString(feature.Properties, "versionInfo"),
					"access_class":    earthcareAccessClass(seriesID, title),
				},
			})
			continue
		}
		for _, productType := range productTypes {
			out = append(out, model.Collection{
				ID:         "earthcare:" + seriesID + ":" + productType,
				SourceID:   "earthcare",
				Satellite:  "EarthCARE",
				Instrument: earthcareInstrument(productType),
				Level:      earthcareProductLevel(productType),
				Product:    productType,
				Cadence:    "event",
				Metadata: map[string]string{
					"official_id":                productType,
					"stac_collection":            seriesID,
					"product_type":               productType,
					"official_documentation_url": earthcareDocumentation(feature.Properties, productType),
					"title":                      title + " · " + productType,
					"distributor":                "ESA MAAP",
					"series_title":               title,
					"version_info":               propertyString(feature.Properties, "versionInfo"),
					"access_class":               earthcareAccessClass(seriesID, title),
				},
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Metadata["stac_collection"] == out[j].Metadata["stac_collection"] {
			return out[i].Product < out[j].Product
		}
		return out[i].Metadata["stac_collection"] < out[j].Metadata["stac_collection"]
	})
	p.catalog = append(out, jaxaCollections()...)
	p.catalogTime = time.Now()
	return append([]model.Collection(nil), p.catalog...), nil
}

func earthcareDocumentation(properties map[string]any, productType string) string {
	links, _ := properties["links"].(map[string]any)
	described, _ := links["describedby"].([]any)
	parts := strings.FieldsFunc(productType, func(c rune) bool { return c == '_' })
	if len(parts) < 3 {
		return ""
	}
	instrument := map[string]string{"ATL": "ATLID", "CPR": "CPR", "MSI": "MSI", "BBR": "BBR"}[parts[0]]
	required := []string{}
	if instrument != "" {
		required = append(required, instrument)
	} else {
		for _, code := range parts[0] {
			if name := map[rune]string{'A': "ATLID", 'C': "CPR", 'M': "MSI", 'B': "BBR"}[code]; name != "" {
				required = append(required, name)
			}
		}
	}
	for _, entry := range described {
		item, _ := entry.(map[string]any)
		title := strings.ToUpper(propertyString(item, "title"))
		if !strings.Contains(title, "PRODUCT DEFINITION") {
			continue
		}
		if strings.HasPrefix(parts[len(parts)-1], "1") {
			if instrument != "" && strings.Contains(title, instrument) && strings.Contains(title, "LEVEL 1") {
				return propertyString(item, "href")
			}
		} else if strings.Contains(title, " "+parts[1]+" ") && strings.Contains(title, "LEVEL "+parts[len(parts)-1]) {
			matched := len(required) > 0
			for _, name := range required {
				if !strings.Contains(title, name) {
					matched = false
				}
			}
			if matched {
				return propertyString(item, "href")
			}
		}
	}
	return ""
}

type stacPage struct {
	NumberMatched  int           `json:"numberMatched"`
	NumberReturned int           `json:"numberReturned"`
	Features       []stacFeature `json:"features"`
	Links          []stacLink    `json:"links"`
}

type stacFeature struct {
	ID         string                    `json:"id"`
	Collection string                    `json:"collection"`
	Properties map[string]any            `json:"properties"`
	Assets     map[string]map[string]any `json:"assets"`
}

type stacLink struct {
	Rel  string `json:"rel"`
	Href string `json:"href"`
}

func (p *Provider) Search(ctx context.Context, q model.Query) ([]model.Granule, error) {
	if err := provider.ValidateQuery(q); err != nil {
		return nil, err
	}
	catalogKey, ok := strings.CutPrefix(q.CollectionID, "earthcare:")
	if !ok {
		return nil, provider.ErrUnsupportedCollection
	}
	series, productType, _ := strings.Cut(catalogKey, ":")
	if series == jaxaSeries {
		return p.searchJAXA(ctx, q, productType)
	}
	collections, err := p.searchCollections(ctx, q.CollectionID, series, q.RelatedCollections)
	if err != nil {
		return nil, err
	}
	seriesIDs := make([]string, 0, len(collections))
	for id := range collections {
		seriesIDs = append(seriesIDs, id)
	}
	sort.Strings(seriesIDs)

	values := url.Values{
		"collections": {strings.Join(seriesIDs, ",")},
		"datetime":    {q.Start.UTC().Format(time.RFC3339) + "/" + q.End.UTC().Format(time.RFC3339)},
		"limit":       {"1000"},
		"fields":      {searchFields},
	}
	if productType != "" {
		values.Set("filter", "productType = '"+productType+"'")
	}
	nextURL := catalogBase + "/search?" + values.Encode()
	out := make([]model.Granule, 0, 1024)
	type assetIdentity struct {
		item, name, url, etag, mediaType string
		size                             int64
	}
	seen := make(map[assetIdentity]bool)
	for pageNumber := 0; nextURL != "" && pageNumber < 1000; pageNumber++ {
		resp, err := p.getMAAP(ctx, nextURL)
		if err != nil {
			return nil, err
		}
		var page stacPage
		decodeErr := json.NewDecoder(resp.Body).Decode(&page)
		_ = resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			return nil, fmt.Errorf("ESA MAAP STAC search returned HTTP %d", resp.StatusCode)
		}
		if decodeErr != nil {
			return nil, fmt.Errorf("decode ESA MAAP STAC search: %w", decodeErr)
		}
		for _, feature := range page.Features {
			key := q.CollectionID
			if len(collections) > 1 {
				var known bool
				key, known = collections[feature.Collection]
				if !known {
					return nil, fmt.Errorf("ESA MAAP search returned an unrequested collection %q", feature.Collection)
				}
			}
			granule, ok := featureGranule(feature, key)
			if !ok || !granule.End.After(q.Start) || !granule.Start.Before(q.End) ||
				(q.BaselineMode == "stable" && (len(q.AllowedBaselines) == 0 || q.BaselineSchedule.CodeAt(granule.Start.UTC().Format(time.DateOnly)) != processingBaseline(granule))) ||
				(q.ProcessingBaseline != "" && processingBaseline(granule) != q.ProcessingBaseline) ||
				(len(q.AllowedBaselines) > 0 && !slices.Contains(q.AllowedBaselines, processingBaseline(granule))) ||
				(q.ProcessingVersion != "" && granule.Metadata["processing_version"] != q.ProcessingVersion) {
				continue
			}
			if len(collections) > 1 {
				assets := granule.Assets[:0]
				for _, asset := range granule.Assets {
					id := assetIdentity{granule.ID, asset.Name, asset.URL, asset.ETag, asset.MediaType, asset.Size}
					if !seen[id] {
						assets = append(assets, asset)
						seen[id] = true
					}
				}
				granule.Assets = assets
			}
			if len(granule.Assets) > 0 {
				out = append(out, granule)
			}
		}
		nextURL = nextLink(page.Links)
		if page.NumberReturned == 0 {
			break
		}
	}
	// An alternative baseline can arrive on a later page. Old queued
	// requests with an empty mode retain their original all-matching policy.
	if q.BaselineMode == "latest" {
		best := map[string]string{}
		for _, g := range out {
			k := maapbaseline.Observation(g.Start, g.ID)
			best[k] = maapbaseline.Pick(q.AllowedBaselines, []string{best[k], processingBaseline(g)})
		}
		out = slices.DeleteFunc(out, func(g model.Granule) bool {
			return processingBaseline(g) != best[maapbaseline.Observation(g.Start, g.ID)]
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out, nil
}

func (p *Provider) searchCollections(ctx context.Context, requested, series string, related bool) (map[string]string, error) {
	catalogue, err := p.Collections(ctx)
	if err != nil {
		return nil, err
	}
	family := CollectionFamily(requested)
	if related && family == "" {
		return nil, provider.ErrUnsupportedCollection
	}
	result := make(map[string]string)
	for _, collection := range catalogue {
		if collection.ID == requested || (related && CollectionFamily(collection.ID) == family) {
			result[collection.Metadata["stac_collection"]] = collection.ID
		}
	}
	if result[series] != requested {
		return nil, provider.ErrUnsupportedCollection
	}
	return result, nil
}

func processingBaseline(granule model.Granule) string {
	if channel, baseline := earthcarearchive.FileEdition(strings.TrimPrefix(granule.ID, "earthcare:")); channel == earthcarearchive.MAAP {
		return baseline
	}
	return granule.Metadata["version"]
}

func featureGranule(feature stacFeature, collectionID string) (model.Granule, bool) {
	start, ok := propertyTime(feature.Properties, "start_datetime", "datetime")
	if !ok {
		return model.Granule{}, false
	}
	end, ok := propertyTime(feature.Properties, "end_datetime")
	if !ok {
		end = start
	}
	assets := scienceAssets(feature.Assets)
	if len(assets) == 0 {
		return model.Granule{}, false
	}
	return model.Granule{
		ID:           "earthcare:" + feature.ID,
		SourceID:     "earthcare",
		CollectionID: collectionID,
		Start:        start,
		End:          end,
		Assets:       assets,
		Metadata: map[string]string{
			"stac_collection":     feature.Collection,
			"product_type":        propertyString(feature.Properties, "product:type"),
			"processing_level":    propertyString(feature.Properties, "processing:level"),
			"version":             propertyString(feature.Properties, "version"),
			"processing_baseline": propertyString(feature.Properties, "version"),
			"absolute_orbit":      propertyNumberString(feature.Properties, "sat:absolute_orbit"),
		},
	}, true
}

func scienceAssets(raw map[string]map[string]any) []model.Asset {
	assets := make([]model.Asset, 0, len(raw))
	archives := make([]model.Asset, 0, 1)
	hasIndividual := false
	for key, item := range raw {
		href := anyString(item["href"])
		if !strings.HasPrefix(href, "https://") || !hasRole(item["roles"], "data") {
			continue
		}
		name := anyString(item["file:local_path"])
		if name == "" {
			name = anyString(item["title"])
		}
		if name == "" {
			name = path.Base(href)
		}
		archive := hasRole(item["roles"], "archive")
		// Filtering out a sidecar must not trigger a download of the full ZIP.
		hasIndividual = hasIndividual || !archive
		if sourceaccess.ExcludedEarthCAREAsset(name, href, anyString(item["type"])) {
			continue
		}
		asset := model.Asset{
			ID:        key,
			Name:      name,
			URL:       href,
			AuthRef:   "earthcare",
			Size:      anyInt64(item["file:size"]),
			MediaType: anyString(item["type"]),
		}
		if archive {
			archives = append(archives, asset)
		} else {
			assets = append(assets, asset)
		}
	}
	if !hasIndividual {
		assets = append(assets, archives...)
	}
	sort.Slice(assets, func(i, j int) bool { return assets[i].Name < assets[j].Name })
	return assets
}

func earthcareProductTypes(properties map[string]any) []string {
	raw, ok := properties["categories"].([]any)
	if !ok {
		return nil
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, 16)
	for _, value := range raw {
		category, ok := value.(map[string]any)
		if !ok {
			continue
		}
		term := anyString(category["term"])
		if !strings.HasSuffix(term, "/productType") {
			continue
		}
		label := anyString(category["label"])
		if label == "" {
			continue
		}
		if _, exists := seen[label]; exists {
			continue
		}
		seen[label] = struct{}{}
		out = append(out, label)
	}
	sort.Strings(out)
	return out
}

func earthcareInstrument(productType string) string {
	upper := strings.ToUpper(productType)
	switch {
	case strings.HasPrefix(upper, "AUX_"):
		return "Auxiliary"
	case upper == "MPL_ORBSCT":
		return "Orbit"
	case strings.HasPrefix(upper, "ATL"):
		return "ATLID"
	case strings.HasPrefix(upper, "CPR"):
		return "CPR"
	case strings.HasPrefix(upper, "MSI"):
		return "MSI"
	case strings.HasPrefix(upper, "BBR"):
		return "BBR"
	default:
		return "Synergy"
	}
}

func earthcareProductLevel(productType string) string {
	upper := strings.ToUpper(productType)
	for _, level := range []string{"L0", "1A", "1B", "1C", "1D", "2A", "2B", "3"} {
		if strings.HasSuffix(upper, "_"+level) {
			if strings.HasPrefix(level, "L") {
				return level
			}
			return "L" + level
		}
	}
	return ""
}

func earthcareSeriesLevel(seriesID, title string) string {
	upper := strings.ToUpper(seriesID + " " + title)
	switch {
	case strings.Contains(upper, "L0") && strings.Contains(upper, "L1"):
		return "L0/L1"
	case strings.Contains(upper, "L1D"):
		return "L1D"
	case strings.Contains(upper, "L1"):
		return "L1"
	case strings.Contains(upper, "L2"):
		return "L2"
	case strings.Contains(upper, "ORBIT"):
		return "orbit"
	case strings.Contains(upper, "AUX"):
		return "aux"
	default:
		return ""
	}
}

func earthcareAccessClass(seriesID, title string) string {
	upper := strings.ToUpper(seriesID + " " + title)
	switch {
	case strings.Contains(upper, "INSTCHECKED"), strings.Contains(upper, "CAL/VAL"):
		return "calval"
	case strings.Contains(upper, "PRODUCTS_MAAP"), strings.Contains(upper, "COMMISSIONING"):
		return "commissioning"
	default:
		return "open"
	}
}

func nextLink(links []stacLink) string {
	for _, link := range links {
		if link.Rel == "next" && strings.HasPrefix(link.Href, "https://catalog.maap.eo.esa.int/") {
			return link.Href
		}
	}
	return ""
}

func propertyTime(properties map[string]any, keys ...string) (time.Time, bool) {
	for _, key := range keys {
		if value := propertyString(properties, key); value != "" {
			parsed, err := time.Parse(time.RFC3339Nano, value)
			if err == nil {
				return parsed.UTC(), true
			}
		}
	}
	return time.Time{}, false
}

func propertyString(properties map[string]any, key string) string {
	return anyString(properties[key])
}

func propertyNumberString(properties map[string]any, key string) string {
	switch value := properties[key].(type) {
	case float64:
		return strconv.FormatFloat(value, 'f', -1, 64)
	case json.Number:
		return value.String()
	default:
		return anyString(value)
	}
}

func anyString(value any) string {
	text, _ := value.(string)
	return strings.TrimSpace(text)
}

func anyInt64(value any) int64 {
	switch number := value.(type) {
	case float64:
		return int64(number)
	case json.Number:
		parsed, _ := number.Int64()
		return parsed
	case string:
		parsed, _ := strconv.ParseInt(number, 10, 64)
		return parsed
	default:
		return 0
	}
}

func hasRole(value any, role string) bool {
	roles, ok := value.([]any)
	if !ok {
		return false
	}
	for _, candidate := range roles {
		if anyString(candidate) == role {
			return true
		}
	}
	return false
}

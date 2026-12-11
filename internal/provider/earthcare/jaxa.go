package earthcare

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
)

const (
	jaxaSeries      = "GPortal"
	jaxaCatalog     = "https://csw.gportal.jaxa.jp/csw"
	jaxaDatasetList = "https://img.gportal.jaxa.jp/upload/COMMON/G-Portal_datasetID_list.pdf"
)

type jaxaDataset struct {
	id, code string
}

// Dataset IDs come from G-Portal's EarthCARE dataset list. Use canonical
// product codes where the English and Japanese labels differ.
var jaxaDatasets = []jaxaDataset{
	{"16001000", "CPR_NOM_1B"},
	{"16002000", "CPR_ECO_2A"}, {"16002001", "CPR_CLP_2A"}, {"16002002", "CPR_FMR_2A"},
	{"16002003", "CPR_CD__2A"}, {"16002004", "CPR_TC__2A"}, {"16002005", "CPR_CLD_2A"},
	{"16011000", "ATL_NOM_1B"}, {"16012000", "ATL_CLA_2A"}, {"16012001", "ATL_FM__2A"},
	{"16012002", "ATL_AER_2A"}, {"16012003", "ATL_EBD_2A"}, {"16012004", "ATL_TC__2A"},
	{"16012005", "ATL_ICE_2A"}, {"16012006", "ATL_CTH_2A"}, {"16012007", "ATL_ALD_2A"},
	{"16021000", "MSI_NOM_1B"}, {"16021001", "MSI_RGR_1C"}, {"16022000", "MSI_CLP_2A"},
	{"16022001", "MSI_CM__2A"}, {"16022002", "MSI_COP_2A"}, {"16022003", "MSI_AOT_2A"},
	{"16031000", "BBR_NOM_1B"}, {"16042000", "AC__CLP_2B"}, {"16042001", "AC__TC__2B"},
	{"16052000", "ACM_CLP_2B"}, {"16052001", "ACM_RT__2B"}, {"16052002", "ACM_CAP_2B"},
	{"16052003", "ACM_COM_2B"}, {"16062000", "ALL_RAD_2B"}, {"16062001", "ALL_DF__2B"},
	{"16062002", "ALL_3D__2B"}, {"16072000", "AM__CTH_2B"}, {"16072001", "AM__ACD_2B"},
	{"16082000", "AM__MO__2B"}, {"16082001", "BMA_FLX_2B"}, {"16092000", "BM__RAD_2B"},
	{"16101000", "AUX_JSG_1D"}, {"16104000", "AUX__2D"}, {"16104001", "AUX__3D"},
}

func jaxaCollections() []model.Collection {
	out := make([]model.Collection, 0, len(jaxaDatasets))
	for _, dataset := range jaxaDatasets {
		level := earthcareProductLevel(dataset.code)
		if dataset.code == "AUX__2D" || dataset.code == "AUX__3D" {
			level = "AUX"
		}
		out = append(out, model.Collection{
			ID: sourceaccess.JAXACollectionPrefix + dataset.code, SourceID: "earthcare",
			Satellite: "EarthCARE", Instrument: earthcareInstrument(dataset.code), Level: level,
			Product: dataset.code, Cadence: "event",
			Metadata: map[string]string{
				"official_id": dataset.id, "product_type": dataset.code, "distributor": "JAXA G-Portal",
				"catalog_source": "JAXA G-Portal CSW", "official_documentation_url": jaxaDatasetList,
				"title": dataset.code + " · JAXA G-Portal",
			},
		})
	}
	return out
}

type jaxaRecord struct {
	Identifier string `json:"identifier"`
	Start      string `json:"beginPosition"`
	End        string `json:"endPosition"`
	Product    struct {
		FileName string      `json:"fileName"`
		Size     json.Number `json:"size"`
		Version  string      `json:"version"`
	} `json:"product"`
	Details struct {
		ProcessingSystem string `json:"EC_processingSystem"`
		OrbitFrame       string `json:"EC_FrameID"`
	} `json:"gpp"`
	Orbit string `json:"lastOrbitNumber"`
}

type jaxaPage struct {
	Properties struct {
		Matched int `json:"numberOfRecordsMatched"`
	} `json:"properties"`
	Features []struct {
		Properties jaxaRecord `json:"properties"`
	} `json:"features"`
}

func (p *Provider) searchJAXA(ctx context.Context, q model.Query, product string) ([]model.Granule, error) {
	var datasetID string
	for _, dataset := range jaxaDatasets {
		if dataset.code == product {
			datasetID = dataset.id
			break
		}
	}
	if datasetID == "" {
		return nil, provider.ErrUnsupportedCollection
	}
	// CSW filters on observation start. Look back a frame to include granules
	// that overlap the beginning of the requested interval.
	args := url.Values{
		"service": {"CSW"}, "version": {"3.0.0"}, "request": {"GetRecords"},
		"outputFormat": {"application/json"}, "datasetId": {datasetID}, "count": {"500"},
		"startTime": {q.Start.UTC().Add(-30 * time.Minute).Format(time.RFC3339)},
		"endTime":   {q.End.UTC().Format(time.RFC3339)},
	}
	var granules []model.Granule
	seen := make(map[string]bool)
	for start, page := 1, 0; page < 1000; page++ {
		args.Set("startIndex", strconv.Itoa(start))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, jaxaCatalog+"?"+args.Encode(), nil)
		if err != nil {
			return nil, err
		}
		resp, err := p.client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("JAXA G-Portal CSW: %w", err)
		}
		var result jaxaPage
		decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&result)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("JAXA G-Portal CSW returned HTTP %d", resp.StatusCode)
		}
		if decodeErr != nil || result.Features == nil {
			return nil, fmt.Errorf("invalid JAXA G-Portal CSW response")
		}
		for _, item := range result.Features {
			g, ok := jaxaGranule(item.Properties, q.CollectionID)
			if !ok || !g.End.After(q.Start) || !g.Start.Before(q.End) || seen[g.ID] ||
				(q.ProcessingBaseline != "" && g.Metadata["processing_baseline"] != q.ProcessingBaseline) {
				continue
			}
			seen[g.ID] = true
			granules = append(granules, g)
		}
		start += len(result.Features)
		if start > result.Properties.Matched {
			sort.Slice(granules, func(i, j int) bool { return granules[i].Start.Before(granules[j].Start) })
			return granules, nil
		}
		if len(result.Features) == 0 {
			return nil, fmt.Errorf("incomplete JAXA G-Portal CSW pagination")
		}
	}
	return nil, fmt.Errorf("JAXA G-Portal CSW pagination limit reached")
}

func jaxaGranule(record jaxaRecord, key string) (model.Granule, bool) {
	location, ok := strings.CutPrefix(record.Product.FileName, "product.gportal.jaxa.jp:/products/Standard/EarthCARE/")
	if !ok || record.Identifier == "" {
		return model.Granule{}, false
	}
	target := url.URL{Scheme: "sftp", Host: sourceaccess.JAXASFTPHost, Path: "/product/Standard/EarthCARE/" + location}
	name := path.Base(location)
	if !sourceaccess.IsJAXAAssetURL(&target) || strings.TrimSuffix(name, path.Ext(name)) != record.Identifier {
		return model.Granule{}, false
	}
	start, startErr := jaxaTime(record.Start)
	end, endErr := jaxaTime(record.End)
	size, sizeErr := record.Product.Size.Int64()
	if startErr != nil || endErr != nil || !end.After(start) || sizeErr != nil || size <= 0 {
		return model.Granule{}, false
	}
	baseline := strings.ToUpper(strings.TrimPrefix(record.Product.Version, "v"))
	media := "application/x-hdf5"
	if strings.EqualFold(path.Ext(name), ".zip") {
		media = "application/zip"
	}
	return model.Granule{
		ID: "earthcare:gportal:" + record.Identifier, SourceID: "earthcare", CollectionID: key,
		Start: start, End: end,
		Assets: []model.Asset{{ID: name, Name: name, URL: target.String(), Size: size, AuthRef: "earthcare", MediaType: media}},
		Metadata: map[string]string{
			"distributor": "JAXA G-Portal", "processor": record.Details.ProcessingSystem,
			"processing_baseline": baseline, "processing_version": record.Product.Version,
			"orbit": record.Orbit, "frame": record.Details.OrbitFrame,
		},
	}, true
}

func jaxaTime(value string) (time.Time, error) {
	if at, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return at.UTC(), nil
	}
	return time.Parse("2006-01-02T15:04:05", value)
}

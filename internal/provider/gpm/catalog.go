package gpm

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

type collectionSpec struct {
	instrument, level, cadence string
}

// GPM Core Observatory and operational IMERG collections published by GES DISC.
// CMR supplies the concept ID, versions and coverage for each short name. An
// orbital file's nominal duration is deliberately represented as "event".
var collections = map[string]collectionSpec{
	"GPM_1AGMI":                 {"GMI", "L1A", "event"},
	"GPM_1BGMI":                 {"GMI", "L1B", "event"},
	"GPM_1CGPMGMI":              {"GMI", "L1C", "event"},
	"GPM_1CGPMGMI_R":            {"GMI", "L1C", "event"},
	"GPM_BASEGPMGMI":            {"GMI", "L1BASE", "event"},
	"GPM_BASEGPMGMI_RSS":        {"GMI", "L1BASE", "event"},
	"GPM_BASEGPMGMI_XCAL":       {"GMI", "L1BASE", "event"},
	"GPM_PRL1KA":                {"DPR", "L1B", "event"},
	"GPM_PRL1KU":                {"DPR", "L1B", "event"},
	"GPM_2ADPR":                 {"DPR", "L2A", "event"},
	"GPM_2ADPRENV":              {"DPR", "L2A", "event"},
	"GPM_2AKa":                  {"DPR", "L2A", "event"},
	"GPM_2AKaENV":               {"DPR", "L2A", "event"},
	"GPM_2AKu":                  {"DPR", "L2A", "event"},
	"GPM_2AKuENV":               {"DPR", "L2A", "event"},
	"GPM_2AGPROFGPMGMI":         {"GMI", "L2A", "event"},
	"GPM_2AGPROFGPMGMI_CLIM":    {"GMI", "L2A", "event"},
	"GPM_2BCMB":                 {"DPR + GMI", "L2B", "event"},
	"GPM_2HCSH":                 {"DPR + GMI", "L2", "event"},
	"GPM_2HSLH":                 {"DPR", "L2", "event"},
	"GPM_3CMB":                  {"DPR + GMI", "L3", "monthly"},
	"GPM_3CMB_DAY":              {"DPR + GMI", "L3", "daily"},
	"GPM_3DPR":                  {"DPR", "L3", "monthly"},
	"GPM_3DPRD":                 {"DPR", "L3", "daily"},
	"GPM_3DPR_ASC":              {"DPR", "L3", "daily"},
	"GPM_3DPR_DES":              {"DPR", "L3", "daily"},
	"GPM_3GCSH":                 {"DPR + GMI", "L3", "event"},
	"GPM_3GPROFGPMGMI":          {"GMI", "L3", "monthly"},
	"GPM_3GPROFGPMGMI_CLIM":     {"GMI", "L3", "monthly"},
	"GPM_3GPROFGPMGMI_DAY":      {"GMI", "L3", "daily"},
	"GPM_3GPROFGPMGMI_DAY_CLIM": {"GMI", "L3", "daily"},
	"GPM_3GSLH":                 {"DPR", "L3", "event"},
	"GPM_3HCSH":                 {"DPR + GMI", "L3", "monthly"},
	"GPM_3HSLH":                 {"DPR", "L3", "monthly"},
	"GPM_3HSLH_DAY":             {"DPR", "L3", "daily"},
	"GPM_3IMERGDE":              {"IMERG", "L3", "daily"},
	"GPM_3IMERGDF":              {"IMERG", "L3", "daily"},
	"GPM_3IMERGDL":              {"IMERG", "L3", "daily"},
	"GPM_3IMERGHH":              {"IMERG", "L3", "30m"},
	"GPM_3IMERGHHE":             {"IMERG", "L3", "30m"},
	"GPM_3IMERGHHL":             {"IMERG", "L3", "30m"},
	"GPM_3IMERGM":               {"IMERG", "L3", "monthly"},
}

type cmrCollection struct {
	ID           string `json:"id"`
	ShortName    string `json:"short_name"`
	Version      string `json:"version_id"`
	Title        string `json:"dataset_id"`
	Description  string `json:"summary"`
	TimeStart    string `json:"time_start"`
	TimeEnd      string `json:"time_end"`
	GranuleCount int64  `json:"granule_count"`
	Online       bool   `json:"online_access_flag"`
}

func (p *Provider) Collections(ctx context.Context) ([]model.Collection, error) {
	names := make([]string, 0, len(collections))
	for name := range collections {
		names = append(names, name)
	}
	sort.Strings(names)
	values := url.Values{
		"provider":               {"GES_DISC"},
		"short_name[]":           names,
		"has_granules":           {"true"},
		"include_granule_counts": {"true"},
	}
	items, err := searchCMR[cmrCollection](ctx, p.client, "collections", values)
	if err != nil {
		return nil, err
	}
	out := make([]model.Collection, 0, len(items))
	for _, item := range items {
		spec, ok := collections[item.ShortName]
		if !ok || !item.Online || item.Version == "" || !collectionID.MatchString(item.ID) {
			continue
		}
		satellite, area := "GPM", "SWATH"
		documentation := "https://gpm.nasa.gov/data/directory"
		switch {
		case spec.instrument == "IMERG":
			satellite, area = "IMERG", "GLOBAL"
			documentation = "https://gpm.nasa.gov/data/imerg"
		case spec.level == "L3":
			area = "GRID"
		}
		out = append(out, model.Collection{
			ID:         "gpm:" + item.ID,
			SourceID:   "gpm",
			Satellite:  satellite,
			Instrument: spec.instrument,
			Level:      spec.level,
			Product:    item.ShortName,
			Cadence:    spec.cadence,
			Metadata: map[string]string{
				"concept_id":                 item.ID,
				"version":                    item.Version,
				"title":                      item.Title,
				"description":                item.Description,
				"area_type":                  area,
				"time_start":                 item.TimeStart,
				"time_end":                   item.TimeEnd,
				"product_count":              strconv.FormatInt(item.GranuleCount, 10),
				"official_documentation_url": documentation,
			},
		})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("CMR returned no online GPM collections")
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Product != out[j].Product {
			return out[i].Product < out[j].Product
		}
		return out[i].Metadata["version"] < out[j].Metadata["version"]
	})
	return out, nil
}

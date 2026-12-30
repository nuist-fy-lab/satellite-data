package sentinel

import (
	"fmt"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

const documentationRoot = "https://documentation.dataspace.copernicus.eu/Data/SentinelMissions/"

type missionSpec struct {
	number    string
	platforms []string
	products  []productSpec
}

type productSpec struct {
	code, instrument, level, title, resolution string
	cadence                                    string
}

// The catalogue uses CDSE product types, grouped by mission. Sentinel-1 types
// span acquisition modes and product classes, so use the documented name field
// for each product family. Platform lists follow the operational constellations.
var missions = []missionSpec{
	{number: "1", platforms: []string{"S1C", "S1D"}, products: []productSpec{
		{code: "RAW", instrument: "C-SAR", level: "L0", title: "Raw radar measurements"},
		{code: "GRD", instrument: "C-SAR", level: "L1", title: "Ground range detected radar imagery"},
		{code: "SLC", instrument: "C-SAR", level: "L1", title: "Single look complex radar imagery"},
		{code: "OCN", instrument: "C-SAR", level: "L2", title: "Ocean wind, swell and radial velocity"},
	}},
	{number: "2", platforms: []string{"S2A", "S2B", "S2C"}, products: []productSpec{
		{code: "S2MSI1C", instrument: "MSI", level: "L1C", title: "Top-of-atmosphere reflectance", resolution: "10 / 20 / 60 m"},
		{code: "S2MSI2A", instrument: "MSI", level: "L2A", title: "Bottom-of-atmosphere reflectance", resolution: "10 / 20 / 60 m"},
	}},
	{number: "3", platforms: []string{"S3A", "S3B"}, products: []productSpec{
		{code: "OL_1_EFR___", instrument: "OLCI", level: "L1B", title: "Full-resolution top-of-atmosphere radiance", resolution: "300 m"},
		{code: "OL_1_ERR___", instrument: "OLCI", level: "L1B", title: "Reduced-resolution top-of-atmosphere radiance", resolution: "1.2 km"},
		{code: "OL_2_LFR___", instrument: "OLCI", level: "L2", title: "Full-resolution land colour", resolution: "300 m"},
		{code: "OL_2_LRR___", instrument: "OLCI", level: "L2", title: "Reduced-resolution land colour", resolution: "1.2 km"},
		{code: "OL_2_WFR___", instrument: "OLCI", level: "L2", title: "Full-resolution water colour", resolution: "300 m"},
		{code: "OL_2_WRR___", instrument: "OLCI", level: "L2", title: "Reduced-resolution water colour", resolution: "1.2 km"},
		{code: "SL_1_RBT___", instrument: "SLSTR", level: "L1B", title: "Top-of-atmosphere radiances and brightness temperatures", resolution: "500 m / 1 km"},
		{code: "SL_2_LST___", instrument: "SLSTR", level: "L2", title: "Land surface temperature", resolution: "1 km"},
		{code: "SL_2_WST___", instrument: "SLSTR", level: "L2", title: "Sea surface temperature", resolution: "1 km"},
		{code: "SL_2_FRP___", instrument: "SLSTR", level: "L2", title: "Fire radiative power"},
		{code: "SL_2_AOD___", instrument: "SLSTR", level: "L2", title: "Aerosol optical depth"},
		{code: "SR_1_SRA_A_", instrument: "SRAL", level: "L1B", title: "SAR altimetry waveforms"},
		{code: "SR_2_LAN_HY", instrument: "SRAL", level: "L2", title: "Inland water altimetry"},
		{code: "SR_2_LAN_LI", instrument: "SRAL", level: "L2", title: "Land ice altimetry"},
		{code: "SR_2_LAN_SI", instrument: "SRAL", level: "L2", title: "Sea ice altimetry"},
		{code: "SR_2_WAT___", instrument: "SRAL", level: "L2", title: "Ocean altimetry"},
		{code: "SY_2_SYN___", instrument: "OLCI + SLSTR", level: "L2", title: "Surface reflectance and aerosols", resolution: "300 m"},
		{code: "SY_2_AOD___", instrument: "OLCI + SLSTR", level: "L2", title: "Synergy aerosol optical depth"},
		{code: "SY_2_VGP___", instrument: "OLCI + SLSTR", level: "L2", title: "VEGETATION-like reflectance granules"},
		{code: "SY_2_VG1___", instrument: "OLCI + SLSTR", level: "L2", title: "VEGETATION-like daily synthesis", cadence: "1d"},
		{code: "SY_2_V10___", instrument: "OLCI + SLSTR", level: "L2", title: "VEGETATION-like 10-day synthesis", cadence: "10d"},
	}},
	{number: "5P", platforms: []string{"S5P"}, products: tropomiProducts()},
	{number: "6", platforms: []string{"S6A", "S6B"}, products: []productSpec{
		{code: "P4_1B_LR_____", instrument: "Poseidon-4", level: "L1B", title: "Low-resolution altimetry waveforms"},
		{code: "P4_2__LR_____", instrument: "Poseidon-4", level: "L2", title: "Low-resolution ocean altimetry"},
		{code: "MW_2__AMR____", instrument: "AMR-C", level: "L2", title: "Microwave radiometer geophysical retrievals"},
	}},
}

func tropomiProducts() []productSpec {
	var products []productSpec
	for band := 1; band <= 8; band++ {
		products = append(products, productSpec{
			code: fmt.Sprintf("L1B_RA_BD%d", band), instrument: "TROPOMI", level: "L1B",
			title: fmt.Sprintf("Radiance band %d", band),
		})
	}
	return append(products,
		productSpec{code: "L1B_IR_SIR", instrument: "TROPOMI", level: "L1B", title: "SWIR solar irradiance"},
		productSpec{code: "L1B_IR_UVN", instrument: "TROPOMI", level: "L1B", title: "UVN solar irradiance"},
		productSpec{code: "L2__AER_AI", instrument: "TROPOMI", level: "L2", title: "UV absorbing aerosol index"},
		productSpec{code: "L2__AER_LH", instrument: "TROPOMI", level: "L2", title: "Aerosol layer height"},
		productSpec{code: "L2__CH4___", instrument: "TROPOMI", level: "L2", title: "Methane total column"},
		productSpec{code: "L2__CLOUD_", instrument: "TROPOMI", level: "L2", title: "Cloud properties"},
		productSpec{code: "L2__CO____", instrument: "TROPOMI", level: "L2", title: "Carbon monoxide total column"},
		productSpec{code: "L2__HCHO__", instrument: "TROPOMI", level: "L2", title: "Formaldehyde tropospheric column"},
		productSpec{code: "L2__NO2___", instrument: "TROPOMI", level: "L2", title: "Nitrogen dioxide total and tropospheric columns"},
		productSpec{code: "L2__O3____", instrument: "TROPOMI", level: "L2", title: "Ozone total column"},
		productSpec{code: "L2__O3_TCL", instrument: "TROPOMI", level: "L2C", title: "Ozone tropospheric column"},
		productSpec{code: "L2__O3__PR", instrument: "TROPOMI", level: "L2", title: "Ozone profile"},
		productSpec{code: "L2__SO2___", instrument: "TROPOMI", level: "L2", title: "Sulfur dioxide total column"},
	)
}

func findProduct(id string) (missionSpec, productSpec, bool) {
	for _, mission := range missions {
		for _, product := range mission.products {
			if mission.collectionID(product) == id {
				return mission, product, true
			}
		}
	}
	return missionSpec{}, productSpec{}, false
}

func (m missionSpec) collectionID(product productSpec) string {
	return "sentinel:" + m.number + ":" + product.code
}

func (m missionSpec) collection(product productSpec) model.Collection {
	area := "SWATH"
	switch {
	case m.number == "2":
		area = "TILE"
	case product.instrument == "SRAL" || m.number == "6":
		area = "ORBIT"
	case product.cadence != "" || product.code == "L2__O3_TCL":
		area = "GRID"
	}
	cadence := product.cadence
	if cadence == "" {
		cadence = "event"
	}
	satellite := "Sentinel-" + m.number
	return model.Collection{
		ID:         m.collectionID(product),
		SourceID:   "sentinel",
		Satellite:  satellite,
		Instrument: product.instrument,
		Level:      product.level,
		Product:    product.code,
		Cadence:    cadence,
		Metadata: map[string]string{
			"official_id":                product.code,
			"title":                      satellite + " " + product.instrument + " · " + product.title,
			"area_type":                  area,
			"spatial_resolution":         product.resolution,
			"platforms":                  strings.Join(m.platforms, ", "),
			"version_status":             "per_file",
			"official_documentation_url": documentationRoot + "Sentinel" + m.number + ".html",
		},
	}
}

func (m missionSpec) includesPlatform(name string) bool {
	for _, platform := range m.platforms {
		if strings.HasPrefix(name, platform+"_") {
			return true
		}
	}
	return false
}

func (m missionSpec) filter(product productSpec) string {
	filter := "Collection/Name eq 'SENTINEL-" + m.number + "'"
	if m.number == "1" {
		filter += " and contains(Name,'_" + product.code + "')"
	} else {
		filter += " and Attributes/OData.CSC.StringAttribute/any(att:att/Name eq 'productType' and att/OData.CSC.StringAttribute/Value eq '" + product.code + "')"
	}
	platforms := make([]string, 0, len(m.platforms))
	for _, platform := range m.platforms {
		platforms = append(platforms, "startswith(Name,'"+platform+"_')")
	}
	return filter + " and (" + strings.Join(platforms, " or ") + ")"
}

func (p productSpec) lookback() time.Duration {
	switch {
	case p.code == "L2__O3_TCL":
		// Tropospheric ozone retrievals use multiple days of source observations.
		return 7 * 24 * time.Hour
	case p.cadence == "1d":
		return 24 * time.Hour
	case p.cadence == "10d":
		// A third dekad covers day 21 through the last day of the month.
		return 11 * 24 * time.Hour
	default:
		// Standard swath products are tiles, granules or single orbit segments.
		return 2 * time.Hour
	}
}

// Filter returns the catalogue condition that selects one product.
func Filter(collectionID string) (string, bool) {
	mission, product, ok := findProduct(collectionID)
	if !ok {
		return "", false
	}
	return mission.filter(product), true
}

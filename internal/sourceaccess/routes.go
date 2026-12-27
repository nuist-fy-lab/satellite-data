// Package sourceaccess describes download routes and their credential contracts.
package sourceaccess

import (
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
)

const (
	LAADSArchiveHost     = "ladsweb.modaps.eosdis.nasa.gov"
	LAADSCloudHost       = "data.laadsdaac.earthdatacloud.nasa.gov"
	GESDISCDataHost      = "data.gesdisc.earthdata.nasa.gov"
	CDSHost              = "cds.climate.copernicus.eu"
	ADSHost              = "ads.atmosphere.copernicus.eu"
	CDSEDownloadHost     = "download.dataspace.copernicus.eu"
	CDSEZipperHost       = "zipper.dataspace.copernicus.eu"
	MAAPCatalogHost      = "catalog.maap.eo.esa.int"
	JAXASFTPHost         = "sftp.gportal.jaxa.jp"
	JAXACredential       = "jaxa"
	JAXACollectionPrefix = "earthcare:GPortal:"
	JAXAAccessKey        = "earthcare:jaxa"
	MAAPAccessKey        = "earthcare:maap"
)

var jaxaAssetPath = regexp.MustCompile(`^/product/Standard/EarthCARE/(?:[A-Za-z0-9_+.()-]+/)+ECA_[A-Za-z0-9_]+\.(?:h5|H5|zip|ZIP)$`)

func IsJAXAAssetURL(u *url.URL) bool {
	return u != nil && u.Scheme == "sftp" && u.Hostname() == JAXASFTPHost &&
		(u.Port() == "" || u.Port() == "22") && u.User == nil && u.RawQuery == "" &&
		!u.ForceQuery && u.Fragment == "" && path.Clean(u.Path) == u.Path &&
		jaxaAssetPath.MatchString(u.Path) && !strings.Contains(u.Path, "//")
}

// IsEarthCAREHeader checks the actual filename and URL path. MAAP's asset
// keys can be interchanged between the HDF5 file and its XML sidecar.
func IsEarthCAREHeader(name, rawURL string) bool {
	if strings.EqualFold(path.Ext(strings.TrimSpace(name)), ".hdr") {
		return true
	}
	if rawURL == "" {
		return false
	}
	u, err := url.Parse(rawURL)
	return err == nil && strings.EqualFold(path.Ext(u.Path), ".hdr")
}

func EarthCAREAccessKey(collection string) string {
	if strings.HasPrefix(collection, JAXACollectionPrefix) {
		return JAXAAccessKey
	}
	return MAAPAccessKey
}

const cdseUUIDPattern = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`

var (
	cdseProductID   = regexp.MustCompile(`^` + cdseUUIDPattern + `$`)
	cdseProductPath = regexp.MustCompile(`^/odata/v1/Products\(` + cdseUUIDPattern + `\)/\$value$`)
)

func CDSEProductURL(id string) string {
	if !cdseProductID.MatchString(id) {
		return ""
	}
	return "https://" + CDSEDownloadHost + "/odata/v1/Products(" + id + ")/$value"
}

func IsCDSEProductURL(u *url.URL) bool {
	host := u.Hostname()
	return u.Scheme == "https" && u.User == nil && (u.Port() == "" || u.Port() == "443") &&
		(host == CDSEDownloadHost || host == CDSEZipperHost) && cdseProductPath.MatchString(u.Path) &&
		u.RawQuery == "" && u.Fragment == ""
}

type Endpoint struct {
	Name           string `json:"name"`
	Host           string `json:"host"`
	CredentialKind string `json:"credential_kind,omitempty"`
}

type Route struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Catalog         string     `json:"catalog"`
	CredentialKinds []string   `json:"credential_kinds,omitempty"`
	Downloads       []Endpoint `json:"downloads"`
}

var laadsDownloads = []Endpoint{
	{Name: "LAADS 原生归档", Host: LAADSArchiveHost, CredentialKind: "laads"},
	{Name: "LAADS Earthdata Cloud", Host: LAADSCloudHost, CredentialKind: "earthdata"},
}

var routes = []Route{
	singleRoute("goes", "GOES", "NOAA NODD · GCS", "NOAA NODD · GCS", "storage.googleapis.com", ""),
	singleRoute("himawari8", "Himawari-8", "NOAA NODD · S3", "NOAA NODD · S3", "noaa-himawari8.s3.amazonaws.com", ""),
	singleRoute("himawari9", "Himawari-9", "NOAA NODD · S3", "NOAA NODD · S3", "noaa-himawari9.s3.amazonaws.com", ""),
	{ID: "modis", Name: "MODIS", Catalog: "NASA CMR · LAADS", CredentialKinds: []string{"laads", "earthdata"}, Downloads: laadsDownloads},
	{ID: "viirs", Name: "VIIRS", Catalog: "NASA CMR · LAADS", CredentialKinds: []string{"laads", "earthdata"}, Downloads: laadsDownloads},
	singleRoute("mtg", "MTG", "EUMETSAT Data Store", "EUMETSAT Data Store", "api.eumetsat.int", "eumetsat"),
	singleRoute("iasi", "IASI / Metop", "EUMETSAT Data Store", "EUMETSAT Data Store", "api.eumetsat.int", "eumetsat"),
	singleRoute("iasi-ng", "IASI-NG / Metop-SG", "EUMETSAT Data Store", "EUMETSAT Data Store", "api.eumetsat.int", "eumetsat"),
	{ID: "earthcare", Name: "EarthCARE", Catalog: "ESA MAAP · STAC / JAXA G-Portal · CSW",
		CredentialKinds: []string{"earthcare", JAXACredential}, Downloads: []Endpoint{
			{Name: "ESA MAAP · HTTPS", Host: MAAPCatalogHost, CredentialKind: "earthcare"},
			{Name: "JAXA G-Portal · SFTP", Host: JAXASFTPHost, CredentialKind: JAXACredential},
		}},
	singleRoute("calipso", "CALIPSO", "NASA CMR · ASDC", "NASA ASDC", "data.asdc.earthdata.nasa.gov", "earthdata"),
	singleRoute("gpm", "GPM", "NASA CMR · GES DISC", "NASA GES DISC", GESDISCDataHost, "earthdata"),
	singleRoute("sentinel", "Copernicus Sentinel", "Copernicus Data Space · OData", "Copernicus Data Space", CDSEDownloadHost, "cdse"),
	singleRoute("cloudsat", "CloudSat", "CloudSat DPC · THREDDS", "CloudSat DPC · HTTPServer", "dpc-thredds.cira.colostate.edu", "cloudsat"),
	singleRoute("era5", "ERA5 / ERA5-Land", "Copernicus CDS · STAC", "Copernicus CDS · 按需生成", CDSHost, "cds"),
	singleRoute("cams", "CAMS EAC4", "Copernicus ADS · STAC", "Copernicus ADS · 按需生成", ADSHost, "ads"),
}

func singleRoute(id, name, catalog, download, host, kind string) Route {
	var kinds []string
	if kind != "" {
		kinds = []string{kind}
	}
	return Route{ID: id, Name: name, Catalog: catalog, CredentialKinds: kinds,
		Downloads: []Endpoint{{Name: download, Host: host, CredentialKind: kind}}}
}

func IDs() []string {
	ids := make([]string, 0, len(routes))
	for _, route := range routes {
		ids = append(ids, route.ID)
	}
	return ids
}

func ForSource(id string) (Route, bool) {
	if slices.Contains([]string{"goes16", "goes17", "goes18", "goes19"}, id) {
		id = "goes"
	}
	return ForRoute(id)
}

func ForRoute(id string) (Route, bool) {
	for _, route := range routes {
		if route.ID == id {
			route.CredentialKinds = slices.Clone(route.CredentialKinds)
			route.Downloads = slices.Clone(route.Downloads)
			return route, true
		}
	}
	return Route{}, false
}

func (r Route) DefaultCredentialKind() string {
	if len(r.CredentialKinds) > 0 {
		return r.CredentialKinds[0]
	}
	return ""
}

func (r Route) AcceptsCredential(kind string) bool {
	return slices.Contains(r.CredentialKinds, kind)
}

func (r Route) PreferredCredentialKind(host string) string {
	for _, endpoint := range r.Downloads {
		if endpoint.Host == host {
			return endpoint.CredentialKind
		}
	}
	return r.DefaultCredentialKind()
}

func AllowsHost(id, host string) bool {
	for _, route := range routes {
		if route.ID == id {
			return slices.ContainsFunc(route.Downloads, func(endpoint Endpoint) bool { return endpoint.Host == host })
		}
	}
	return false
}

// Package earthcarearchive defines the shared on-disk layout for EarthCARE.
package earthcarearchive

import (
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
)

const (
	MAAP           = "MAAP"
	JAXA           = "JAXA"
	unknownVersion = "Unknown"
)

var maapName = regexp.MustCompile(`^ECA_[EJ][A-Z]([A-Z]{2})(?:_|$)`)
var maapItemName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
var jaxaName = regexp.MustCompile(`^ECA_[EJ]_(.+)_((?:[012][A-D]|AX|XX))[A-Z]_\d{8}T\d{4}_\d{8}T\d{4}_[A-Z0-9]+_(v[A-Z][a-z])(?:\.|$)`)
var jaxaFolder = regexp.MustCompile(`^[A-Za-z0-9_+.()-]+$`)

// FileEdition returns the distributor's filename convention and exact edition.
func FileEdition(name string) (channel, version string) {
	if match := maapName.FindStringSubmatch(name); match != nil {
		return MAAP, match[1]
	}
	if match := jaxaName.FindStringSubmatch(name); match != nil {
		return JAXA, match[3]
	}
	return "", unknownVersion
}

// MAAPDirectory groups all assets of a published item in the same directory.
func MAAPDirectory(itemID, product string, observation time.Time) (string, bool) {
	itemID = strings.TrimPrefix(itemID, "earthcare:")
	if !maapItemName.MatchString(itemID) {
		return "", false
	}
	return path.Join(maapDayDirectory(itemID, product, observation), itemID), true
}

func maapDayDirectory(itemID, product string, observation time.Time) string {
	fileChannel, fileVersion := FileEdition(itemID)
	if fileChannel != MAAP {
		fileVersion = unknownVersion
	}
	return path.Join("EarthCARE", MAAP, productDirectory(product), fileVersion, observation.UTC().Format("2006/01/02"))
}

// MAAPItemID returns the item component for an item-organized archive directory.
func MAAPItemID(directory string) string {
	parts := strings.Split(directory, "/")
	if len(parts) == 10 && parts[0] == "EarthCARE" && parts[1] == MAAP && maapItemName.MatchString(parts[9]) {
		return parts[9]
	}
	return ""
}

// JAXADirectory mirrors the G-Portal standard hierarchy below EarthCARE.
func JAXADirectory(assetURL, filename string, observation time.Time) (string, bool) {
	remote, err := url.Parse(assetURL)
	if err != nil || !sourceaccess.IsJAXAAssetURL(remote) {
		return "", false
	}
	name, ok := strings.CutPrefix(remote.Path, "/product/Standard/EarthCARE/")
	if !ok || path.Base(name) != filename || path.Clean(name) != name {
		return "", false
	}
	directory := "EarthCARE/JAXA/" + path.Dir(name)
	_, ok = jaxaProduct(directory, filename, observation)
	return directory, ok
}

func jaxaProduct(relativeDir, filename string, observation time.Time) (string, bool) {
	parts := strings.Split(relativeDir, "/")
	match := jaxaName.FindStringSubmatch(filename)
	if len(parts) != 8 || parts[0] != "EarthCARE" || parts[1] != JAXA || match == nil ||
		!jaxaFolder.MatchString(parts[2]) || !jaxaFolder.MatchString(parts[3]) ||
		parts[2] == "." || parts[2] == ".." || parts[3] == "." || parts[3] == ".." ||
		parts[4] != match[3][:2] || strings.Join(parts[5:], "/") != observation.UTC().Format("2006/01/02") {
		return "", false
	}
	if match[2] == "AX" || match[2] == "XX" {
		return match[1], true
	}
	return match[1] + "_" + match[2], true
}

// Directory groups products by instrument and level, using the UTC observation day.
func Directory(product string, observation time.Time) string {
	return path.Join("EarthCARE", productDirectory(product), observation.UTC().Format("2006/01/02"))
}

func productDirectory(product string) string {
	instrument, level := "Synergy", "Unspecified"
	switch {
	case strings.HasPrefix(product, "AUX_"):
		instrument, level = "Auxiliary", "AUX"
	case strings.HasPrefix(product, "GEO_"), product == "MPL_ORBSCT":
		instrument, level = "Orbit", "Orbit"
	case strings.HasPrefix(product, "ATL_"):
		instrument = "ATLID"
	case strings.HasPrefix(product, "CPR_"), strings.HasPrefix(product, "MSI_"), strings.HasPrefix(product, "BBR_"):
		instrument = product[:3]
	}
	switch suffix := strings.TrimPrefix(product[strings.LastIndex(product, "_")+1:], "L"); suffix {
	case "0", "1A", "1B", "1C", "1D", "2A", "2B", "3":
		level = "L" + suffix
	}
	return path.Join(instrument, level, product)
}

// LegacyDayDirs returns the equivalent older locations in search order.
func LegacyDayDirs(relativeDir, filename string) []string {
	parts := strings.Split(relativeDir, "/")
	var maapDay string
	if MAAPItemID(relativeDir) != "" {
		parts = parts[:9]
		maapDay = strings.Join(parts, "/")
	}
	if len(parts) == 8 && parts[1] == JAXA {
		day, err := time.Parse("2006/01/02", strings.Join(parts[5:], "/"))
		if err != nil {
			return nil
		}
		product, ok := jaxaProduct(relativeDir, filename, day)
		if !ok {
			return nil
		}
		return []string{Directory(product, day), path.Join(product, day.Format("20060102"))}
	}
	if len(parts) == 9 && parts[0] == "EarthCARE" && parts[1] == MAAP {
		parts = []string{parts[0], parts[2], parts[3], parts[4], parts[6], parts[7], parts[8]}
	}
	if len(parts) != 7 || parts[0] != "EarthCARE" {
		return nil
	}
	combined := strings.Join(parts, "/")
	day, err := time.Parse("2006/01/02", strings.Join(parts[4:], "/"))
	if err != nil || combined != Directory(parts[3], day) {
		return nil
	}
	compact := path.Join(parts[3], day.Format("20060102"))
	if maapDay != "" {
		return []string{maapDay, combined, compact}
	}
	if combined == relativeDir {
		return []string{compact}
	}
	return []string{combined, compact}
}

// Product identifies a canonical, compact-day, or legacy monthly directory.
func Product(relativeDir, filename string, observation time.Time) (string, bool) {
	parts := strings.Split(relativeDir, "/")
	product := parts[0]
	if len(parts) == 7 {
		product = parts[3]
	}
	if len(parts) == 8 && parts[1] == JAXA {
		return jaxaProduct(relativeDir, filename, observation)
	}
	if len(parts) == 9 && parts[1] == MAAP {
		product = parts[4]
		return product, validProduct(product) && relativeDir == maapDayDirectory(filename, product, observation)
	}
	if len(parts) == 10 && parts[1] == MAAP {
		product = parts[4]
		directory, ok := MAAPDirectory(parts[9], product, observation)
		return product, validProduct(product) && ok && relativeDir == directory
	}
	if !validProduct(product) {
		return "", false
	}
	return product, relativeDir == Directory(product, observation) ||
		relativeDir == path.Join(product, observation.UTC().Format("20060102")) ||
		relativeDir == path.Join(product, observation.UTC().Format("2006/01"))
}

func validProduct(product string) bool {
	return product != "" && !strings.HasPrefix(product, ".") && !strings.HasPrefix(product, "_")
}

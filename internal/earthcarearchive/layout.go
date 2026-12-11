// Package earthcarearchive defines the shared on-disk layout for EarthCARE.
package earthcarearchive

import (
	"path"
	"regexp"
	"strings"
	"time"
)

const (
	MAAP           = "MAAP"
	JAXA           = "JAXA"
	unknownVersion = "Unknown"
)

var maapName = regexp.MustCompile(`^ECA_[EJ][A-Z]([A-Z]{2})(?:_|$)`)
var jaxaName = regexp.MustCompile(`^ECA_[EJ]_.+_(v[A-Z][a-z])(?:\.|$)`)
var jaxaVersion = regexp.MustCompile(`^v[A-Z][a-z]$`)

// FileEdition returns the distributor's filename convention and exact edition.
func FileEdition(name string) (channel, version string) {
	if match := maapName.FindStringSubmatch(name); match != nil {
		return MAAP, match[1]
	}
	if match := jaxaName.FindStringSubmatch(name); match != nil {
		return JAXA, match[1]
	}
	return "", unknownVersion
}

// DistributedDirectory keeps editions from each channel in their own subtree.
func DistributedDirectory(channel, name, version, product string, observation time.Time) string {
	fileChannel, fileVersion := FileEdition(name)
	if channel == fileChannel {
		version = fileVersion
	} else if channel != JAXA || !jaxaVersion.MatchString(version) {
		version = unknownVersion
	}
	return path.Join("EarthCARE", channel, productDirectory(product), version, observation.UTC().Format("2006/01/02"))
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
func LegacyDayDirs(relativeDir string) []string {
	parts := strings.Split(relativeDir, "/")
	if len(parts) == 9 && parts[0] == "EarthCARE" && (parts[1] == MAAP || parts[1] == JAXA) {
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
	if len(parts) == 9 && (parts[1] == MAAP || parts[1] == JAXA) {
		product = parts[4]
		return product, validProduct(product) && relativeDir == DistributedDirectory(parts[1], filename, parts[5], product, observation)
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

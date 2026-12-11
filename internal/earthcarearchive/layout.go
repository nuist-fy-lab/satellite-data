// Package earthcarearchive defines the shared on-disk layout for EarthCARE.
package earthcarearchive

import (
	"path"
	"strings"
	"time"
)

// Directory groups products by instrument and level, using the UTC observation day.
func Directory(product string, observation time.Time) string {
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
	return path.Join("EarthCARE", instrument, level, product, observation.UTC().Format("2006/01/02"))
}

// LegacyDayDir returns the compact-day directory equivalent to a canonical path.
func LegacyDayDir(relativeDir string) (string, bool) {
	parts := strings.Split(relativeDir, "/")
	if len(parts) != 7 || parts[0] != "EarthCARE" {
		return "", false
	}
	day, err := time.Parse("2006/01/02", strings.Join(parts[4:], "/"))
	if err != nil || relativeDir != Directory(parts[3], day) {
		return "", false
	}
	return path.Join(parts[3], day.Format("20060102")), true
}

// Product identifies a canonical, compact-day, or legacy monthly directory.
func Product(relativeDir string, observation time.Time) (string, bool) {
	parts := strings.Split(relativeDir, "/")
	product := parts[0]
	if len(parts) == 7 {
		product = parts[3]
	}
	if product == "" || strings.HasPrefix(product, ".") || strings.HasPrefix(product, "_") {
		return "", false
	}
	return product, relativeDir == Directory(product, observation) ||
		relativeDir == path.Join(product, observation.UTC().Format("20060102")) ||
		relativeDir == path.Join(product, observation.UTC().Format("2006/01"))
}

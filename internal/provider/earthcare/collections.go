package earthcare

import "strings"

// CollectionFamily identifies access collections for the same official
// product type and production series. JAXA and ESA have separate L2 series.
func CollectionFamily(key string) string {
	path, ok := strings.CutPrefix(key, "earthcare:")
	series, product, split := strings.Cut(path, ":")
	if !ok || !split || product == "" {
		return ""
	}
	var family string
	switch series {
	case "EarthCAREL0L1Products_MAAP", "EarthCAREL1InstChecked_MAAP", "EarthCAREL1Validated_MAAP",
		"EarthCAREXMETL1DProducts10_MAAP":
		family = "EarthCAREL1"
	case "EarthCAREL2Products_MAAP", "EarthCAREL2InstChecked_MAAP", "EarthCAREL2Validated_MAAP":
		family = "EarthCAREL2"
	case "JAXAL2Products_MAAP", "JAXAL2InstChecked_MAAP", "JAXAL2Validated_MAAP":
		family = "JAXAL2"
	default:
		return ""
	}
	return family + ":" + product
}

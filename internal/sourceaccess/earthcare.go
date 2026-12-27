package sourceaccess

import (
	"errors"
	"net/url"
	"path"
	"strings"
)

var ErrEarthCAREExcluded = errors.New("EarthCARE HDR and JPEG downloads are disabled")

var excludedEarthCAREExtensions = [...]string{".hdr", ".jpeg", ".jpg", ".jpe", ".jfif"}

func ExcludedEarthCAREFilename(name string) bool {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(name)))
	for _, suffix := range excludedEarthCAREExtensions {
		if ext == suffix {
			return true
		}
	}
	return false
}

// ExcludedEarthCAREAsset checks the actual filename and URL path. MAAP asset
// keys can be interchanged between the HDF5 file and its companions.
func ExcludedEarthCAREAsset(name, rawURL, mediaType string) bool {
	if ExcludedEarthCAREFilename(name) {
		return true
	}
	media, _, _ := strings.Cut(mediaType, ";")
	switch strings.ToLower(strings.TrimSpace(media)) {
	case "image/jpeg", "image/jpg", "image/pjpeg", "image/jfif":
		return true
	}
	if rawURL == "" {
		return false
	}
	u, err := url.Parse(rawURL)
	return err == nil && ExcludedEarthCAREFilename(u.Path)
}

// EarthCAREExcludedSQL applies the same suffix list to legacy SQLite and
// PostgreSQL rows. Column names are fixed by the queries, never user input.
func EarthCAREExcludedSQL(column string) string {
	switch column {
	case "filename", "a.filename", "f.filename":
	default:
		panic("unsupported EarthCARE filename column")
	}
	var terms []string
	for _, ext := range excludedEarthCAREExtensions {
		terms = append(terms, "lower(trim("+column+")) LIKE '%"+ext+"'")
	}
	return "(" + strings.Join(terms, " OR ") + ")"
}

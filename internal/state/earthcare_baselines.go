package state

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
)

type earthcareBaselineSummary map[string][]string
type earthcareProcessingVersionSummary map[string][]string

var earthcareBaselineCode = regexp.MustCompile(`^[A-Z]{2}$`)
var earthcareProcessingVersionCode = regexp.MustCompile(`^v[A-Z][a-z]$`)

// earthCAREBaselinePredicate matches the MAAP processing baseline encoded in
// the official item ID. G-Portal's vAb value is a product version and has a
// separate predicate below.
func earthCAREBaselinePredicate(alias string) string {
	return `((substr(` + alias + `.granule_id,1,15) IN ('earthcare:ECA_E','earthcare:ECA_J')
		AND substr(` + alias + `.granule_id,19,1)='_'
		AND substr(` + alias + `.granule_id,17,2)=?))`
}

func earthCAREProcessingVersionPredicate(alias string) string {
	return `(substr(` + alias + `.granule_id,1,18)='earthcare:gportal:'
		AND substr(` + alias + `.granule_id,length(` + alias + `.granule_id)-3,2)='_v'
		AND substr(` + alias + `.granule_id,length(` + alias + `.granule_id)-2,3)=?)`
}

func earthCARERevisionFilter(alias, baseline, version string) (string, []any, error) {
	baseline = strings.ToUpper(strings.TrimSpace(baseline))
	version = strings.TrimSpace(version)
	switch {
	case baseline != "" && version != "":
		return "", nil, errors.New("processing baseline and processing version cannot be combined")
	case baseline != "":
		if !earthcareBaselineCode.MatchString(baseline) {
			return "", nil, errors.New("invalid EarthCARE processing baseline")
		}
		return earthCAREBaselinePredicate(alias), []any{baseline}, nil
	case version != "":
		if !earthcareProcessingVersionCode.MatchString(version) {
			return "", nil, errors.New("invalid EarthCARE processing version")
		}
		return earthCAREProcessingVersionPredicate(alias), []any{version}, nil
	default:
		return "", nil, errors.New("missing EarthCARE processing revision")
	}
}

// RefreshEarthCAREBaselines reads indexed granule IDs in the background. The
// download catalogue serves the published snapshot without scanning granules.
func (s *Store) RefreshEarthCAREBaselines(ctx context.Context) error {
	table := "official_slots"
	if s.postgres {
		table = "pg_official_granule_keys"
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT g.product_key, CASE
			WHEN substr(granule_id,1,15) IN ('earthcare:ECA_E','earthcare:ECA_J')
				AND substr(granule_id,19,1)='_'
				THEN substr(granule_id,17,2)
			ELSE '' END AS baseline
		FROM products p JOIN `+table+` g ON g.product_key=p.product_key
		WHERE p.source_id='earthcare'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	summary := make(earthcareBaselineSummary)
	for rows.Next() {
		var product, baseline string
		if err := rows.Scan(&product, &baseline); err != nil {
			return err
		}
		if earthcareBaselineCode.MatchString(baseline) {
			summary[product] = append(summary[product], baseline)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, codes := range summary {
		slices.Sort(codes)
	}
	s.earthcareBaselines.Store(&summary)
	versions, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT g.product_key, substr(granule_id,length(granule_id)-2,3)
		FROM products p JOIN `+table+` g ON g.product_key=p.product_key
		WHERE p.source_id='earthcare' AND substr(granule_id,1,18)='earthcare:gportal:'
		  AND substr(granule_id,length(granule_id)-3,2)='_v'`)
	if err != nil {
		return err
	}
	defer versions.Close()
	versionSummary := make(earthcareProcessingVersionSummary)
	for versions.Next() {
		var product, version string
		if err := versions.Scan(&product, &version); err != nil {
			return err
		}
		if earthcareProcessingVersionCode.MatchString(version) {
			versionSummary[product] = append(versionSummary[product], version)
		}
	}
	if err := versions.Err(); err != nil {
		return err
	}
	for _, values := range versionSummary {
		slices.Sort(values)
	}
	s.earthcareVersions.Store(&versionSummary)
	return nil
}

// EarthCAREBaselines returns the immutable snapshot for one collection product.
func (s *Store) EarthCAREBaselines(product string) []string {
	if summary := s.earthcareBaselines.Load(); summary != nil {
		return (*summary)[product]
	}
	return nil
}

func (s *Store) EarthCAREProcessingVersions(product string) []string {
	if summary := s.earthcareVersions.Load(); summary != nil {
		return (*summary)[product]
	}
	return nil
}

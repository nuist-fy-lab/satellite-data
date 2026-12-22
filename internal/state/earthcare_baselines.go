package state

import (
	"context"
	"regexp"
	"slices"
)

type earthcareBaselineSummary map[string][]string

var earthcareBaselineCode = regexp.MustCompile(`^[A-Z]{2}$`)

// earthCAREBaselinePredicate matches both MAAP processing-baseline IDs and
// the G-Portal suffix form. Calendar reads share this expression so a
// selected baseline never falls back to a filename-only match.
func earthCAREBaselinePredicate(alias string) string {
	return `((substr(` + alias + `.granule_id,1,15) IN ('earthcare:ECA_E','earthcare:ECA_J')
		AND substr(` + alias + `.granule_id,19,1)='_'
		AND substr(` + alias + `.granule_id,17,2)=?)
		OR (substr(` + alias + `.granule_id,1,18)='earthcare:gportal:'
		AND substr(` + alias + `.granule_id,length(` + alias + `.granule_id)-3,2)='_v'
		AND upper(substr(` + alias + `.granule_id,length(` + alias + `.granule_id)-1,2))=?))`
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
			WHEN substr(granule_id,1,18)='earthcare:gportal:'
				AND substr(granule_id,length(granule_id)-3,2)='_v'
				THEN upper(substr(granule_id,length(granule_id)-1,2))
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
	return nil
}

// EarthCAREBaselines returns the immutable snapshot for one collection product.
func (s *Store) EarthCAREBaselines(product string) []string {
	if summary := s.earthcareBaselines.Load(); summary != nil {
		return (*summary)[product]
	}
	return nil
}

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

// Calendar reads can request the union of a year's archived revisions.
// Download selection is validated separately against the official timeline.
func earthCARERevisionFilter(alias, baseline, version string) (string, []any, error) {
	baseline = strings.ToUpper(strings.TrimSpace(baseline))
	version = strings.TrimSpace(version)
	if (baseline == "") == (version == "") {
		return "", nil, errors.New("expected one EarthCARE revision dimension")
	}
	id := alias + ".granule_id"
	raw, valid := baseline, earthcareBaselineCode
	predicate := "substr(" + id + ",1,15) IN ('earthcare:ECA_E','earthcare:ECA_J') AND substr(" + id + ",19,1)='_' AND substr(" + id + ",17,2)"
	if version != "" {
		raw, valid = version, earthcareProcessingVersionCode
		predicate = "substr(" + id + ",1,18)='earthcare:gportal:' AND substr(" + id + ",length(" + id + ")-3,2)='_v' AND substr(" + id + ",length(" + id + ")-2,3)"
	}
	codes := strings.Split(raw, ",")
	if len(codes) > 26*26 {
		return "", nil, errors.New("too many EarthCARE revisions")
	}
	args := make([]any, len(codes))
	for i, code := range codes {
		if !valid.MatchString(code) {
			return "", nil, errors.New("invalid EarthCARE processing revision")
		}
		args[i] = code
	}
	return "(" + predicate + " IN (" + strings.Repeat("?,", len(args)-1) + "?))", args, nil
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

// local_slots records the product matches established by archive reconciliation,
// including verified MAAP aliases. Keep native G-Portal versions separate.
const archivedEarthCAREItems = `
    SELECT l.product_key, substr(l.slot_ts,1,4) AS yr,substr(l.slot_ts,1,10) AS day,l.path,l.size,
           coalesce(e.official_item,v.official_item) AS item
    FROM products p JOIN local_slots l ON l.product_key=p.product_key
    LEFT JOIN earthcare_local_archive_files e
        ON e.path=l.path AND e.size=l.size AND e.mtime_ns=l.mtime_ns
    LEFT JOIN verified_archive_files v
        ON v.path=l.path AND v.source_id='earthcare' AND v.size=l.size AND v.mtime_ns=l.mtime_ns
    WHERE p.source_id='earthcare' AND l.state='ok'`

const archivedEarthCARECode = `CASE
    WHEN substr(item,1,15) IN ('earthcare:ECA_E','earthcare:ECA_J') AND substr(item,19,1)='_'
        THEN substr(item,17,2)
    WHEN substr(item,1,18)='earthcare:gportal:' AND substr(item,length(item)-3,2)='_v'
        THEN substr(item,length(item)-2,3)
    ELSE '' END`

// ArchivedEarthCARERevisions groups verified local identities by observation year.
func (s *Store) ArchivedEarthCARERevisions(ctx context.Context) (map[string]map[string][]string, error) {
	rows, err := s.db.QueryContext(ctx, `WITH local AS (`+archivedEarthCAREItems+`)
    SELECT DISTINCT product_key,yr,`+archivedEarthCARECode+` FROM local ORDER BY 1,2,3`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]map[string][]string)
	for rows.Next() {
		var key, year, code string
		if err := rows.Scan(&key, &year, &code); err != nil {
			return nil, err
		}
		if !earthcareBaselineCode.MatchString(code) && !earthcareProcessingVersionCode.MatchString(code) {
			continue
		}
		if out[key] == nil {
			out[key] = make(map[string][]string)
		}
		out[key][year] = append(out[key][year], code)
	}
	return out, rows.Err()
}

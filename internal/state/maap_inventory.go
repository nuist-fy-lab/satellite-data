package state

import (
	"context"
	"path"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/earthcarearchive"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
)

// PendingMAAPFiles counts physical files once per product and observation day.
// A canonical path is inventory evidence only. It never creates a local slot.
func (s *Store) PendingMAAPFiles(ctx context.Context) (map[string]map[string]map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT path FROM local_files WHERE state='unverified'
 AND filename>='ECA' AND filename<'ECB' AND NOT `+sourceaccess.EarthCAREExcludedSQL("filename")+` AND path LIKE '%/EarthCARE/MAAP/%'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]map[string]int{}
	for rows.Next() {
		var file string
		if err := rows.Scan(&file); err != nil {
			return nil, err
		}
		product, day, code := maapInventoryKey(file)
		if product == "" {
			continue
		}
		if out[product] == nil {
			out[product] = map[string]map[string]int{}
		}
		if out[product][day] == nil {
			out[product][day] = map[string]int{}
		}
		out[product][day][code]++
	}
	return out, rows.Err()
}

func maapInventoryKey(file string) (string, string, string) {
	_, rel, ok := strings.Cut(file, "/EarthCARE/MAAP/")
	if !ok || path.Clean(file) != file {
		return "", "", ""
	}
	dir := "EarthCARE/MAAP/" + path.Dir(rel)
	item := earthcarearchive.MAAPItemID(dir)
	channel, code := earthcarearchive.FileEdition(item)
	if channel != earthcarearchive.MAAP || len(item) < 36 || !strings.HasPrefix(path.Base(file), item+".") {
		return "", "", ""
	}
	obs, err := time.Parse("20060102T150405Z", item[20:36])
	if err != nil {
		return "", "", ""
	}
	product, ok := earthcarearchive.Product(dir, path.Base(file), obs)
	if !ok || item[9:19] != product {
		return "", "", ""
	}
	return product, obs.Format(time.DateOnly), code
}

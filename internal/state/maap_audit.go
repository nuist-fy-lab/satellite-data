package state

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/earthcarearchive"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
)

var auditPending = ` f.state='unverified' AND f.size>0
 AND NOT ` + sourceaccess.EarthCAREExcludedSQL("f.filename") + `
 AND NOT EXISTS (SELECT 1 FROM verified_archive_files v WHERE v.path=f.path AND v.size=f.size AND v.mtime_ns=f.mtime_ns)
 AND NOT EXISTS (SELECT 1 FROM earthcare_local_archive_files v WHERE v.path=f.path AND v.size=f.size AND v.mtime_ns=f.mtime_ns)`

func maapPrefix(root string) string { return filepath.Join(root, "EarthCARE", "MAAP") + "/" }

// Advance over unmatched rows too. They become eligible on a later pass as
// official days arrive, without blocking the rest of the archive.
func (s *Store) MAAPAuditPage(ctx context.Context, root, after string) (earthcarearchive.AuditPage, error) {
	return s.auditDirectoryPage(ctx, root, maapPrefix(root), after)
}

// EarthCAREAuditPage preserves the MAAP cursor and scans standard G-Portal files
// on the same worker once the MAAP pass ends.
func (s *Store) EarthCAREAuditPage(ctx context.Context, root, after string) (earthcarearchive.AuditPage, error) {
	prefix := filepath.Join(root, "EarthCARE", "JAXA") + "/"
	if !strings.HasPrefix(after, prefix) {
		page, err := s.MAAPAuditPage(ctx, root, after)
		if err != nil || page.Next != "" {
			return page, err
		}
		after = ""
	}
	return s.auditDirectoryPage(ctx, root, prefix, after)
}

func (s *Store) auditDirectoryPage(ctx context.Context, root, prefix, after string) (earthcarearchive.AuditPage, error) {
	page := earthcarearchive.AuditPage{Root: root}
	if !filepath.IsAbs(root) {
		return page, nil
	}
	filter, bound := s.localDirectoryFilter(prefix)
	rows, err := s.db.QueryContext(ctx, `SELECT f.path,f.size,f.mtime_ns FROM local_files f
 WHERE `+filter+` AND f.path>? AND `+auditPending+` ORDER BY f.path LIMIT 32`,
		prefix, bound, after)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	var candidates []earthcarearchive.AuditFile
	for rows.Next() {
		var f earthcarearchive.AuditFile
		if err := rows.Scan(&f.Path, &f.Size, &f.MtimeNS); err != nil {
			return page, err
		}
		page.Next = f.Path
		candidates = append(candidates, f)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	for _, f := range candidates {
		_, asset, err := s.earthCAREAuditAsset(ctx, root, f)
		if err != nil {
			return page, err
		}
		if asset != "" {
			f.Asset = asset
			page.Files = append(page.Files, f)
		}
	}
	return page, nil
}

func auditItem(root, file string) string {
	if strings.HasPrefix(file, filepath.Join(root, "EarthCARE", "JAXA")+"/") {
		return "earthcare:gportal:" + strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	}
	return "earthcare:" + filepath.Base(filepath.Dir(file))
}

// Multiple access collections may expose one physical asset. Require an
// exact size from at least one, and reject conflicting sizes or URLs.
func (s *Store) earthCAREAuditAsset(ctx context.Context, root string, f earthcarearchive.AuditFile) (string, string, error) {
	if sourceaccess.ExcludedEarthCAREFilename(f.Path) || !filepath.IsAbs(root) || filepath.Clean(f.Path) != f.Path || f.Size <= 0 {
		return "", "", nil
	}
	name := filepath.Base(f.Path)
	dir := filepath.Dir(f.Path)
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return "", "", err
	}
	product, _, _ := maapInventoryKey(f.Path)
	item := auditItem(root, f.Path)
	jaxa := strings.HasPrefix(rel, "EarthCARE/JAXA/")
	var day time.Time
	if jaxa {
		channel, _ := earthcarearchive.FileEdition(name)
		parts := strings.Split(rel, "/")
		if channel != earthcarearchive.JAXA || len(parts) != 8 {
			return "", "", nil
		}
		day, err = time.Parse("2006/01/02", strings.Join(parts[5:], "/"))
		fields := strings.Split(name, "_")
		if err != nil || len(fields) < 4 || !strings.HasPrefix(fields[len(fields)-4], day.Format("20060102")+"T") {
			return "", "", nil
		}
		var ok bool
		product, ok = earthcarearchive.Product(rel, name, day)
		if !ok {
			return "", "", nil
		}
	} else if product == "" || !strings.HasPrefix(f.Path, maapPrefix(root)) {
		return "", "", nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT product_key,url,size FROM official_assets
 WHERE filename=? AND granule_id=? ORDER BY product_key`, filepath.Base(f.Path), item)
	if err != nil {
		return "", "", err
	}
	defer rows.Close()
	var collection, url string
	for rows.Next() {
		var key, u string
		var n int64
		if err := rows.Scan(&key, &u, &n); err != nil {
			return "", "", err
		}
		if jaxa {
			if key != sourceaccess.JAXACollectionPrefix+product {
				continue
			}
			expected, ok := earthcarearchive.JAXADirectory(u, name, day)
			if !ok || expected != rel {
				return "", "", nil
			}
		} else if maapType(key) != product {
			continue
		}
		if u == "" || url != "" && url != u || n != 0 && n != f.Size {
			return "", "", nil
		}
		url = u
		if n == f.Size && collection == "" {
			collection = key
		}
	}
	if err := rows.Err(); err != nil || collection == "" {
		return "", "", err
	}
	sum := sha256.Sum256([]byte(url))
	return collection, hex.EncodeToString(sum[:]), nil
}

// Accept only local evidence from the private sidecar. Never replace a proof
// for the same fingerprint or complete an order from an inventory read.
func (s *Store) RecordMAAPAudit(ctx context.Context, root string, f earthcarearchive.AuditFile) (bool, error) {
	if len(f.SHA256) != 64 {
		return false, nil
	}
	if _, err := hex.DecodeString(f.SHA256); err != nil {
		return false, nil
	}
	key, asset, err := s.earthCAREAuditAsset(ctx, root, f)
	if err != nil || key == "" || asset != f.Asset {
		return false, err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return false, err
	}
	defer dir.Close()
	rel, err := filepath.Rel(root, f.Path)
	if err != nil {
		return false, err
	}
	info, err := dir.Lstat(rel)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() != f.Size || info.ModTime().UnixNano() != f.MtimeNS {
		return false, nil
	}
	result, err := s.writer.ExecContext(ctx, `INSERT INTO earthcare_local_archive_files(path,size,mtime_ns,sha256,official_collection,official_item,official_asset)
 SELECT f.path,f.size,f.mtime_ns,?,?,?,f.filename FROM local_files f
 WHERE f.path=? AND f.filename=? AND f.size=? AND f.mtime_ns=? AND `+auditPending+`
 ON CONFLICT(path) DO UPDATE SET size=excluded.size,mtime_ns=excluded.mtime_ns,sha256=excluded.sha256,
 official_collection=excluded.official_collection,official_item=excluded.official_item,official_asset=excluded.official_asset
 WHERE earthcare_local_archive_files.size<>excluded.size OR earthcare_local_archive_files.mtime_ns<>excluded.mtime_ns`,
		strings.ToLower(f.SHA256), key, auditItem(root, f.Path), f.Path, filepath.Base(f.Path), f.Size, f.MtimeNS)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

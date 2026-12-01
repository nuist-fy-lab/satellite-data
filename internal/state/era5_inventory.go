package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The archive scan publishes the reanalysis file stats alongside local_files.
// Keep the backfill for installations with a scan from an older binary.
func (s *Store) prepareReanalysisInventory(ctx context.Context) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var scannedAt string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT scanned_at FROM local_scan_state WHERE id=1),'')`).Scan(&scannedAt); err != nil {
		return err
	}
	var projectedAt string
	err = tx.QueryRowContext(ctx, `SELECT scanned_at FROM local_reanalysis_scan WHERE id=1`).Scan(&projectedAt)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if scannedAt == "" || projectedAt == scannedAt {
		return nil
	}
	if s.postgres {
		if _, err := tx.ExecContext(ctx, `SET LOCAL work_mem='48MB'`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM local_reanalysis_files`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO local_reanalysis_files(path,source_id,size,mtime_ns,state)
 SELECT f.path,o.source_id,f.size,f.mtime_ns,f.state FROM local_file_origins o JOIN local_files f ON f.path=o.path
 WHERE o.source_id IN ('era5','cams')`); err != nil {
		return err
	}
	if err := recordReanalysisScan(ctx, tx, scannedAt); err != nil {
		return err
	}
	return tx.Commit()
}

func recordReanalysisScan(ctx context.Context, tx *sql.Tx, scannedAt string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO local_reanalysis_scan(id,scanned_at) VALUES(1,?)
 ON CONFLICT(id) DO UPDATE SET scanned_at=excluded.scanned_at`, scannedAt)
	return err
}

func publishReanalysisLocalFiles(ctx context.Context, tx *sql.Tx, scannedAt string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM local_reanalysis_files WHERE NOT EXISTS (
 SELECT 1 FROM scanned_local_files f WHERE f.path=local_reanalysis_files.path AND f.source_id IN ('era5','cams'))`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO local_reanalysis_files(path,source_id,size,mtime_ns,state)
 SELECT path,source_id,size,mtime_ns,state FROM scanned_local_files WHERE source_id IN ('era5','cams')
 ON CONFLICT(path) DO UPDATE SET source_id=excluded.source_id,size=excluded.size,mtime_ns=excluded.mtime_ns,state=excluded.state
 WHERE local_reanalysis_files.source_id<>excluded.source_id OR local_reanalysis_files.size<>excluded.size
 OR local_reanalysis_files.mtime_ns<>excluded.mtime_ns OR local_reanalysis_files.state<>excluded.state`); err != nil {
		return err
	}
	return recordReanalysisScan(ctx, tx, scannedAt)
}

type ERA5InventoryFile struct {
	Name       string    `json:"name"`
	Dataset    string    `json:"dataset"`
	Bytes      int64     `json:"bytes"`
	Start      string    `json:"start,omitempty"`
	End        string    `json:"end,omitempty"`
	Variables  []string  `json:"variables"`
	Levels     []string  `json:"levels"`
	LevelType  string    `json:"level_type,omitempty"`
	Times      []string  `json:"times"`
	Area       []float64 `json:"area"`
	Provenance string    `json:"provenance"`
	Verified   bool      `json:"verified"`
	State      string    `json:"state"`
	path       string
	collection string
}

type ERA5Inventory struct {
	Files       []ERA5InventoryFile `json:"files"`
	Bytes       int64               `json:"bytes"`
	Unverified  int                 `json:"unverified_files"`
	ScannedAt   string              `json:"scanned_at"`
	GeneratedAt string              `json:"generated_at"`
}

// Inventory requires an indexed local file. Verification additionally requires
// its persisted size and mtime to match. Remote CDS results alone are not stock.
func (s *Store) ERA5Inventory(ctx context.Context) (ERA5Inventory, error) {
	return s.OnDemandInventory(ctx, "era5")
}

func (s *Store) OnDemandInventory(ctx context.Context, source string) (ERA5Inventory, error) {
	result := ERA5Inventory{Files: make([]ERA5InventoryFile, 0), GeneratedAt: formatTime(time.Now())}
	rows, err := s.db.QueryContext(ctx, `WITH verified_reanalysis AS MATERIALIZED (
 SELECT v.path,v.size,v.mtime_ns,v.source_id,v.official_collection,
 COALESCE(d.start_ts,p.start_ts,'') AS start_ts,COALESCE(d.end_ts,p.end_ts,'') AS end_ts,
 COALESCE(d.inputs_json,p.inputs_json,i.inputs_json,'{}') AS inputs_json
 FROM verified_archive_files v
 LEFT JOIN era5_result_manifest m ON m.downloader_task_id=(SELECT mm.downloader_task_id FROM era5_result_manifest mm
   WHERE mm.collection_id=v.official_collection AND mm.job_id=replace(v.official_item,v.source_id || ':','')
   AND mm.asset_id=v.official_asset ORDER BY mm.downloader_task_id DESC LIMIT 1)
 LEFT JOIN era5_result_slices d ON d.downloader_task_id=m.downloader_task_id
 LEFT JOIN era5_order_parts p ON p.request_id=m.request_id AND p.job_id=m.job_id
 LEFT JOIN era5_order_inputs i ON i.request_id=m.request_id
 WHERE v.source_id IN ('era5','cams')
 ), inventory_files AS (
 SELECT path,source_id,size,mtime_ns,state FROM local_reanalysis_files
 UNION ALL
 SELECT f.path,'',f.size,f.mtime_ns,f.state FROM verified_reanalysis v JOIN local_files f ON f.path=v.path
 WHERE (SELECT 1 FROM local_reanalysis_files r WHERE r.path=v.path LIMIT 1) IS NULL
 )
 SELECT f.path,f.size,COALESCE(v.official_collection,''),
 COALESCE(v.source_id,f.source_id),COALESCE(v.start_ts,''),COALESCE(v.end_ts,''),COALESCE(v.inputs_json,'{}'),f.state,
 CASE WHEN f.state='ok' AND f.size=v.size AND f.mtime_ns=v.mtime_ns THEN 1 ELSE 0 END
 FROM inventory_files f LEFT JOIN verified_reanalysis v ON v.path=f.path
 WHERE (?='' OR v.source_id=? OR f.source_id=?)`, source, source, source)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var path, encoded, fileSource string
		file := ERA5InventoryFile{Variables: []string{}, Levels: []string{}, Times: []string{}, Area: []float64{}, Provenance: "verified_file"}
		if err := rows.Scan(&path, &file.Bytes, &file.Dataset, &fileSource, &file.Start, &file.End, &encoded, &file.State, &file.Verified); err != nil {
			return result, err
		}
		file.Name = filepath.Base(path)
		file.path, file.collection = path, file.Dataset
		result.Bytes += file.Bytes
		if !file.Verified {
			file.Provenance = "scanned_file_unverified"
			result.Unverified++
			file.Dataset = fileSource + ":unclassified"
			file.Start = ""
			file.End = ""
			result.Files = append(result.Files, file)
			continue
		}
		if !strings.HasPrefix(file.Dataset, fileSource+":") {
			file.Dataset = fileSource + ":" + file.Dataset
		}
		var inputs map[string]json.RawMessage
		if err := json.Unmarshal([]byte(encoded), &inputs); err != nil {
			return result, err
		}
		levelKey := "pressure_level"
		if len(inputs["model_level"]) > 0 {
			levelKey, file.LevelType = "model_level", "model"
		}
		for key, target := range map[string]*[]string{"variable": &file.Variables, levelKey: &file.Levels, "time": &file.Times} {
			if raw := inputs[key]; len(raw) > 0 {
				if json.Unmarshal(raw, target) != nil {
					var value string
					if json.Unmarshal(raw, &value) == nil {
						*target = []string{value}
					}
				}
			}
		}
		if raw := inputs["area"]; len(raw) > 0 {
			_ = json.Unmarshal(raw, &file.Area)
		}
		if file.Start != "" && file.End != "" {
			file.Provenance = "verified_file_and_request_slice"
		}
		result.Files = append(result.Files, file)
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	// Preserve the inventory order without spilling the response sort to disk.
	slices.SortFunc(result.Files, func(a, b ERA5InventoryFile) int {
		if s.postgres && (a.collection == "") != (b.collection == "") {
			return strings.Compare(b.collection, a.collection)
		}
		if order := strings.Compare(a.collection, b.collection); order != 0 {
			return order
		}
		return strings.Compare(a.path, b.path)
	})
	for i := range result.Files {
		result.Files[i].path, result.Files[i].collection = "", ""
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT scanned_at FROM local_scan_state WHERE id=1),'')`).Scan(&result.ScannedAt); err != nil {
		return result, err
	}
	return result, nil
}

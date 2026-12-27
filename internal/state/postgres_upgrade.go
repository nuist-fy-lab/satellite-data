package state

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strings"
)

// upgradePostgres changes only what is out of date. ALTER TABLE and CREATE OR
// REPLACE VIEW wait for every reader even when they have nothing to do, so
// running them on each start kept the service down while pg_dump was working.
func upgradePostgres(ctx context.Context, db *sql.DB) error {
	type column struct{ table, name, kind string }
	columns := []column{
		{"download_requests", "selection_json", "TEXT NOT NULL DEFAULT '{}'"},
		{"download_requests", "owner_user_id", "TEXT NOT NULL DEFAULT ''"},
		{"download_monitor_samples", "verify_wait", "BIGINT NOT NULL DEFAULT 0"},
		{"download_monitor_samples", "promoting", "BIGINT NOT NULL DEFAULT 0"},
		{"download_monitor_samples", "archive_check_bytes_per_second", "DOUBLE PRECISION NOT NULL DEFAULT 0"},
		{"download_monitor_samples", "active_archive_checks", "BIGINT NOT NULL DEFAULT 0"},
	}
	for _, name := range strings.Split(era5TimingColumns, ",") {
		columns = append(columns, column{"era5_daily_batches", name, "TEXT NOT NULL DEFAULT ''"})
	}
	for _, c := range columns {
		var exists bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_attribute
 WHERE attrelid=to_regclass(?) AND attname=? AND NOT attisdropped)`, c.table, c.name).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		if _, err := db.ExecContext(ctx, `ALTER TABLE `+c.table+` ADD COLUMN IF NOT EXISTS `+c.name+` `+c.kind); err != nil {
			return err
		}
	}

	// The comment records which definition is installed.
	version := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(postgresCompactViews)))
	var current bool
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(obj_description(to_regclass('official_slots'),'pg_class')=?,FALSE)
 AND COALESCE(obj_description(to_regclass('official_assets'),'pg_class')=?,FALSE)`, version, version).Scan(&current); err != nil || current {
		return err
	}
	_, err := db.ExecContext(ctx, postgresCompactViews+`
COMMENT ON VIEW official_slots IS '`+version+`';
COMMENT ON VIEW official_assets IS '`+version+`';`)
	return err
}

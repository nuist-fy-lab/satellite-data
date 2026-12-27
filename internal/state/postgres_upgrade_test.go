package state

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// pg_dump keeps ACCESS SHARE on every relation. A restart during a backup must
// not wait for it.
func TestPostgresRestartsDuringBackup(t *testing.T) {
	dsn := os.Getenv("SATELLITE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("a disposable PostgreSQL instance is required")
	}
	t.Setenv("SATELLITED_POSTGRES_DSN", dsn)
	open := func() error {
		s, err := Open(filepath.Join(t.TempDir(), "unused.sqlite3"))
		if err != nil {
			return err
		}
		return s.Close()
	}
	if err := open(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db, err := sql.Open("satellite-postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// An older database gets its missing column and outdated view back.
	if _, err := db.ExecContext(ctx, `ALTER TABLE download_requests DROP COLUMN owner_user_id CASCADE;
COMMENT ON VIEW official_slots IS 'older'`); err != nil {
		t.Fatal(err)
	}
	if err := open(); err != nil {
		t.Fatal(err)
	}
	var restored bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid=to_regclass('download_requests')
 AND attname='owner_user_id' AND NOT attisdropped) AND obj_description(to_regclass('official_slots'),'pg_class') LIKE 'sha256:%'`).Scan(&restored); err != nil || !restored {
		t.Fatalf("upgrade restored=%v err=%v", restored, err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DO $$ DECLARE r record; BEGIN
 FOR r IN SELECT oid::regclass AS name FROM pg_class WHERE relkind IN ('r','v') AND relnamespace=current_schema()::regnamespace
 LOOP EXECUTE 'LOCK TABLE '||r.name||' IN ACCESS SHARE MODE'; END LOOP; END $$`); err != nil {
		t.Fatal(err)
	}
	if err := open(); err != nil {
		t.Fatalf("restart blocked by a backup: %v", err)
	}
}

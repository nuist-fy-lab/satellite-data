package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
	"github.com/nuist-fy-lab/satellite-data/internal/worknotify"
	_ "modernc.org/sqlite"
)

const schema = `
PRAGMA journal_mode=WAL;
PRAGMA synchronous=NORMAL;
PRAGMA foreign_keys=ON;

CREATE TABLE IF NOT EXISTS tasks (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  task_key TEXT NOT NULL UNIQUE,
  source_id TEXT NOT NULL,
  collection_id TEXT NOT NULL,
  granule_id TEXT NOT NULL,
  asset_id TEXT NOT NULL,
  filename TEXT NOT NULL,
  url TEXT NOT NULL,
  auth_ref TEXT NOT NULL DEFAULT '',
  relative_dir TEXT NOT NULL,
  expected_size INTEGER NOT NULL DEFAULT 0,
  etag TEXT NOT NULL DEFAULT '',
  media_type TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT 'queued',
  attempts INTEGER NOT NULL DEFAULT 0,
  missing_404_count INTEGER NOT NULL DEFAULT 0,
  first_404_at TEXT NOT NULL DEFAULT '',
  next_attempt_ns INTEGER NOT NULL DEFAULT 0,
  observed_size INTEGER NOT NULL DEFAULT 0,
  sha256 TEXT NOT NULL DEFAULT '',
	 official_checksum_status TEXT NOT NULL DEFAULT '',
	 official_checksum_algorithm TEXT NOT NULL DEFAULT '',
	 official_checksum_value TEXT NOT NULL DEFAULT '',
  staging_path TEXT NOT NULL DEFAULT '',
  archive_path TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT '',
  requested_at TEXT NOT NULL,
  started_at TEXT NOT NULL DEFAULT '',
  completed_at TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS tasks_provider_ready_idx
ON tasks(source_id,state,next_attempt_ns,id);
CREATE INDEX IF NOT EXISTS tasks_state_idx
ON tasks(state,updated_at,id);
CREATE INDEX IF NOT EXISTS tasks_source_filename_idx
ON tasks(source_id,filename);

CREATE INDEX IF NOT EXISTS tasks_reserved_collection_idx
ON tasks(collection_id)
WHERE state IN ('queued','retry_wait','downloading','waiting_auth','verifying','verify_wait','promoting');

CREATE INDEX IF NOT EXISTS tasks_archive_check_idx
ON tasks(source_id,next_attempt_ns,id) WHERE state='archive_check';

CREATE TABLE IF NOT EXISTS archive_event_outbox (
  task_id INTEGER PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
  next_attempt_ns INTEGER NOT NULL DEFAULT 0,
  attempts INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS earthcare_local_archive_outbox (
  task_id INTEGER PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
  next_attempt_ns INTEGER NOT NULL DEFAULT 0,
  attempts INTEGER NOT NULL DEFAULT 0
);
`

type Store struct {
	transfers     worknotify.Hub
	verifications worknotify.Hub
	db            *sql.DB

	// Provider status is sampled by the monitor and by every open dashboard.
	// Its index scan must not occupy the queue's only writer connection.
	statusDB     *sql.DB
	statusGate   chan struct{}
	statusCounts map[string]map[string]int
	statusAt     time.Time
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// Queue transitions are tiny. Serializing SQLite writes avoids SQLITE_BUSY
	// storms while provider network workers remain fully concurrent.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout=30000`); err != nil {
		_ = db.Close()
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize downloader state: %w", err)
	}
	// Online schema upgrade for existing 11k+ queued jobs; metadata is added
	// without rebuilding the database or changing existing transfer states.
	for _, column := range []string{"official_checksum_status", "official_checksum_algorithm", "official_checksum_value", "download_started_at", "download_finished_at"} {
		var found bool
		rows, err := db.Query("PRAGMA table_info(tasks)")
		if err != nil {
			_ = db.Close()
			return nil, err
		}
		for rows.Next() {
			var id, notnull, pk int
			var name, kind string
			var defaultValue any
			if err := rows.Scan(&id, &name, &kind, &notnull, &defaultValue, &pk); err != nil {
				rows.Close()
				_ = db.Close()
				return nil, err
			}
			if name == column {
				found = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			_ = db.Close()
			return nil, err
		}
		rows.Close()
		if !found {
			if _, err := db.Exec("ALTER TABLE tasks ADD COLUMN " + column + " TEXT NOT NULL DEFAULT ''"); err != nil {
				_ = db.Close()
				return nil, err
			}
		}
	}
	for _, column := range []struct{ name, definition string }{
		{"missing_404_count", "INTEGER NOT NULL DEFAULT 0"},
		{"first_404_at", "TEXT NOT NULL DEFAULT ''"},
	} {
		rows, err := db.Query("PRAGMA table_info(tasks)")
		if err != nil {
			_ = db.Close()
			return nil, err
		}
		found := false
		for rows.Next() {
			var id, notnull, pk int
			var name, kind string
			var defaultValue any
			if err := rows.Scan(&id, &name, &kind, &notnull, &defaultValue, &pk); err != nil {
				rows.Close()
				_ = db.Close()
				return nil, err
			}
			found = found || name == column.name
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			_ = db.Close()
			return nil, err
		}
		if !found {
			if _, err := db.Exec("ALTER TABLE tasks ADD COLUMN " + column.name + " " + column.definition); err != nil {
				_ = db.Close()
				return nil, err
			}
		}
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("secure downloader state: %w", err)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	statusDSN := url.URL{Scheme: "file", Path: absolute, RawQuery: "mode=ro&_pragma=busy_timeout%283000%29"}
	statusDB, err := sql.Open("sqlite", statusDSN.String())
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	statusDB.SetMaxOpenConns(1)
	return &Store{db: db, statusDB: statusDB, statusGate: make(chan struct{}, 1)}, nil
}

func (s *Store) Close() error { return errors.Join(s.statusDB.Close(), s.db.Close()) }

func (s *Store) Recover(ctx context.Context) error {
	now := stamp(time.Now())
	// Retire sidecars queued by older releases before transfer workers start.
	if _, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET state='skipped',next_attempt_ns=0,updated_at=?
		WHERE source_id='earthcare' AND state IN ('queued','downloading','retry_wait','waiting_auth','archive_check','archive_checking','archive_review','promoting','verifying','verify_wait')
          AND `+sourceaccess.EarthCAREExcludedSQL("filename"), now); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `
		UPDATE tasks
		SET state='retry_wait',started_at='',next_attempt_ns=0,last_error='',updated_at=?
		WHERE state='downloading'
		   OR (state='queued' AND last_error='recovered after downloader restart')
		   OR (state='retry_wait' AND last_error LIKE 'central access service unavailable%')`, now); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE tasks
		SET state=CASE WHEN state='archive_checking' THEN 'archive_check' ELSE 'verifying' END,
		    next_attempt_ns=0,last_error='',updated_at=?
		WHERE state IN ('promoting','archive_checking')
		   OR (state='verifying' AND last_error='recovered interrupted promotion')`, now)
	return err
}

func (s *Store) TransferWork(source string) <-chan struct{} {
	return s.transfers.Listen(source)
}
func (s *Store) VerificationWork(source string) <-chan struct{} {
	return s.verifications.Listen(source)
}

func (s *Store) Enqueue(ctx context.Context, spec model.TaskSpec) (model.Task, bool, error) {
	return s.enqueue(ctx, spec, "queued")
}

func (s *Store) EnqueueArchiveCheck(ctx context.Context, spec model.TaskSpec) (model.Task, bool, error) {
	return s.enqueue(ctx, spec, "archive_check")
}

func (s *Store) enqueue(ctx context.Context, spec model.TaskSpec, initialState string) (model.Task, bool, error) {
	task, created, err := s.persistTask(ctx, spec, initialState)
	if err == nil && (task.State == "queued" || task.State == "archive_check") {
		s.transfers.Notify(task.SourceID)
	}
	return task, created, err
}

func (s *Store) persistTask(ctx context.Context, spec model.TaskSpec, initialState string) (model.Task, bool, error) {
	if spec.ExcludedEarthCAREAsset() {
		return model.Task{}, false, sourceaccess.ErrEarthCAREExcluded
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return model.Task{}, false, err
	}
	defer tx.Rollback()
	if existing, err := equivalentCollectionTask(ctx, tx, spec); err == nil {
		if initialState == "archive_check" && canReconcileExistingArchive(existing) {
			if existing, err = queueExistingArchiveCheck(ctx, tx, existing); err != nil {
				return model.Task{}, false, err
			}
			return existing, false, tx.Commit()
		}
		return existing, false, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return model.Task{}, false, err
	}
	now := time.Now().UTC()
	result, err := tx.ExecContext(ctx, `
		INSERT INTO tasks(
		 task_key,source_id,collection_id,granule_id,asset_id,filename,url,auth_ref,relative_dir,
		 expected_size,etag,media_type,state,requested_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(task_key) DO NOTHING`,
		spec.Key, spec.SourceID, spec.CollectionID, spec.GranuleID, spec.AssetID, spec.Name, spec.URL,
		spec.AuthRef, spec.RelativeDir, spec.Size, spec.ETag, spec.MediaType, initialState, stamp(now), stamp(now))
	if err != nil {
		return model.Task{}, false, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return model.Task{}, false, err
	}
	var task model.Task
	if changed == 1 {
		id, err := result.LastInsertId()
		if err != nil {
			return model.Task{}, false, err
		}
		task, err = scanTask(tx.QueryRowContext(ctx, taskSelect+` WHERE id=?`, id))
		if err != nil {
			return model.Task{}, false, err
		}
		return task, true, tx.Commit()
	}
	task, err = scanTask(tx.QueryRowContext(ctx, taskSelect+` WHERE task_key=?`, spec.Key))
	if err != nil {
		return model.Task{}, false, err
	}
	if task.State == "archive_check" || task.State == "archive_checking" || task.State == "archive_review" || isHeldArchive(task) {
		return task, false, nil
	}
	metadataChanged := task.URL != spec.URL || task.AuthRef != spec.AuthRef || task.Size != spec.Size ||
		task.ETag != spec.ETag || task.MediaType != spec.MediaType || task.RelativeDir != spec.RelativeDir
	if !metadataChanged && initialState == "archive_check" && canReconcileExistingArchive(task) {
		if task, err = queueExistingArchiveCheck(ctx, tx, task); err != nil {
			return model.Task{}, false, err
		}
		return task, false, tx.Commit()
	}
	if task.State != "done" && metadataChanged {
		state := task.State
		lastError := task.LastError
		nextAttempt := int64(0)
		if task.State == "waiting_auth" || task.State == "failed" || task.State == "retry_wait" {
			state = "queued"
			lastError = ""
		}
		if initialState == "archive_check" && canReconcileExistingArchive(task) {
			state, lastError = "archive_check", ""
		}
		_, updateErr := tx.ExecContext(ctx, `
			UPDATE tasks
			SET url=?,auth_ref=?,relative_dir=?,expected_size=?,etag=?,media_type=?,state=?,next_attempt_ns=?,last_error=?,updated_at=?
			WHERE id=?`,
			spec.URL, spec.AuthRef, spec.RelativeDir, spec.Size, spec.ETag, spec.MediaType,
			state, nextAttempt, lastError, stamp(now), task.ID)
		if updateErr != nil {
			return model.Task{}, false, updateErr
		}
		task, err = scanTask(tx.QueryRowContext(ctx, taskSelect+` WHERE id=?`, task.ID))
		if err != nil {
			return model.Task{}, false, err
		}
	}
	return task, false, tx.Commit()
}

func queueExistingArchiveCheck(ctx context.Context, tx *sql.Tx, task model.Task) (model.Task, error) {
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET state='archive_check',next_attempt_ns=0,last_error='',updated_at=? WHERE id=?`,
		stamp(time.Now()), task.ID); err != nil {
		return model.Task{}, err
	}
	return scanTask(tx.QueryRowContext(ctx, taskSelect+` WHERE id=?`, task.ID))
}

// Collection records can reference the same immutable asset. Keep its original
// task ID and collection for existing orders, and match the object before
// claiming bandwidth for a second collection. The write connection serializes
// this lookup with task creation.
func equivalentCollectionTask(ctx context.Context, tx *sql.Tx, spec model.TaskSpec) (model.Task, error) {
	if spec.CollectionID == "" || spec.GranuleID == "" || spec.Name == "" || spec.URL == "" {
		return model.Task{}, sql.ErrNoRows
	}
	return scanTask(tx.QueryRowContext(ctx, taskSelect+`
		WHERE source_id=? AND filename=? AND relative_dir=? AND url=?
		  AND granule_id=? AND auth_ref=? AND expected_size=? AND etag=? AND media_type=?
		  AND collection_id<>? AND state<>'failed'
		  AND (state<>'done' OR (archive_path<>'' AND sha256<>''))
		  AND NOT EXISTS (SELECT 1 FROM tasks WHERE task_key=?)
		ORDER BY CASE state WHEN 'done' THEN 0 ELSE 1 END, id LIMIT 1`,
		spec.SourceID, spec.Name, spec.RelativeDir, spec.URL, spec.GranuleID,
		spec.AuthRef, spec.Size, spec.ETag, spec.MediaType, spec.CollectionID, spec.Key))
}

// AdoptVerified creates a DONE task only for a *new* task key. When an order
// already owns the key (including active transfers), the existing work is
// shared and cannot be silently replaced by a separate local archive.
// The caller must hash-verify the indexed local file before invoking this.
func (s *Store) AdoptVerified(ctx context.Context, spec model.TaskSpec, path, digest string, size int64) (model.Task, bool, error) {
	if spec.ExcludedEarthCAREAsset() {
		return model.Task{}, false, sourceaccess.ErrEarthCAREExcluded
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return model.Task{}, false, err
	}
	defer tx.Rollback()
	if existing, err := equivalentCollectionTask(ctx, tx, spec); err == nil {
		return existing, false, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return model.Task{}, false, err
	}
	now := stamp(time.Now())
	result, err := tx.ExecContext(ctx, `
		INSERT INTO tasks(
		 task_key,source_id,collection_id,granule_id,asset_id,filename,url,auth_ref,relative_dir,
		 expected_size,etag,media_type,state,attempts,observed_size,sha256,archive_path,
		 official_checksum_status,requested_at,completed_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,'done',0,?,?,?,'local_only',?,?,?)
		ON CONFLICT(task_key) DO NOTHING`,
		spec.Key, spec.SourceID, spec.CollectionID, spec.GranuleID, spec.AssetID, spec.Name, spec.URL,
		spec.AuthRef, spec.RelativeDir, spec.Size, spec.ETag, spec.MediaType,
		size, digest, path, now, now, now)
	if err != nil {
		return model.Task{}, false, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return model.Task{}, false, err
	}
	item, err := scanTask(tx.QueryRowContext(ctx, taskSelect+` WHERE task_key=?`, spec.Key))
	if err != nil {
		return model.Task{}, false, err
	}
	return item, changed == 1, tx.Commit()
}

func (s *Store) ClaimTransfer(ctx context.Context, sourceID string) (model.Task, bool, error) {
	return s.claimTransfer(ctx, sourceID, false)
}

func (s *Store) ClaimEarthCAREArchiveCheck(ctx context.Context) (model.Task, bool, error) {
	return s.claimTransfer(ctx, "earthcare", true)
}

func (s *Store) claimTransfer(ctx context.Context, sourceID string, archiveOnly bool) (model.Task, bool, error) {
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return model.Task{}, false, err
	}
	defer tx.Rollback()
	var id int64
	err = sql.ErrNoRows
	if !archiveOnly {
		err = tx.QueryRowContext(ctx, `
			SELECT id FROM tasks
			WHERE source_id=? AND state IN ('queued','retry_wait') AND next_attempt_ns<=?
			ORDER BY CASE WHEN source_id='earthcare' AND (lower(filename) LIKE '%.h5' OR lower(filename) LIKE '%.hdf5' OR lower(filename) LIKE '%.nc') THEN 0 ELSE 1 END,
				CASE state WHEN 'retry_wait' THEN 0 ELSE 1 END,
				CASE WHEN source_id='earthcare' THEN -expected_size ELSE 0 END,
				next_attempt_ns, id
			LIMIT 1`, sourceID, now.UnixNano()).Scan(&id)
	}
	if errors.Is(err, sql.ErrNoRows) && sourceID == "earthcare" {
		err = tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE source_id=? AND state='archive_check' AND next_attempt_ns<=?
			ORDER BY next_attempt_ns,id LIMIT 1`, sourceID, now.UnixNano()).Scan(&id)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return model.Task{}, false, nil
	}
	if err != nil {
		return model.Task{}, false, err
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE tasks
		SET state=CASE WHEN state='archive_check' THEN 'archive_checking' ELSE 'downloading' END,
		    attempts=attempts+CASE WHEN state='archive_check' THEN 0 ELSE 1 END,
		    started_at=?,next_attempt_ns=0,last_error='',updated_at=?
		WHERE id=? AND state IN ('queued','retry_wait','archive_check')`,
		stamp(now), stamp(now), id)
	if err != nil {
		return model.Task{}, false, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return model.Task{}, false, err
	}
	if changed != 1 {
		return model.Task{}, false, nil
	}
	if err := tx.Commit(); err != nil {
		return model.Task{}, false, err
	}
	// Pass a coalesced burst to another idle worker before starting I/O.
	s.transfers.Notify(sourceID)
	return s.claimedTask(ctx, id)
}

func (s *Store) claimedTask(ctx context.Context, id int64) (model.Task, bool, error) {
	task, err := s.Task(ctx, id)
	// Old tasks may have a display title instead of the URL's filename.
	if err == nil && task.ExcludedEarthCAREAsset() {
		return model.Task{}, false, s.SkipEarthCARECompanion(ctx, id)
	}
	return task, err == nil, err
}

func (s *Store) SkipEarthCARECompanion(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET state='skipped',started_at='',last_error='',updated_at=?
		WHERE id=? AND source_id='earthcare' AND state IN ('downloading','archive_checking','promoting')`, stamp(time.Now()), id)
	return err
}

func (s *Store) ClaimVerify(ctx context.Context, sourceID string) (model.Task, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return model.Task{}, false, err
	}
	defer tx.Rollback()
	var id int64
	err = tx.QueryRowContext(ctx, `
		SELECT id FROM tasks
		WHERE source_id=? AND state IN ('verifying','verify_wait') AND next_attempt_ns<=?
		ORDER BY CASE state WHEN 'verify_wait' THEN 0 ELSE 1 END, next_attempt_ns, id
		LIMIT 1`, sourceID, time.Now().UnixNano()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Task{}, false, nil
	}
	if err != nil {
		return model.Task{}, false, err
	}
	now := stamp(time.Now())
	result, err := tx.ExecContext(ctx, `
		UPDATE tasks SET state='promoting',next_attempt_ns=0,last_error='',updated_at=?
		WHERE id=? AND state IN ('verifying','verify_wait')`, now, id)
	if err != nil {
		return model.Task{}, false, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return model.Task{}, false, err
	}
	if changed != 1 {
		return model.Task{}, false, nil
	}
	if err := tx.Commit(); err != nil {
		return model.Task{}, false, err
	}
	// Pass a coalesced burst to another idle worker before starting I/O.
	s.verifications.Notify(sourceID)
	return s.claimedTask(ctx, id)
}

// Preserve the first transfer start across retries, independently of the claim timestamp.
func (s *Store) StartERA5Download(ctx context.Context, id int64) error {
	result, err := s.db.ExecContext(ctx, `UPDATE tasks SET download_started_at=CASE WHEN download_started_at='' THEN ? ELSE download_started_at END,
            download_finished_at='' WHERE id=? AND source_id='era5' AND state='downloading'`, stamp(time.Now()), id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return sql.ErrNoRows
	}
	return err
}

func (s *Store) MarkDownloaded(ctx context.Context, task model.Task, stagingPath string, observedSize int64) error {
	now := stamp(time.Now())
	result, err := s.db.ExecContext(ctx, `
		UPDATE tasks
		SET state='verifying',download_finished_at=CASE WHEN source_id='era5' THEN ? ELSE download_finished_at END,
		    staging_path=?,observed_size=?,next_attempt_ns=0,last_error='',missing_404_count=0,first_404_at='',updated_at=?
		WHERE id=? AND source_id=? AND state='downloading' AND attempts=? AND started_at=?`, now, stagingPath, observedSize, now, task.ID, task.SourceID, task.Attempts, stamp(task.StartedAt))
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("transfer claim is no longer current")
	}
	s.verifications.Notify(task.SourceID)
	return nil
}

func (s *Store) RetryTransfer(ctx context.Context, id int64, cause error, delay time.Duration) error {
	if delay < time.Second {
		delay = time.Second
	}
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
		UPDATE tasks
		SET state='retry_wait',next_attempt_ns=?,last_error=?,updated_at=?
		WHERE id=?`, now.Add(delay).UnixNano(), safeError(cause), stamp(now), id)
	return err
}

// DeferTransfer releases a claim without consuming an upstream attempt.
func (s *Store) DeferTransfer(ctx context.Context, task model.Task, cause error, delay time.Duration) error {
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET state='retry_wait',attempts=attempts-1,next_attempt_ns=?,last_error=?,updated_at=?
		WHERE id=? AND state='downloading' AND attempts=? AND attempts>0 AND started_at=?`,
		now.Add(delay).UnixNano(), safeError(cause), stamp(now), task.ID, task.Attempts, stamp(task.StartedAt))
	return err
}

// FinishTransferFailure commits the failure decision and its 404 evidence in
// one update. The claim number prevents a stale worker from replacing a newer claim.
func (s *Store) FinishTransferFailure(ctx context.Context, task model.Task, cause error, delay time.Duration, missing404, terminal bool, now time.Time) error {
	if delay < time.Second {
		delay = time.Second
	}
	state := "retry_wait"
	next := now.Add(delay).UnixNano()
	if terminal {
		state, next = "failed", 0
	}
	missing := 0
	if missing404 {
		missing = 1
	}
	result, err := s.db.ExecContext(ctx, `UPDATE tasks SET state=?,next_attempt_ns=?,last_error=?,updated_at=?,
		missing_404_count=missing_404_count+?,
		first_404_at=CASE WHEN ?=1 AND first_404_at='' THEN ? ELSE first_404_at END
		WHERE id=? AND state='downloading' AND attempts=?`, state, next, safeError(cause), stamp(now), missing, missing, stamp(now), task.ID, task.Attempts)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return errors.New("transfer claim is no longer current")
	}
	return nil
}

func (s *Store) WaitForAuth(ctx context.Context, id int64, cause error) error {
	now := stamp(time.Now())
	_, err := s.db.ExecContext(ctx, `
		UPDATE tasks
		SET state='waiting_auth',next_attempt_ns=0,last_error=?,updated_at=?
		WHERE id=?`, safeError(cause), now, id)
	return err
}

func (s *Store) ReleaseWaitingAuth(ctx context.Context, sourceID, accessKey string) error {
	now := stamp(time.Now())
	result, err := s.db.ExecContext(ctx, `
		UPDATE tasks
		SET state='queued',last_error='',updated_at=?
		WHERE source_id=? AND state='waiting_auth'
		AND (?='' OR (collection_id GLOB ?)=?)`, now, sourceID, accessKey,
		sourceaccess.JAXACollectionPrefix+"*", accessKey == sourceaccess.JAXAAccessKey)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if n > 0 {
		s.transfers.Notify(sourceID)
	}
	return err
}

func (s *Store) RetryVerification(ctx context.Context, id int64, cause error, delay time.Duration) error {
	if delay < time.Second {
		delay = time.Second
	}
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
		UPDATE tasks
		SET state='verify_wait',next_attempt_ns=?,last_error=?,updated_at=?
		WHERE id=?`, now.Add(delay).UnixNano(), safeError(cause), stamp(now), id)
	return err
}

func (s *Store) Redownload(ctx context.Context, id int64, cause error, delay time.Duration) error {
	if delay < time.Second {
		delay = time.Second
	}
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
		UPDATE tasks
		SET state='retry_wait',staging_path='',observed_size=0,sha256='',next_attempt_ns=?,last_error=?,updated_at=?
		WHERE id=?`, now.Add(delay).UnixNano(), safeError(cause), stamp(now), id)
	return err
}

func (s *Store) Complete(ctx context.Context, id int64, archivePath, digest string, size int64) error {
	return s.CompleteWithOfficial(ctx, id, archivePath, digest, size, "", "", "")
}

func (s *Store) CompleteWithOfficial(ctx context.Context, id int64, archivePath, digest string, size int64, status, algorithm, value string) error {
	return s.completeWithOfficial(ctx, id, archivePath, digest, size, status, algorithm, value, "", "")
}

func (s *Store) completeWithOfficial(ctx context.Context, id int64, archivePath, digest string, size int64, status, algorithm, value, expectedState, claim string) error {
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `
		UPDATE tasks
		SET state='done',archive_path=?,sha256=?,observed_size=?,official_checksum_status=?,official_checksum_algorithm=?,official_checksum_value=?,staging_path='',completed_at=?,last_error='',next_attempt_ns=0,updated_at=?
		WHERE id=? AND (?='' OR (state=? AND started_at=?))`, archivePath, digest, size, status, algorithm, value, stamp(now), stamp(now), id, expectedState, expectedState, claim)
	if err != nil {
		return err
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if updated != 1 {
		return errors.New("completed task not found")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO `+archiveEventTable(status == model.ArchiveAdoptedLocal)+`(task_id) VALUES(?)
		ON CONFLICT(task_id) DO UPDATE SET next_attempt_ns=0,attempts=0`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordArchiveAudit updates checksum evidence only. The sidecar is never
// allowed to change the download state, SHA-256, archived file path or
// completion event. The expected local SHA-256 and archive path act as an
// optimistic concurrency guard against races with ordinary downloads.
func (s *Store) RecordArchiveAudit(ctx context.Context, id int64, archivePath, digest, status, algorithm, value string) error {
	if id <= 0 || archivePath == "" || len(digest) != 64 ||
		(status != "verified" && status != "local_only") ||
		(status == "verified" && (algorithm == "" || value == "")) ||
		(status == "local_only" && (algorithm != "" || value != "")) {
		return errors.New("invalid archived checksum audit")
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET official_checksum_status=?,
			official_checksum_algorithm=?,official_checksum_value=?
		WHERE id=? AND state='done' AND official_checksum_status=''
		AND archive_path=? AND sha256=?`,
		status, algorithm, value, id, archivePath, digest)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		// A successful sidecar write may be acknowledged by the downloader
		// just before the sidecar itself crashes. Accept an exact replay so
		// retrying a result never marks valid archived files as stale.
		var existingStatus, existingAlgorithm, existingValue string
		err := s.db.QueryRowContext(ctx, `SELECT official_checksum_status,official_checksum_algorithm,official_checksum_value
			FROM tasks WHERE id=? AND state='done' AND archive_path=? AND sha256=?`,
			id, archivePath, digest).Scan(&existingStatus, &existingAlgorithm, &existingValue)
		if err == nil && existingStatus == status && existingAlgorithm == algorithm && existingValue == value {
			return nil
		}
		return errors.New("archive audit rejected: stale task or different verification evidence")
	}
	return nil
}

func (s *Store) PendingArchiveEvents(ctx context.Context, limit int) ([]model.Task, error) {
	return s.pendingArchiveEvents(ctx, limit, false)
}

// Reconciled files get their own notification lane so a slow legacy catalogue
// lookup cannot hold up freshly checked archive proofs and vice versa.
func (s *Store) PendingReconciledArchiveEvents(ctx context.Context, limit int) ([]model.Task, error) {
	return s.pendingArchiveEvents(ctx, limit, true)
}

func (s *Store) pendingArchiveEvents(ctx context.Context, limit int, reconciled bool) ([]model.Task, error) {
	now := time.Now().UnixNano()
	rows, err := s.db.QueryContext(ctx, taskSelect+`
		WHERE state='done' AND id IN (SELECT task_id FROM archive_event_outbox WHERE next_attempt_ns<=?
		  UNION ALL SELECT task_id FROM earthcare_local_archive_outbox WHERE next_attempt_ns<=? AND ?)
		  AND (source_id='earthcare' AND (official_checksum_status=? OR (official_checksum_status='verified' AND
		       official_checksum_algorithm='SHA256' AND official_checksum_value=sha256)))=?
		ORDER BY id LIMIT ?`, now, now, reconciled, model.ArchiveAdoptedLocal, reconciled, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []model.Task
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		pending = append(pending, task)
	}
	return pending, rows.Err()
}

// Keep local adoptions out of the legacy queue so rolling back cannot send
// their digests to a receiver that assumes they were verified against ESA.
func archiveEventTable(adoptedLocal bool) string {
	if adoptedLocal {
		return "earthcare_local_archive_outbox"
	}
	return "archive_event_outbox"
}

func (s *Store) RetryArchiveEvent(ctx context.Context, taskID int64, adoptedLocal bool, delay time.Duration) error {
	_, err := s.db.ExecContext(ctx, `UPDATE `+archiveEventTable(adoptedLocal)+`
		SET next_attempt_ns=?,attempts=attempts+1 WHERE task_id=?`, time.Now().Add(delay).UnixNano(), taskID)
	return err
}

func (s *Store) AcknowledgeArchiveEvent(ctx context.Context, taskID int64, adoptedLocal bool) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM `+archiveEventTable(adoptedLocal)+` WHERE task_id=?`, taskID)
	return err
}

func (s *Store) Fail(ctx context.Context, id int64, cause error) error {
	now := stamp(time.Now())
	_, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET state='failed',last_error=?,updated_at=? WHERE id=?`,
		safeError(cause), now, id)
	return err
}

func (s *Store) RetryTask(ctx context.Context, id int64) error {
	now := stamp(time.Now())
	var source string
	err := s.db.QueryRowContext(ctx, `
		UPDATE tasks
		SET state=CASE WHEN state IN ('archive_check','archive_review') OR (source_id='earthcare' AND next_attempt_ns=?)
		    THEN 'archive_check' ELSE 'queued' END,
		    next_attempt_ns=0,last_error='',missing_404_count=0,first_404_at='',updated_at=?
		WHERE id=? AND state IN ('failed','retry_wait','verify_wait','waiting_auth','archive_check','archive_review')
		  AND (source_id<>'earthcare' OR NOT `+sourceaccess.EarthCAREExcludedSQL("filename")+`) RETURNING source_id`, legacyArchiveHoldNS, now, id).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("task is not retryable")
	}
	if err == nil {
		s.transfers.Notify(source)
	}
	return err
}

func (s *Store) Task(ctx context.Context, id int64) (model.Task, error) {
	row := s.db.QueryRowContext(ctx, taskSelect+` WHERE id=?`, id)
	return scanTask(row)
}

func (s *Store) TaskByKey(ctx context.Context, key string) (model.Task, error) {
	row := s.db.QueryRowContext(ctx, taskSelect+` WHERE task_key=?`, key)
	return scanTask(row)
}

func (s *Store) Tasks(ctx context.Context, sourceID, state string, limit int) ([]model.Task, error) {
	if limit < 1 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	query := taskSelect + ` WHERE 1=1`
	args := make([]any, 0, 3)
	if sourceID = strings.TrimSpace(sourceID); sourceID != "" {
		query += ` AND source_id=?`
		args = append(args, sourceID)
	}
	if state = strings.TrimSpace(state); state != "" {
		query += ` AND state=?`
		args = append(args, state)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.Task, 0, limit)
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, task)
	}
	return out, rows.Err()
}

func (s *Store) TasksByIDs(ctx context.Context, ids []int64) ([]model.Task, error) {
	if len(ids) == 0 {
		return []model.Task{}, nil
	}
	rows, err := s.queryTasksByIDs(ctx, taskSelect, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.Task, 0, len(ids))
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, task)
	}
	return out, rows.Err()
}

func (s *Store) TaskStatuses(ctx context.Context, ids []int64) ([]model.TaskStatus, error) {
	out := make([]model.TaskStatus, 0, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.queryTasksByIDsDB(ctx, s.statusDB, "SELECT state,last_error FROM tasks", ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item model.TaskStatus
		if err := rows.Scan(&item.State, &item.LastError); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// ReservedCapacity counts full file sizes for downloader tasks that have not
// reached the archive. Tasks are unique even when several orders share them.
func (s *Store) ReservedCapacity(ctx context.Context, collection string, year int) (model.ReservedCapacity, error) {
	// The centre builds these suffixes from the official observation start.
	// MAAP appends an item ID after the date. Older EarthCARE tasks may still
	// use an undivided YYYYMMDD suffix.
	stamp := strconv.Itoa(year)
	var out model.ReservedCapacity
	err := s.statusDB.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(CASE WHEN observed_size>0 THEN observed_size WHEN expected_size>0 THEN expected_size ELSE 0 END),0),
		       COUNT(*) - COUNT(CASE WHEN observed_size>0 OR expected_size>0 THEN 1 END),
		       COUNT(*)
		FROM tasks WHERE collection_id=?
		  AND state IN ('queued','retry_wait','downloading','waiting_auth','verifying','verify_wait','promoting')
		  AND CASE
		    WHEN source_id='earthcare' AND relative_dir GLOB 'EarthCARE/MAAP/*' THEN
		      relative_dir GLOB ? OR relative_dir GLOB ?
		    WHEN source_id='earthcare' AND substr(relative_dir,-9,1)='/' THEN substr(relative_dir,-8,4)=?
		    ELSE substr(relative_dir,-10,4)=? END`, collection,
		"EarthCARE/MAAP/*/"+stamp+"/[0-9][0-9]/[0-9][0-9]",
		"EarthCARE/MAAP/*/"+stamp+"/[0-9][0-9]/[0-9][0-9]/*", stamp, stamp).Scan(&out.KnownBytes, &out.UnsizedFiles, &out.Files)
	return out, err
}

func (s *Store) queryTasksByIDs(ctx context.Context, query string, ids []int64) (*sql.Rows, error) {
	return s.queryTasksByIDsDB(ctx, s.db, query, ids)
}

func (s *Store) queryTasksByIDsDB(ctx context.Context, db *sql.DB, query string, ids []int64) (*sql.Rows, error) {
	if len(ids) > 500 {
		return nil, errors.New("at most 500 task ids may be queried at once")
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for index, id := range ids {
		if id <= 0 {
			return nil, errors.New("task ids must be positive")
		}
		placeholders[index] = "?"
		args[index] = id
	}
	return db.QueryContext(ctx, query+` WHERE id IN (`+strings.Join(placeholders, ",")+`) ORDER BY id`, args...)
}

// StateCounts returns an immutable snapshot of queue counts for every source.
func (s *Store) StateCounts(ctx context.Context) (map[string]map[string]int, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	select {
	case s.statusGate <- struct{}{}:
		defer func() { <-s.statusGate }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if time.Since(s.statusAt) < 3*time.Second {
		return s.statusCounts, nil
	}
	rows, err := s.statusDB.QueryContext(ctx, `SELECT source_id,state,count(*) FROM tasks GROUP BY source_id,state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]map[string]int)
	for rows.Next() {
		var source, state string
		var count int
		if err := rows.Scan(&source, &state, &count); err != nil {
			return nil, err
		}
		if out[source] == nil {
			out[source] = make(map[string]int)
		}
		out[source][state] = count
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.statusCounts, s.statusAt = out, time.Now()
	return out, nil
}

const taskSelect = `
SELECT id,task_key,source_id,collection_id,granule_id,asset_id,filename,url,auth_ref,relative_dir,
       expected_size,etag,media_type,state,attempts,next_attempt_ns,observed_size,sha256,
       official_checksum_status,official_checksum_algorithm,official_checksum_value,staging_path,
       archive_path,last_error,requested_at,started_at,completed_at,updated_at,missing_404_count,first_404_at,download_started_at,download_finished_at
FROM tasks`

type scanner interface {
	Scan(...any) error
}

func scanTask(row scanner) (model.Task, error) {
	var task model.Task
	var nextAttemptNS int64
	var requested, started, completed, updated, first404, downloadStart, downloadEnd string
	err := row.Scan(
		&task.ID, &task.Key, &task.SourceID, &task.CollectionID, &task.GranuleID, &task.AssetID,
		&task.Name, &task.URL, &task.AuthRef, &task.RelativeDir, &task.Size, &task.ETag, &task.MediaType,
		&task.State, &task.Attempts, &nextAttemptNS, &task.ObservedSize, &task.SHA256,
		&task.OfficialChecksumStatus, &task.OfficialChecksumAlgorithm, &task.OfficialChecksumValue, &task.StagingPath,
		&task.ArchivePath, &task.LastError, &requested, &started, &completed, &updated, &task.Missing404Count, &first404, &downloadStart, &downloadEnd,
	)
	if err != nil {
		return model.Task{}, err
	}
	task.RequestedAt = parseStamp(requested)
	task.StartedAt = parseStamp(started)
	task.DownloadStartedAt = parseStamp(downloadStart)
	task.DownloadFinishedAt = parseStamp(downloadEnd)
	task.CompletedAt = parseStamp(completed)
	task.UpdatedAt = parseStamp(updated)
	task.First404At = parseStamp(first404)
	if task.State == "done" && task.OfficialChecksumStatus == "" {
		// Do not present pre-upgrade archives as officially verified.
		task.OfficialChecksumStatus = "legacy_local_only"
	}
	if nextAttemptNS > 0 {
		task.NextAttemptAt = time.Unix(0, nextAttemptNS).UTC()
	}
	return task, nil
}

func stamp(value time.Time) string {
	return value.UTC().Format(time.RFC3339Nano)
}

func parseStamp(value string) time.Time {
	if value == "" {
		return time.Time{}
	}
	parsed, _ := time.Parse(time.RFC3339Nano, value)
	return parsed.UTC()
}

func safeError(err error) string {
	if err == nil {
		return ""
	}
	value := strings.TrimSpace(err.Error())
	if len(value) > 2000 {
		value = value[:2000]
	}
	return value
}

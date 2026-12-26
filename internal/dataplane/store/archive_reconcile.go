package store

import (
	"context"
	"encoding/hex"
	"errors"
	"math"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
)

// The EarthCARE directory migration held these tasks at the maximum retry
// timestamp. Promote those holds to archive checks without opening a transfer.
const legacyArchiveHoldNS = math.MaxInt64

func canReconcileExistingArchive(task model.Task) bool {
	switch task.State {
	case "queued", "retry_wait", "waiting_auth", "failed":
		return task.StagingPath == ""
	default:
		return false
	}
}

func isHeldArchive(task model.Task) bool {
	return task.SourceID == "earthcare" && task.State == "retry_wait" &&
		!task.NextAttemptAt.IsZero() && task.NextAttemptAt.UnixNano() == legacyArchiveHoldNS
}

func (s *Store) QueueHeldEarthCAREChecks(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET state='archive_check',next_attempt_ns=0,updated_at=?
		WHERE source_id='earthcare' AND state='retry_wait' AND next_attempt_ns=?`, stamp(time.Now()), legacyArchiveHoldNS)
	return err
}

// DeferArchiveCheck accepts results only from a worker that still owns its
// claim. A permanent conflict stays visible and can be rechecked explicitly.
func (s *Store) DeferArchiveCheck(ctx context.Context, task model.Task, cause error, retryAt time.Time) error {
	state, due := "archive_review", int64(0)
	if !retryAt.IsZero() {
		state, due = "archive_check", retryAt.UnixNano()
	}
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET state=?,next_attempt_ns=?,last_error=?,updated_at=?
		WHERE id=? AND state='archive_checking' AND started_at=?`, state, due, safeError(cause), stamp(time.Now()), task.ID, stamp(task.StartedAt))
	return err
}

// CompleteArchiveCheck advances the original task and queues the normal
// archive event in the same transaction. No order references are replaced.
func (s *Store) CompleteArchiveCheck(ctx context.Context, task model.Task, path, digest string, size int64, status string) error {
	if task.SourceID != "earthcare" || task.State != "archive_checking" || size <= 0 || size != task.Size || len(digest) != 64 || path == "" {
		return errors.New("invalid archive check result")
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return errors.New("invalid archive SHA-256")
	}
	switch status {
	case model.ArchiveAdoptedLocal:
		return s.completeWithOfficial(ctx, task.ID, path, digest, size, status, "", "", task.State, stamp(task.StartedAt))
	case "verified":
		return s.completeWithOfficial(ctx, task.ID, path, digest, size, status, "SHA256", digest, task.State, stamp(task.StartedAt))
	default:
		return errors.New("invalid archive verification method")
	}
}

// BeginEarthCAREArchiveCheck keeps the original claim and refunds the unused transfer attempt.
func (s *Store) BeginEarthCAREArchiveCheck(ctx context.Context, task model.Task, dir string) (model.Task, error) {
	if task.SourceID != "earthcare" || task.State != "downloading" || task.Attempts < 1 || dir == "" {
		return task, errors.New("invalid EarthCARE transfer claim")
	}
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET state='archive_checking',relative_dir=?,attempts=attempts-1,updated_at=?
		WHERE id=? AND source_id='earthcare' AND state='downloading' AND attempts=? AND started_at=?
		AND relative_dir=? AND expected_size=? AND url=?`, dir, stamp(time.Now()), task.ID, task.Attempts, stamp(task.StartedAt), task.RelativeDir, task.Size, task.URL)
	if err != nil {
		return task, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return task, err
	}
	if n != 1 {
		return task, errors.New("EarthCARE transfer claim changed")
	}
	task.State, task.RelativeDir = "archive_checking", dir
	task.Attempts--
	return task, nil
}

package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
)

const ERA5TransferLimit = 2
const ERA5ArchiveLimit = 1
const ERA5GEEBatchLimit = 64

const waitingToStartCDS = "stage IN ('pending','submitting','submitted','upstream_queued','cancel_requested')"
const activeUpstreamCDS = "(" + waitingToStartCDS + " OR stage='upstream_running')"

// Recheck under the admission lock for both new work and deferred batches.
const cdsAvailable = `(SELECT count(*) FROM era5_daily_batches WHERE ` + waitingToStartCDS + `) < ?
    AND (SELECT count(*) FROM era5_daily_batches WHERE ` + activeUpstreamCDS + `) < ?`

// A pending reservation keeps its rank when an administrator lowers the limit.
// A request that has already started submission always counts ahead of it.
func pendingCDSAvailable(id string) string {
	preceding := ` AND (x.stage<>'pending' OR x.id<` + id + `)`
	return `(SELECT count(*) FROM era5_daily_batches x WHERE ` + waitingToStartCDS + preceding + `) < ?
		AND (SELECT count(*) FROM era5_daily_batches x WHERE ` + activeUpstreamCDS + preceding + `) < ?`
}

var era5Transfers = era5StageList("transfer")

const waitingERA5CDS = "stage='cds_wait' AND next_attempt_ns<=?"

const activeERA5Batch = "stage NOT IN ('done','failed')"
const liveERA5BatchOrder = "state NOT IN ('done','cancelled','canceled')"
const liveERA5Order = "state NOT IN ('done','failed','cancelled','canceled')"

type ERA5Timing struct {
	SubmittedAt        string `json:"submitted_at,omitempty"`
	RunningAt          string `json:"running_at,omitempty"`
	ReadyAt            string `json:"ready_at,omitempty"`
	DownloadStartedAt  string `json:"download_started_at,omitempty"`
	DownloadFinishedAt string `json:"download_finished_at,omitempty"`
	ArchivedAt         string `json:"archived_at,omitempty"`
}

type ERA5Batch struct {
	claimStage string
	claimDue   int64
	ERA5Timing
	OnDemandPart
	Order     DownloadRequest
	Failures  int
	LastError string
}

type ERA5Plan struct {
	CDSThrough   time.Time
	GEEThrough   time.Time
	Parts        []ERA5Batch
	CDSAvailable bool
	GEEActive    int
	CDSWaiting   bool
}

// Move the former one-batch checkpoint without resubmitting its CDS job.
func recoverERA5Batches(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO era5_daily_batches(request_id,start_ts,end_ts,inputs_json,stage,job_id,next_attempt_ns,failure_count,last_error)
		SELECT p.request_id,p.start_ts,p.end_ts,p.inputs_json,
		 CASE WHEN p.stage<>'archiving' AND EXISTS (
		  SELECT 1 FROM era5_result_manifest m WHERE m.request_id=p.request_id AND m.job_id=p.job_id
		 ) THEN 'transfer_queued' ELSE p.stage END,p.job_id,r.next_attempt_ns,r.failure_count,r.last_error
		FROM era5_order_parts p JOIN era5_daily_requests d ON d.request_id=p.request_id
		 JOIN download_requests r ON r.id=p.request_id AND r.cursor_ts=p.start_ts
		WHERE (p.job_id<>'' OR p.stage='submitting') AND r.`+liveERA5Order); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO era5_result_slices(downloader_task_id,start_ts,end_ts,inputs_json)
		SELECT m.downloader_task_id,p.start_ts,p.end_ts,p.inputs_json
		FROM era5_result_manifest m JOIN era5_order_parts p ON p.request_id=m.request_id AND p.job_id=m.job_id
		 JOIN era5_daily_requests d ON d.request_id=p.request_id
		ON CONFLICT(downloader_task_id) DO NOTHING`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM era5_order_parts WHERE request_id IN (
		SELECT d.request_id FROM era5_daily_requests d JOIN download_requests r ON r.id=d.request_id WHERE r.`+liveERA5Order+`)`); err != nil {
		return err
	}
	// A crash after enqueue can leave a ready batch with an existing task.
	// Count it against transfer capacity immediately on restart.
	if _, err := tx.ExecContext(ctx, `UPDATE era5_daily_batches SET stage='transfer_queued'
 WHERE stage='result_ready' AND EXISTS (SELECT 1 FROM era5_result_manifest m
 WHERE m.request_id=era5_daily_batches.request_id AND m.job_id=era5_daily_batches.job_id)`); err != nil {
		return err
	}
	// A claimed stage may be resumed. The submitting stage still requires its
	// upstream job ID to have been recorded before the request was interrupted.
	_, err := tx.ExecContext(ctx, `UPDATE era5_daily_batches SET claimed=0 WHERE claimed<>0`)
	return err
}

func (s *Store) ERA5Plan(ctx context.Context, order DownloadRequest) (ERA5Plan, error) {
	cds, gee, err := s.era5PlannedThrough(ctx, order)
	plan := ERA5Plan{CDSThrough: cds, GEEThrough: gee}
	if err != nil {
		return plan, err
	}
	limits, err := s.ERA5CDSLimits(ctx)
	if err != nil {
		return plan, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT
		`+cdsAvailable+`,
		COUNT(CASE WHEN stage='gee_pending' THEN 1 END),
		COUNT(CASE WHEN `+waitingERA5CDS+` THEN 1 END) > 0
		FROM era5_daily_batches`, limits.Queue, limits.Upstream, time.Now().UnixNano()).Scan(&plan.CDSAvailable, &plan.GEEActive, &plan.CDSWaiting); err != nil {
		return plan, err
	}
	plan.Parts, err = s.ERA5OrderBatches(ctx, order)
	return plan, err
}

func (s *Store) era5PlannedThrough(ctx context.Context, order DownloadRequest) (time.Time, time.Time, error) {
	var cds, gee string
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(c.through_ts,r.cursor_ts),
		COALESCE(g.through_ts,c.through_ts,r.cursor_ts) FROM download_requests r
		LEFT JOIN era5_daily_plans c ON c.request_id=r.id
		LEFT JOIN era5_daily_gee_plans g ON g.request_id=r.id WHERE r.id=?`, order.ID).Scan(&cds, &gee)
	return parseDownloadTime(cds), parseDownloadTime(gee), err
}

type ERA5BatchSummary struct {
	Through time.Time `json:"planned_until"`
	Active  int       `json:"active"`
	Done    int       `json:"done"`
	Failed  int       `json:"failed"`
	Waiting int       `json:"waiting"`
}

func (s *Store) ERA5BatchSummary(ctx context.Context, order DownloadRequest) (ERA5BatchSummary, error) {
	cds, gee, err := s.era5PlannedThrough(ctx, order)
	through := cds
	if gee.Before(through) {
		through = gee
	}
	summary := ERA5BatchSummary{Through: through}
	if err != nil {
		return summary, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT
		COUNT(CASE WHEN `+activeERA5Batch+` AND stage<>'cds_wait' THEN 1 END),
		COUNT(CASE WHEN stage='done' THEN 1 END),
		COUNT(CASE WHEN stage='failed' THEN 1 END),
		COUNT(CASE WHEN stage='cds_wait' THEN 1 END)
		FROM era5_daily_batches WHERE request_id=?`, order.ID).
		Scan(&summary.Active, &summary.Done, &summary.Failed, &summary.Waiting)
	return summary, err
}

const era5BatchColumns = "id,start_ts,end_ts,inputs_json,stage,job_id,failure_count,last_error,next_attempt_ns," + era5TimingColumns

func scanERA5Batch(row interface{ Scan(...any) error }, order DownloadRequest) (ERA5Batch, error) {
	batch := ERA5Batch{Order: order}
	var start, end, inputs string
	err := row.Scan(&batch.ID, &start, &end, &inputs, &batch.Stage, &batch.JobID, &batch.Failures, &batch.LastError, &batch.claimDue, &batch.SubmittedAt, &batch.RunningAt, &batch.ReadyAt, &batch.DownloadStartedAt, &batch.DownloadFinishedAt, &batch.ArchivedAt)
	if err != nil {
		return batch, err
	}
	batch.claimStage = batch.Stage
	batch.Start, batch.End = parseDownloadTime(start), parseDownloadTime(end)
	batch.Submission.CollectionID = order.CollectionID
	err = json.Unmarshal([]byte(inputs), &batch.Submission.Inputs)
	return batch, err
}

func (s *Store) ERA5OrderBatches(ctx context.Context, order DownloadRequest) ([]ERA5Batch, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+era5BatchColumns+` FROM era5_daily_batches
		WHERE request_id=? AND stage<>'done' ORDER BY stage='failed',start_ts,id`, order.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var batches []ERA5Batch
	for rows.Next() {
		batch, err := scanERA5Batch(rows, order)
		if err != nil {
			return nil, err
		}
		batches = append(batches, batch)
	}
	return batches, rows.Err()
}

// ERA5OverlappingBatches provides the exact fields already reserved for other
// orders. The planner keeps these dates incomplete until the fields land.
func (s *Store) ERA5OverlappingBatches(ctx context.Context, order DownloadRequest, start, end time.Time) ([]ERA5Batch, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+era5BatchColumns+` FROM era5_daily_batches
		WHERE request_id<>? AND start_ts<? AND end_ts>? AND `+activeERA5Batch+`
		AND request_id IN (SELECT id FROM download_requests WHERE collection_id=? AND `+liveERA5BatchOrder+`)`,
		order.ID, formatTime(end), formatTime(start), order.CollectionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var batches []ERA5Batch
	for rows.Next() {
		batch, err := scanERA5Batch(rows, order)
		if err != nil {
			return nil, err
		}
		batches = append(batches, batch)
	}
	return batches, rows.Err()
}

func (s *Store) lockERA5Admission(ctx context.Context, tx *sql.Tx) error {
	if !s.postgres {
		return nil
	}
	_, err := tx.ExecContext(ctx, `LOCK TABLE era5_daily_batches IN SHARE ROW EXCLUSIVE MODE`)
	return err
}

func (s *Store) ReserveERA5Batch(ctx context.Context, order DownloadRequest, part OnDemandPart) (bool, error) {
	if part.Stage != "pending" && part.Stage != "gee_pending" {
		return false, ErrERA5Transition
	}
	encoded, err := json.Marshal(part.Submission.Inputs)
	if err != nil {
		return false, err
	}
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := s.lockERA5Admission(ctx, tx); err != nil {
		return false, err
	}
	available, limitArgs := "(SELECT count(*) FROM era5_daily_batches WHERE stage='gee_pending') < ?", []any{ERA5GEEBatchLimit}
	if part.Stage == "pending" {
		limits, err := readERA5CDSLimits(ctx, tx)
		if err != nil {
			return false, err
		}
		available, limitArgs = cdsAvailable, []any{limits.Queue, limits.Upstream}
	}
	args := []any{order.ID, formatTime(part.Start), formatTime(part.End), string(encoded), part.Stage, order.ID}
	result, err := tx.ExecContext(ctx, `INSERT INTO era5_daily_batches(request_id,start_ts,end_ts,inputs_json,stage)
		SELECT ?,?,?,?,? WHERE EXISTS(SELECT 1 FROM download_requests WHERE id=? AND state='discovering')
		AND `+available,
		append(args, limitArgs...)...)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil || count == 0 {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	s.work.batches.Notify(era5Phases[part.Stage])
	return true, nil
}

func (s *Store) ClaimERA5Batch(ctx context.Context, phase string) (ERA5Batch, bool, error) {
	b, ok, err := s.claimERA5Batch(ctx, phase)
	if ok {
		s.work.batches.Notify(phase)
	}
	return b, ok, err
}

func (s *Store) claimERA5Batch(ctx context.Context, phase string) (ERA5Batch, bool, error) {
	stages := era5StageList(phase)
	if stages == "" {
		return ERA5Batch{}, false, errors.New("invalid ERA5 batch phase")
	}
	var id, orderID int64
	var stage string
	now := time.Now().UnixNano()
	query := `SELECT b.id,b.request_id,b.stage FROM era5_daily_batches b
		JOIN download_requests r ON r.id=b.request_id WHERE b.claimed=0 AND r.` + liveERA5BatchOrder + `
		AND b.stage IN (` + stages + `) AND b.next_attempt_ns<=?`
	args := []any{now}
	if phase == "submit" {
		limits, err := s.ERA5CDSLimits(ctx)
		if err != nil {
			return ERA5Batch{}, false, err
		}
		query += ` AND (b.stage<>'pending' OR (` + pendingCDSAvailable("b.id") + `))
			AND (b.stage<>'cds_wait' OR (` + cdsAvailable + `))`
		args = append(args, limits.Queue, limits.Upstream, limits.Queue, limits.Upstream)
	}
	query += ` ORDER BY CASE WHEN b.stage='cds_wait' THEN b.start_ts ELSE '' END,b.next_attempt_ns,b.id LIMIT 1`
	err := s.db.QueryRowContext(ctx, query, args...).Scan(&id, &orderID, &stage)
	if errors.Is(err, sql.ErrNoRows) {
		return ERA5Batch{}, false, nil
	}
	if err != nil {
		return ERA5Batch{}, false, err
	}
	order, err := s.DownloadRequest(ctx, orderID)
	if err != nil {
		return ERA5Batch{}, false, err
	}
	if stage == "result_ready" {
		// Reserve capacity before enqueueing. A claimed result can already have a
		// downloader task even if the worker has not committed transfer_queued yet.
		tx, err := s.writer.BeginTx(ctx, nil)
		if err != nil {
			return ERA5Batch{}, false, err
		}
		defer tx.Rollback()
		if err = s.lockERA5Admission(ctx, tx); err != nil {
			return ERA5Batch{}, false, err
		}
		batch, err := scanERA5Batch(tx.QueryRowContext(ctx, `UPDATE era5_daily_batches SET claimed=1
			WHERE id=? AND claimed=0 AND stage='result_ready' AND next_attempt_ns<=?
			AND EXISTS (SELECT 1 FROM download_requests r WHERE r.id=era5_daily_batches.request_id AND r.`+liveERA5BatchOrder+`)
			AND (SELECT count(*) FROM era5_daily_batches WHERE stage IN (`+era5Transfers+`) OR (stage='result_ready' AND claimed=1)) < ?
			RETURNING `+era5BatchColumns, id, now, ERA5TransferLimit), order)
		if errors.Is(err, sql.ErrNoRows) {
			return ERA5Batch{}, false, nil
		}
		if err != nil {
			return ERA5Batch{}, false, err
		}
		err = tx.Commit()
		return batch, err == nil, err
	}
	if stage == "cds_wait" {
		tx, err := s.writer.BeginTx(ctx, nil)
		if err != nil {
			return ERA5Batch{}, false, err
		}
		defer tx.Rollback()
		if err := s.lockERA5Admission(ctx, tx); err != nil {
			return ERA5Batch{}, false, err
		}
		limits, err := readERA5CDSLimits(ctx, tx)
		if err != nil {
			return ERA5Batch{}, false, err
		}
		batch, err := scanERA5Batch(tx.QueryRowContext(ctx, `UPDATE era5_daily_batches SET claimed=1,stage='pending'
			WHERE id=? AND claimed=0 AND stage='cds_wait' AND next_attempt_ns<=?
			AND EXISTS (SELECT 1 FROM download_requests r WHERE r.id=era5_daily_batches.request_id AND r.`+liveERA5BatchOrder+`)
			AND `+cdsAvailable+`
			RETURNING `+era5BatchColumns, id, now, limits.Queue, limits.Upstream), order)
		if errors.Is(err, sql.ErrNoRows) {
			return ERA5Batch{}, false, nil
		}
		if err != nil {
			return ERA5Batch{}, false, err
		}
		if err := mergeERA5Waiting(ctx, tx, &batch, now); err != nil {
			return ERA5Batch{}, false, err
		}
		err = tx.Commit()
		return batch, err == nil, err
	}
	batch, err := scanERA5Batch(s.writer.QueryRowContext(ctx, `UPDATE era5_daily_batches SET claimed=1
		WHERE id=? AND claimed=0 AND stage=? AND next_attempt_ns<=?
		AND EXISTS (SELECT 1 FROM download_requests r WHERE r.id=era5_daily_batches.request_id AND r.`+liveERA5BatchOrder+`)
		RETURNING `+era5BatchColumns, id, stage, now), order)
	if errors.Is(err, sql.ErrNoRows) {
		return ERA5Batch{}, false, nil
	}
	return batch, err == nil, err
}

// Combine consecutive identical GEE gaps under the admission lock. The
// submission checkpoint splits the range again if the live schema requires it.
func mergeERA5Waiting(ctx context.Context, tx *sql.Tx, batch *ERA5Batch, now int64) error {
	if _, dated := batch.Submission.Inputs["day"]; dated || batch.JobID != "" {
		return nil
	}
	limit := time.Date(batch.Start.Year(), batch.Start.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	original := batch.End
	for batch.End.Before(limit) {
		var end string
		err := tx.QueryRowContext(ctx, `DELETE FROM era5_daily_batches WHERE id=(
			SELECT id FROM era5_daily_batches WHERE request_id=? AND stage='cds_wait'
			AND job_id='' AND claimed=0 AND next_attempt_ns<=? AND start_ts=? AND end_ts>start_ts AND end_ts<=?
			AND inputs_json=(SELECT inputs_json FROM era5_daily_batches WHERE id=?) ORDER BY id LIMIT 1
		) RETURNING end_ts`, batch.Order.ID, now, formatTime(batch.End), formatTime(limit), batch.ID).Scan(&end)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return err
		}
		next := parseDownloadTime(end)
		if !next.After(batch.End) {
			return errors.New("invalid ERA5 waiting range")
		}
		batch.End = next
	}
	if batch.End.Equal(original) {
		return nil
	}
	return checkERA5Submission(tx.ExecContext(ctx, `UPDATE era5_daily_batches SET end_ts=? WHERE id=? AND claimed=1`, formatTime(batch.End), batch.ID))
}

func (s *Store) CheckpointERA5Submission(ctx context.Context, batch *ERA5Batch, end time.Time) error {
	if batch.claimStage != "pending" {
		return ErrERA5Transition
	}
	if err := s.checkpointERA5Submission(ctx, *batch, end); err != nil {
		return err
	}
	batch.claimStage = "submitting"
	batch.End = end
	return nil
}

func (s *Store) checkpointERA5Submission(ctx context.Context, batch ERA5Batch, end time.Time) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.lockERA5Admission(ctx, tx); err != nil {
		return err
	}
	limits, err := readERA5CDSLimits(ctx, tx)
	if err != nil {
		return err
	}
	var admitted bool
	if err := tx.QueryRowContext(ctx, `SELECT `+pendingCDSAvailable("?"), batch.ID, limits.Queue, batch.ID, limits.Upstream).Scan(&admitted); err != nil {
		return err
	}
	if !admitted {
		return ErrERA5AdmissionFull
	}
	if !end.Equal(batch.End) {
		result, err := tx.ExecContext(ctx, `INSERT INTO era5_daily_batches(request_id,start_ts,end_ts,inputs_json,stage)
			SELECT request_id,?,end_ts,inputs_json,'cds_wait' FROM era5_daily_batches
			WHERE id=? AND claimed=1 AND stage='pending' AND next_attempt_ns=? AND start_ts<? AND end_ts>?`,
			formatTime(end), batch.ID, batch.claimDue, formatTime(end), formatTime(end))
		if err := checkERA5Submission(result, err); err != nil {
			return err
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE era5_daily_batches SET stage='submitting',end_ts=?
		WHERE id=? AND claimed=1 AND stage='pending' AND next_attempt_ns=?`, formatTime(end), batch.ID, batch.claimDue)
	if err := checkERA5Submission(result, err); err != nil {
		return err
	}
	return tx.Commit()
}

func checkERA5Submission(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return errors.New("could not checkpoint ERA5 submission")
	}
	return nil
}

func (s *Store) UpdateERA5Batch(ctx context.Context, batch ERA5Batch, delay time.Duration) error {
	if !validERA5Transition(batch.claimStage, batch.Stage) {
		return ErrERA5Transition
	}
	encoded, err := json.Marshal(batch.Submission.Inputs)
	if err != nil {
		return err
	}
	updated, err := s.writer.ExecContext(ctx, `UPDATE era5_daily_batches
		SET stage=?,job_id=?,inputs_json=?,next_attempt_ns=?,failure_count=?,last_error=?,claimed=0,
		submitted_at=?,running_at=?,ready_at=?,download_started_at=?,download_finished_at=?,archived_at=? WHERE id=? AND claimed=1 AND stage=? AND next_attempt_ns=?`,
		batch.Stage, batch.JobID, string(encoded), time.Now().Add(delay).UnixNano(), batch.Failures, batch.LastError,
		batch.SubmittedAt, batch.RunningAt, batch.ReadyAt, batch.DownloadStartedAt, batch.DownloadFinishedAt, batch.ArchivedAt, batch.ID, batch.claimStage, batch.claimDue)
	if err != nil {
		return err
	}
	count, err := updated.RowsAffected()
	if err == nil && count != 1 {
		return sql.ErrNoRows
	}
	if err == nil {
		s.notifyERA5Result(batch, delay)
	}
	return err
}

// Through is the range already planned. Count a variable-day only after
// every one of its required batches has completed.
func (s *Store) AdvanceERA5Plan(ctx context.Context, order DownloadRequest, cds, gee time.Time, variables int, delay time.Duration) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO era5_daily_plans(request_id,through_ts) VALUES(?,?)
		ON CONFLICT(request_id) DO UPDATE SET through_ts=excluded.through_ts`, order.ID, formatTime(cds)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO era5_daily_gee_plans(request_id,through_ts) VALUES(?,?)
		ON CONFLICT(request_id) DO UPDATE SET through_ts=excluded.through_ts`, order.ID, formatTime(gee)); err != nil {
		return err
	}
	through := cds
	if gee.Before(through) {
		through = gee
	}
	rows, err := tx.QueryContext(ctx, `SELECT start_ts,end_ts,inputs_json,stage,last_error
		FROM era5_daily_batches WHERE request_id=? AND stage<>'done'`, order.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	type variableDay struct {
		variable string
		day      time.Time
	}
	incomplete := make(map[variableDay]struct{})
	cursor, failure, active := through, "", 0
	var failed bool
	for rows.Next() {
		var start, end, inputs, stage, message string
		if err := rows.Scan(&start, &end, &inputs, &stage, &message); err != nil {
			return err
		}
		var selection struct{ Variable []string }
		if err := json.Unmarshal([]byte(inputs), &selection); err != nil {
			return err
		}
		if stage == "failed" {
			failed, failure = true, message
		} else {
			active++
		}
		first, last := parseDownloadTime(start), parseDownloadTime(end)
		if first.Before(cursor) {
			cursor = first
		}
		for at := first; at.Before(last) && at.Before(through); at = at.AddDate(0, 0, 1) {
			for _, variable := range selection.Variable {
				incomplete[variableDay{variable, at}] = struct{}{}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	files := int(through.Sub(order.Start)/(24*time.Hour))*variables - len(incomplete)
	now := time.Now()
	stage, completed, message := "pending", "", ""
	if through.Equal(order.End) && active == 0 {
		stage, completed = "done", formatTime(now)
		if failed {
			stage, message = "failed", failure
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE download_requests SET cursor_ts=?,files_done=?,state=?,next_attempt_ns=?,
		updated_at=?,completed_at=?,last_error=?,failure_count=0 WHERE id=? AND state='discovering'`,
		formatTime(cursor), files, stage, now.Add(delay).UnixNano(), formatTime(now), completed, message, order.ID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

type ERA5PipelineStatus struct {
	Dedup         int `json:"dedup"`
	GEE           int `json:"gee"`
	InFlight      int `json:"in_flight"`
	Submit        int `json:"submit"`
	Preparing     int `json:"preparing"`
	Ready         int `json:"ready"`
	Transfer      int `json:"transfer"`
	Downloading   int `json:"downloading"`
	Archiving     int `json:"archiving"`
	Limit         int `json:"limit"`
	CDSInFlight   int `json:"cds_in_flight"`
	CDSLimit      int `json:"cds_limit"`
	CDSQueueLimit int `json:"cds_queue_limit"`
	CDSQueued     int `json:"cds_queued"`
	CDSWaiting    int `json:"cds_waiting"`
	GEEInFlight   int `json:"gee_in_flight"`
	GEELimit      int `json:"gee_limit"`
}

func (s *Store) ERA5PipelineStatus(ctx context.Context, owner string) (ERA5PipelineStatus, error) {
	limits, err := s.ERA5CDSLimits(ctx)
	if err != nil {
		return ERA5PipelineStatus{}, err
	}
	status := ERA5PipelineStatus{Limit: limits.Upstream + ERA5GEEBatchLimit + ERA5TransferLimit + ERA5ArchiveLimit,
		CDSLimit: limits.Upstream, CDSQueueLimit: limits.Queue, GEELimit: ERA5GEEBatchLimit}
	err = s.db.QueryRowContext(ctx, `SELECT
		COUNT(CASE WHEN b.stage='gee_pending' AND b.claimed=0 THEN 1 END),
		COUNT(CASE WHEN b.stage IN ('pending','submitting') THEN 1 END),
		COUNT(CASE WHEN b.stage IN ('submitted','upstream_queued','upstream_running','cancel_requested') THEN 1 END),
		COUNT(CASE WHEN b.stage='result_ready' THEN 1 END),
		COUNT(CASE WHEN b.stage IN ('transfer_queued','waiting_auth') THEN 1 END),
		COUNT(CASE WHEN b.stage='downloading' OR (b.stage='gee_pending' AND b.claimed=1) THEN 1 END),
		COUNT(CASE WHEN b.stage IN ('verifying','archiving') THEN 1 END),
		COUNT(CASE WHEN b.stage='cds_wait' THEN 1 END),
		COUNT(CASE WHEN b.stage='upstream_queued' THEN 1 END),
		COUNT(CASE WHEN b.stage='gee_pending' THEN 1 END)
		FROM era5_daily_batches b JOIN download_requests r ON r.id=b.request_id
		WHERE r.`+liveERA5BatchOrder+` AND (?='' OR r.owner_user_id=?)`, owner, owner).
		Scan(&status.GEE, &status.Submit, &status.Preparing, &status.Ready, &status.Transfer, &status.Downloading, &status.Archiving, &status.CDSWaiting, &status.CDSQueued, &status.GEEInFlight)
	if err != nil {
		return status, err
	}
	status.InFlight = status.GEE + status.Submit + status.Preparing + status.Ready + status.Transfer + status.Downloading + status.Archiving
	status.CDSInFlight = status.Submit + status.Preparing
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM era5_daily_requests d JOIN download_requests r ON r.id=d.request_id
		WHERE r.`+liveERA5Order+` AND NOT EXISTS (SELECT 1 FROM era5_daily_plans p JOIN era5_daily_gee_plans g ON g.request_id=p.request_id
			 WHERE p.request_id=r.id AND p.through_ts=r.end_ts AND g.through_ts=r.end_ts)
		AND (?='' OR r.owner_user_id=?)`, owner, owner).Scan(&status.Dedup)
	return status, err
}

// Include finished CDS batches without feeding them back into the planner.
type ERA5CDSHistory struct {
	ID        int64    `json:"batch_id"`
	Stage     string   `json:"stage"`
	Variables []string `json:"variable"`
	Start     string   `json:"start"`
	End       string   `json:"end"`
	ERA5Timing
}

func (s *Store) ERA5CDSTimings(ctx context.Context, order DownloadRequest) ([]ERA5CDSHistory, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+era5BatchColumns+` FROM era5_daily_batches WHERE request_id=? AND job_id<>'' ORDER BY id`, order.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ERA5CDSHistory{}
	for rows.Next() {
		b, err := scanERA5Batch(rows, order)
		if err != nil {
			return nil, err
		}
		item := ERA5CDSHistory{ID: b.ID, Stage: b.Stage, Start: formatTime(b.Start), End: formatTime(b.End), ERA5Timing: b.ERA5Timing}
		if v := b.Submission.Inputs["variable"]; len(v) > 0 {
			if err := json.Unmarshal(v, &item.Variables); err != nil {
				return nil, err
			}
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// SplitRejectedERA5Batch halves a request CDS refused for its size and
// remembers that size.
func (s *Store) SplitRejectedERA5Batch(ctx context.Context, b *ERA5Batch) error {
	return s.splitERA5Batch(ctx, b, true)
}

// SplitOversizedERA5Batch halves a request before submission.
func (s *Store) SplitOversizedERA5Batch(ctx context.Context, b *ERA5Batch) error {
	return s.splitERA5Batch(ctx, b, false)
}

// Both halves persist together. Explicit dates prevent waiting halves from
// remerging. Months split first, then variables, then days.
func (s *Store) splitERA5Batch(ctx context.Context, b *ERA5Batch, rejected bool) error {
	days := int(b.End.Sub(b.Start) / (24 * time.Hour))
	months := copernicus.ERA5WholeMonths(b.Start, b.End)
	oneMonth := !b.End.After(time.Date(b.Start.Year(), b.Start.Month()+1, 1, 0, 0, 0, 0, time.UTC))
	var ids []string
	if json.Unmarshal(b.Submission.Inputs["variable"], &ids) != nil || len(ids) == 0 || days < 1 || (days < 2 && len(ids) == 1) || b.JobID != "" || (!oneMonth && months == 0) {
		return errors.New("invalid rejected ERA5 range")
	}
	mid := b.Start.AddDate(0, 0, days/2)
	if months > 1 {
		mid = b.Start.AddDate(0, (months+1)/2, 0)
	}
	firstEnd, secondStart := mid, mid
	left, right := ids, ids
	if months < 2 && len(ids) > 1 {
		firstEnd, secondStart = b.End, b.Start
		left, right = ids[:len(ids)/2], ids[len(ids)/2:]
	}
	encode := func(start, end time.Time, variables []string) (map[string]json.RawMessage, string, error) {
		inputs := maps.Clone(b.Submission.Inputs)
		inputs["variable"], _ = json.Marshal(variables)
		year, months, dates := copernicus.ERA5Dates(start, end)
		inputs["year"], _ = json.Marshal(year)
		inputs["month"], _ = json.Marshal(months)
		inputs["day"], _ = json.Marshal(dates)
		raw, err := json.Marshal(inputs)
		return inputs, string(raw), err
	}
	first, a, err := encode(b.Start, firstEnd, left)
	if err != nil {
		return err
	}
	_, z, err := encode(secondStart, b.End, right)
	if err != nil {
		return err
	}
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = checkERA5Submission(tx.ExecContext(ctx, `UPDATE era5_daily_batches SET end_ts=?,inputs_json=?,stage='pending'
 WHERE id=? AND claimed=1 AND stage='submitting' AND job_id='' AND start_ts=? AND end_ts=?`, formatTime(firstEnd), a, b.ID, formatTime(b.Start), formatTime(b.End))); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO era5_daily_batches(request_id,start_ts,end_ts,inputs_json,stage) VALUES(?,?,?,?,'cds_wait')`, b.Order.ID, formatTime(secondStart), formatTime(b.End), z); err != nil {
		return err
	}
	if rejected {
		if err = recordERA5Rejection(ctx, tx, *b); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	b.claimStage = "pending"
	b.End, b.Submission.Inputs, b.Stage = firstEnd, first, "pending"
	return nil
}

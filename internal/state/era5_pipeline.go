package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

const ERA5BatchLimit = 64

const activeERA5Batch = "stage NOT IN ('done','failed')"
const liveERA5BatchOrder = "state NOT IN ('done','cancelled','canceled')"
const liveERA5Order = "state NOT IN ('done','failed','cancelled','canceled')"

type ERA5Batch struct {
	OnDemandPart
	Order     DownloadRequest
	Failures  int
	LastError string
}

type ERA5Plan struct {
	Through time.Time
	Parts   []ERA5Batch
	Active  int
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
	// A claimed stage may be resumed. The submitting stage still requires its
	// upstream job ID to have been recorded before the request was interrupted.
	_, err := tx.ExecContext(ctx, `UPDATE era5_daily_batches SET claimed=0 WHERE claimed<>0`)
	return err
}

func (s *Store) ERA5Plan(ctx context.Context, order DownloadRequest) (ERA5Plan, error) {
	through, err := s.era5PlannedThrough(ctx, order)
	plan := ERA5Plan{Through: through}
	if err != nil {
		return plan, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM era5_daily_batches b
		WHERE b.`+activeERA5Batch).Scan(&plan.Active); err != nil {
		return plan, err
	}
	plan.Parts, err = s.ERA5OrderBatches(ctx, order)
	return plan, err
}

func (s *Store) era5PlannedThrough(ctx context.Context, order DownloadRequest) (time.Time, error) {
	var stamp string
	err := s.db.QueryRowContext(ctx, `SELECT through_ts FROM era5_daily_plans WHERE request_id=?`, order.ID).Scan(&stamp)
	if errors.Is(err, sql.ErrNoRows) {
		return order.Cursor, nil
	}
	return parseDownloadTime(stamp), err
}

type ERA5BatchSummary struct {
	Through time.Time `json:"planned_until"`
	Active  int       `json:"active"`
	Done    int       `json:"done"`
	Failed  int       `json:"failed"`
}

func (s *Store) ERA5BatchSummary(ctx context.Context, order DownloadRequest) (ERA5BatchSummary, error) {
	through, err := s.era5PlannedThrough(ctx, order)
	summary := ERA5BatchSummary{Through: through}
	if err != nil {
		return summary, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT
		COUNT(CASE WHEN `+activeERA5Batch+` THEN 1 END),
		COUNT(CASE WHEN stage='done' THEN 1 END),
		COUNT(CASE WHEN stage='failed' THEN 1 END)
		FROM era5_daily_batches WHERE request_id=?`, order.ID).
		Scan(&summary.Active, &summary.Done, &summary.Failed)
	return summary, err
}

const era5BatchColumns = "id,start_ts,end_ts,inputs_json,stage,job_id,failure_count,last_error"

func scanERA5Batch(row interface{ Scan(...any) error }, order DownloadRequest) (ERA5Batch, error) {
	batch := ERA5Batch{Order: order}
	var start, end, inputs string
	err := row.Scan(&batch.ID, &start, &end, &inputs, &batch.Stage, &batch.JobID, &batch.Failures, &batch.LastError)
	if err != nil {
		return batch, err
	}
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

func (s *Store) ReserveERA5Batch(ctx context.Context, order DownloadRequest, part OnDemandPart) (bool, error) {
	encoded, err := json.Marshal(part.Submission.Inputs)
	if err != nil {
		return false, err
	}
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if s.postgres {
		// Serialize admission across the single-level and pressure planners.
		if _, err := tx.ExecContext(ctx, `LOCK TABLE era5_daily_batches IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return false, err
		}
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO era5_daily_batches(request_id,start_ts,end_ts,inputs_json,stage)
		SELECT ?,?,?,?,? WHERE EXISTS(SELECT 1 FROM download_requests WHERE id=? AND state='discovering')
		AND (SELECT count(*) FROM era5_daily_batches b WHERE b.`+activeERA5Batch+`)< ?`,
		order.ID, formatTime(part.Start), formatTime(part.End), string(encoded), part.Stage, order.ID, ERA5BatchLimit)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil || count == 0 {
		return false, err
	}
	return true, tx.Commit()
}

func (s *Store) ClaimERA5Batch(ctx context.Context, phase string) (ERA5Batch, bool, error) {
	stages := map[string]string{
		"gee":      "'gee_pending'",
		"submit":   "'pending','submitting'",
		"poll":     "'submitted','upstream_queued','upstream_running'",
		"result":   "'result_ready'",
		"transfer": "'transfer_queued','downloading','waiting_auth','verifying'",
		"archive":  "'archiving'",
	}[phase]
	if stages == "" {
		return ERA5Batch{}, false, errors.New("invalid ERA5 batch phase")
	}
	var id, orderID int64
	now := time.Now().UnixNano()
	err := s.db.QueryRowContext(ctx, `SELECT b.id,b.request_id FROM era5_daily_batches b
		JOIN download_requests r ON r.id=b.request_id WHERE b.claimed=0 AND r.`+liveERA5BatchOrder+`
		AND b.stage IN (`+stages+`) AND b.next_attempt_ns<=? ORDER BY b.next_attempt_ns,b.id LIMIT 1`, now).Scan(&id, &orderID)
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
	batch, err := scanERA5Batch(s.writer.QueryRowContext(ctx, `UPDATE era5_daily_batches SET claimed=1
		WHERE id=? AND claimed=0 AND stage IN (`+stages+`) AND next_attempt_ns<=?
		AND EXISTS (SELECT 1 FROM download_requests r WHERE r.id=era5_daily_batches.request_id AND r.`+liveERA5BatchOrder+`)
		RETURNING `+era5BatchColumns, id, now), order)
	if errors.Is(err, sql.ErrNoRows) {
		return ERA5Batch{}, false, nil
	}
	return batch, err == nil, err
}

func (s *Store) CheckpointERA5Submission(ctx context.Context, id int64) error {
	result, err := s.writer.ExecContext(ctx, `UPDATE era5_daily_batches SET stage='submitting' WHERE id=? AND claimed=1 AND stage='pending'`, id)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return errors.New("could not checkpoint ERA5 submission")
	}
	return nil
}

func (s *Store) UpdateERA5Batch(ctx context.Context, batch ERA5Batch, delay time.Duration) error {
	encoded, err := json.Marshal(batch.Submission.Inputs)
	if err != nil {
		return err
	}
	updated, err := s.writer.ExecContext(ctx, `UPDATE era5_daily_batches
		SET stage=?,job_id=?,inputs_json=?,next_attempt_ns=?,failure_count=?,last_error=?,claimed=0 WHERE id=? AND claimed=1`,
		batch.Stage, batch.JobID, string(encoded), time.Now().Add(delay).UnixNano(), batch.Failures, batch.LastError, batch.ID)
	if err != nil {
		return err
	}
	count, err := updated.RowsAffected()
	if err == nil && count != 1 {
		return sql.ErrNoRows
	}
	return err
}

// Through is the range already planned. Count a variable-day only after
// every one of its required batches has completed.
func (s *Store) AdvanceERA5Plan(ctx context.Context, order DownloadRequest, through time.Time, variables int, delay time.Duration) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO era5_daily_plans(request_id,through_ts) VALUES(?,?)
		ON CONFLICT(request_id) DO UPDATE SET through_ts=excluded.through_ts`, order.ID, formatTime(through)); err != nil {
		return err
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
	Dedup       int `json:"dedup"`
	GEE         int `json:"gee"`
	InFlight    int `json:"in_flight"`
	Submit      int `json:"submit"`
	Preparing   int `json:"preparing"`
	Ready       int `json:"ready"`
	Transfer    int `json:"transfer"`
	Downloading int `json:"downloading"`
	Archiving   int `json:"archiving"`
	Limit       int `json:"limit"`
}

func (s *Store) ERA5PipelineStatus(ctx context.Context, owner string) (ERA5PipelineStatus, error) {
	status := ERA5PipelineStatus{Limit: ERA5BatchLimit}
	err := s.db.QueryRowContext(ctx, `SELECT
		COUNT(CASE WHEN b.stage='gee_pending' AND b.claimed=0 THEN 1 END),
		COUNT(CASE WHEN b.stage IN ('pending','submitting') THEN 1 END),
		COUNT(CASE WHEN b.stage IN ('submitted','upstream_queued','upstream_running') THEN 1 END),
		COUNT(CASE WHEN b.stage='result_ready' THEN 1 END),
		COUNT(CASE WHEN b.stage IN ('transfer_queued','waiting_auth') THEN 1 END),
		COUNT(CASE WHEN b.stage='downloading' OR (b.stage='gee_pending' AND b.claimed=1) THEN 1 END),
		COUNT(CASE WHEN b.stage IN ('verifying','archiving') THEN 1 END)
		FROM era5_daily_batches b JOIN download_requests r ON r.id=b.request_id
		WHERE r.`+liveERA5BatchOrder+` AND (?='' OR r.owner_user_id=?)`, owner, owner).
		Scan(&status.GEE, &status.Submit, &status.Preparing, &status.Ready, &status.Transfer, &status.Downloading, &status.Archiving)
	if err != nil {
		return status, err
	}
	status.InFlight = status.GEE + status.Submit + status.Preparing + status.Ready + status.Transfer + status.Downloading + status.Archiving
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM era5_daily_requests d JOIN download_requests r ON r.id=d.request_id
		WHERE r.`+liveERA5Order+` AND NOT EXISTS (SELECT 1 FROM era5_daily_plans p WHERE p.request_id=r.id AND p.through_ts=r.end_ts)
		AND (?='' OR r.owner_user_id=?)`, owner, owner).Scan(&status.Dedup)
	return status, err
}

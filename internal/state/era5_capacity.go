package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/era5daily"
)

// CDS changes its limits without notice. Trust a rejection for this long.
const era5RejectionMemory = 30 * 24 * time.Hour

// ERA5RequestSizes holds the field counts CDS is known to accept and reject.
// Zero means there is no observation.
type ERA5RequestSizes struct{ Accepted, Rejected int }

// Fields counts the global fields in a batch, or zero for an invalid selection.
func (b ERA5Batch) Fields() int {
	pick, err := era5daily.Parse(b.Order.CollectionID, b.Submission.Inputs)
	if err != nil {
		return 0
	}
	return int(b.End.Sub(b.Start)/(24*time.Hour)) * len(pick.Variables) * len(pick.Hours) * len(pick.Levels)
}

func (s *Store) ERA5RequestSizes(ctx context.Context, collection string) (ERA5RequestSizes, error) {
	var sizes ERA5RequestSizes
	err := s.db.QueryRowContext(ctx, `SELECT fields FROM era5_cds_rejections WHERE collection_id=? AND rejected_at>?`,
		collection, formatTime(time.Now().Add(-era5RejectionMemory))).Scan(&sizes.Rejected)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return sizes, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+era5BatchColumns+` FROM era5_daily_batches
		WHERE job_id<>'' AND stage<>'failed' AND request_id IN (SELECT id FROM download_requests WHERE collection_id=?)
		ORDER BY id DESC LIMIT 400`, collection)
	if err != nil {
		return sizes, err
	}
	defer rows.Close()
	for rows.Next() {
		b, err := scanERA5Batch(rows, DownloadRequest{CollectionID: collection})
		if err != nil {
			return sizes, err
		}
		var area [4]float64
		if string(b.Submission.Inputs["data_format"]) != `"grib"` || json.Unmarshal(b.Submission.Inputs["area"], &area) != nil || area != era5daily.Area {
			continue
		}
		sizes.Accepted = max(sizes.Accepted, b.Fields())
	}
	return sizes, rows.Err()
}

// Keep the smallest recent rejection so the same size is never sent again.
func recordERA5Rejection(ctx context.Context, tx *sql.Tx, b ERA5Batch) error {
	fields := b.Fields()
	if fields < 1 {
		return nil
	}
	now := time.Now()
	_, err := tx.ExecContext(ctx, `INSERT INTO era5_cds_rejections(collection_id,fields,rejected_at) VALUES(?,?,?)
		ON CONFLICT(collection_id) DO UPDATE SET rejected_at=excluded.rejected_at,
		 fields=CASE WHEN era5_cds_rejections.rejected_at>? AND era5_cds_rejections.fields<excluded.fields
		  THEN era5_cds_rejections.fields ELSE excluded.fields END`,
		b.Order.CollectionID, fields, formatTime(now), formatTime(now.Add(-era5RejectionMemory)))
	return err
}

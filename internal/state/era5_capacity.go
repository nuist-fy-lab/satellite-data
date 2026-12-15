package state

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/era5daily"
)

// ERA5Capacity shares observations across annual orders for the same product.
// A stage contributes as soon as both of its timestamps are available.
func (s *Store) ERA5Capacity(ctx context.Context, collection string) (era5daily.Capacity, error) {
	limits, err := s.ERA5CDSLimits(ctx)
	if err != nil {
		return era5daily.Capacity{}, err
	}
	capacity := era5daily.Capacity{UpstreamLimit: limits.Upstream, QueueLimit: limits.Queue}
	rows, err := s.db.QueryContext(ctx, `SELECT COALESCE(p.through_ts,r.cursor_ts),r.end_ts
 FROM download_requests r JOIN era5_daily_requests d ON d.request_id=r.id
 LEFT JOIN era5_daily_plans p ON p.request_id=r.id
 WHERE r.collection_id=? AND r.`+liveERA5Order, collection)
	if err != nil {
		return capacity, err
	}
	defer rows.Close()
	for rows.Next() {
		var a, z string
		if err := rows.Scan(&a, &z); err != nil {
			return capacity, err
		}
		start, end := parseDownloadTime(a), parseDownloadTime(z).Add(-time.Second)
		if !start.IsZero() && !end.Before(start) {
			capacity.Months += 12*(end.Year()-start.Year()) + int(end.Month()-start.Month()) + 1
		}
	}
	if err := rows.Err(); err != nil {
		return capacity, err
	}
	recent, err := s.db.QueryContext(ctx, `SELECT `+era5BatchColumns+` FROM era5_daily_batches
	WHERE (`+activeUpstreamCDS+` OR (ready_at<>'' AND stage<>'failed')) AND request_id IN
	 (SELECT id FROM download_requests WHERE collection_id=?)
	 ORDER BY `+activeUpstreamCDS+` DESC,CASE WHEN `+activeUpstreamCDS+` THEN id ELSE -id END LIMIT ?`, collection, 16+limits.Upstream)
	if err != nil {
		return capacity, err
	}
	defer recent.Close()
	for recent.Next() {
		b, err := scanERA5Batch(recent, DownloadRequest{CollectionID: collection})
		if err != nil {
			return capacity, err
		}
		inputs := b.Submission.Inputs
		var area [4]float64
		if string(inputs["data_format"]) != `"grib"` || json.Unmarshal(inputs["area"], &area) != nil || area != era5daily.Area {
			continue
		}
		pick, err := era5daily.Parse(collection, inputs)
		if err != nil || b.Start.IsZero() || !b.End.After(b.Start) {
			continue
		}
		fields := int(b.End.Sub(b.Start)/(24*time.Hour)) * len(pick.Variables) * len(pick.Hours) * len(pick.Levels)
		if fields < 1 {
			continue
		}
		elapsed := func(a, z string) float64 {
			start, end := parseDownloadTime(a), parseDownloadTime(z)
			if start.IsZero() || !end.After(start) {
				return 0
			}
			return end.Sub(start).Seconds()
		}
		switch b.Stage {
		case "upstream_running":
			capacity.Running = append(capacity.Running, era5daily.RunningJob{Fields: fields, Elapsed: elapsed(b.RunningAt, formatTime(time.Now())), Queue: elapsed(b.SubmittedAt, b.RunningAt)})
			continue
		case "pending", "submitting", "submitted", "upstream_queued", "cancel_requested":
			capacity.Queued = append(capacity.Queued, era5daily.QueuedJob{Fields: fields, Elapsed: elapsed(b.SubmittedAt, formatTime(time.Now()))})
			continue
		}
		if len(capacity.Samples) == 16 {
			break
		}
		capacity.Samples = append(capacity.Samples, era5daily.Sample{
			Fields: fields, Queue: elapsed(b.SubmittedAt, b.RunningAt), Process: elapsed(b.RunningAt, b.ReadyAt),
			Download: elapsed(b.DownloadStartedAt, b.DownloadFinishedAt), Archive: elapsed(b.DownloadFinishedAt, b.ArchivedAt),
		})
	}
	return capacity, recent.Err()
}

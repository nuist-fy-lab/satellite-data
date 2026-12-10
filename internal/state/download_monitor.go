package state

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/downloader"
)

type DownloadMonitorPoint struct {
	SampledAt              time.Time `json:"sampled_at"`
	BytesPerSecond         float64   `json:"bytes_per_second"`
	TransferBytesPerSecond float64   `json:"transfer_bytes_per_second"`
	ActiveTransfers        int       `json:"active_transfers"`
	ActiveTransferTasks    int       `json:"active_transfer_tasks"`
	AdaptiveConcurrency    int       `json:"adaptive_concurrency"`
	Queued                 int       `json:"queued"`
	Verifying              int       `json:"verifying"`
	VerifyWait             int       `json:"verify_wait"`
	Promoting              int       `json:"promoting"`
}

type DownloadMonitorLatest struct {
	SourceID string `json:"source_id"`
	DownloadMonitorPoint
}

func initDownloadMonitorSchema(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(download_monitor_samples)`)
	if err != nil {
		return err
	}
	found := map[string]bool{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, dataType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &pk); err != nil {
			rows.Close()
			return err
		}
		found[name] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, column := range []struct{ name, kind string }{
		{"verify_wait", "INTEGER"}, {"promoting", "INTEGER"},
		{"archive_check_bytes_per_second", "REAL"}, {"active_archive_checks", "INTEGER"},
	} {
		if found[column.name] {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE download_monitor_samples ADD COLUMN ` + column.name + ` ` + column.kind + ` NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) RecordDownloadSamples(ctx context.Context, at time.Time, providers []downloader.ProviderStatus) error {
	if len(providers) == 0 {
		return nil
	}
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, provider := range providers {
		if provider.SourceID == "" {
			continue
		}
		rate, archiveRate := monitorRate(provider.BytesPerSecond), 0.0
		if provider.ArchiveCheckBytesPerSecond != nil {
			archiveRate = monitorRate(*provider.ArchiveCheckBytesPerSecond)
		}
		active, limit := max(0, provider.ActiveTransfers), max(0, provider.AdaptiveConcurrency)
		archiveActive := max(0, provider.States["archive_checking"])
		if !provider.Enabled {
			rate, archiveRate, active, archiveActive, limit = 0, 0, 0, 0, 0
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO download_monitor_samples(
			 provider_id,sampled_at_ns,bytes_per_second,archive_check_bytes_per_second,
			 active_transfers,active_archive_checks,adaptive_concurrency,queued,verifying,verify_wait,promoting)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(provider_id,sampled_at_ns) DO UPDATE SET
			 bytes_per_second=excluded.bytes_per_second,archive_check_bytes_per_second=excluded.archive_check_bytes_per_second,
			 active_transfers=excluded.active_transfers,active_archive_checks=excluded.active_archive_checks,
			 adaptive_concurrency=excluded.adaptive_concurrency,queued=excluded.queued,
			 verifying=excluded.verifying,verify_wait=excluded.verify_wait,promoting=excluded.promoting`,
			provider.SourceID, at.UTC().UnixNano(), rate, archiveRate, active, archiveActive,
			limit, max(0, provider.States["queued"]+provider.States["retry_wait"]),
			max(0, provider.States["verifying"]), max(0, provider.States["verify_wait"]),
			max(0, provider.States["promoting"]))
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func monitorRate(rate float64) float64 {
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate < 0 {
		return 0
	}
	return rate
}

func (s *Store) DeleteDownloadSamplesBefore(ctx context.Context, cutoff time.Time) error {
	_, err := s.writer.ExecContext(ctx, `DELETE FROM download_monitor_samples WHERE sampled_at_ns<?`, cutoff.UTC().UnixNano())
	return err
}

func (s *Store) LatestDownloadSamples(ctx context.Context) ([]DownloadMonitorLatest, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.provider_id,m.sampled_at_ns,m.bytes_per_second,m.bytes_per_second+m.archive_check_bytes_per_second,
		       m.active_transfers,m.active_transfers+m.active_archive_checks,m.adaptive_concurrency,
		       m.queued,m.verifying,m.verify_wait,m.promoting
		FROM download_monitor_samples m
		JOIN (SELECT provider_id,max(sampled_at_ns) sampled_at_ns FROM download_monitor_samples GROUP BY provider_id) latest
		ON m.provider_id=latest.provider_id AND m.sampled_at_ns=latest.sampled_at_ns
		ORDER BY m.provider_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []DownloadMonitorLatest{}
	for rows.Next() {
		var item DownloadMonitorLatest
		var ns int64
		if err := rows.Scan(&item.SourceID, &ns, &item.BytesPerSecond, &item.TransferBytesPerSecond,
			&item.ActiveTransfers, &item.ActiveTransferTasks,
			&item.AdaptiveConcurrency, &item.Queued, &item.Verifying, &item.VerifyWait, &item.Promoting); err != nil {
			return nil, err
		}
		item.SampledAt = time.Unix(0, ns).UTC()
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) DownloadSeries(ctx context.Context, since time.Time, bucket time.Duration) (map[string][]DownloadMonitorPoint, error) {
	if bucket <= 0 {
		return nil, errors.New("download monitor bucket must be positive")
	}
	width := bucket.Nanoseconds()
	rows, err := s.db.QueryContext(ctx, `
		SELECT provider_id,(sampled_at_ns / ?) * ? bucket_ns,
		       avg(bytes_per_second),avg(bytes_per_second+archive_check_bytes_per_second),
		       max(active_transfers),max(active_transfers+active_archive_checks),max(adaptive_concurrency),max(queued),
		       max(verifying),max(verify_wait),max(promoting)
		FROM download_monitor_samples WHERE sampled_at_ns>=?
		GROUP BY provider_id,bucket_ns ORDER BY provider_id,bucket_ns`,
		width, width, since.UTC().UnixNano())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make(map[string][]DownloadMonitorPoint)
	for rows.Next() {
		var point DownloadMonitorPoint
		var source string
		var ns int64
		if err := rows.Scan(&source, &ns, &point.BytesPerSecond, &point.TransferBytesPerSecond,
			&point.ActiveTransfers, &point.ActiveTransferTasks,
			&point.AdaptiveConcurrency, &point.Queued, &point.Verifying, &point.VerifyWait, &point.Promoting); err != nil {
			return nil, err
		}
		point.SampledAt = time.Unix(0, ns).UTC()
		items[source] = append(items[source], point)
	}
	return items, rows.Err()
}

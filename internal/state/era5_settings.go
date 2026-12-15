package state

import (
	"context"
	"database/sql"
	"errors"

	"github.com/nuist-fy-lab/satellite-data/internal/era5daily"
)

const (
	ERA5QueueLimit    = 2 // Default for a site that has never saved a limit.
	ERA5BatchLimit    = ERA5QueueLimit + 1
	maxERA5QueueLimit = 8
)

var ErrERA5QueueLimit = errors.New("CDS 排队上限须为 1 至 8 的整数")
var ErrERA5AdmissionFull = errors.New("ERA5 CDS capacity is full")

type ERA5CDSLimits struct {
	Queue    int `json:"queue_limit"`
	Upstream int `json:"upstream_limit"`
}

func readERA5CDSLimits(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (ERA5CDSLimits, error) {
	var limits ERA5CDSLimits
	err := db.QueryRowContext(ctx, `SELECT COALESCE((SELECT queue_limit FROM era5_cds_settings WHERE id=1),?)`,
		ERA5QueueLimit).Scan(&limits.Queue)
	limits.Upstream = limits.Queue + 1
	return limits, err
}

func (s *Store) ERA5CDSLimits(ctx context.Context) (ERA5CDSLimits, error) {
	return readERA5CDSLimits(ctx, s.db)
}

func (s *Store) SetERA5CDSQueueLimit(ctx context.Context, queue int) (ERA5CDSLimits, error) {
	if queue < 1 || queue > maxERA5QueueLimit {
		return ERA5CDSLimits{}, ErrERA5QueueLimit
	}
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return ERA5CDSLimits{}, err
	}
	defer tx.Rollback()
	if err := s.lockERA5Admission(ctx, tx); err != nil {
		return ERA5CDSLimits{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO era5_cds_settings(id,queue_limit) VALUES(1,?)
		ON CONFLICT(id) DO UPDATE SET queue_limit=excluded.queue_limit`, queue); err != nil {
		return ERA5CDSLimits{}, err
	}
	if err := tx.Commit(); err != nil {
		return ERA5CDSLimits{}, err
	}
	s.work.batches.Notify("submit")
	s.work.discovery.Notify(era5daily.SingleCollection)
	s.work.discovery.Notify(era5daily.PressureCollection)
	return ERA5CDSLimits{Queue: queue, Upstream: queue + 1}, nil
}

package state

import (
	"context"
	"encoding/json"

	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
)

const reanalysisSourcesSQL = "('" + copernicus.ERA5 + "','" + copernicus.CAMS + "')"
const reanalysisOrderPageSize = 30

type ERA5OrderActivity struct {
	ID         int64    `json:"id"`
	Collection string   `json:"collection"`
	Stage      string   `json:"stage"`
	Start      string   `json:"start"`
	End        string   `json:"end"`
	Cursor     string   `json:"cursor"`
	PartStart  string   `json:"part_start,omitempty"`
	PartEnd    string   `json:"part_end,omitempty"`
	Variables  []string `json:"variables"`
	FilesDone  int      `json:"files_done"`
	Daily      bool     `json:"daily"`
}

func (s *Store) RecentERA5Orders(ctx context.Context, owner string) ([]ERA5OrderActivity, error) {
	items, _, err := s.reanalysisOrderPage(ctx, owner, 1, false)
	return items, err
}

func (s *Store) ReanalysisOrderPage(ctx context.Context, owner string, page int) ([]ERA5OrderActivity, int, error) {
	return s.reanalysisOrderPage(ctx, owner, page, true)
}

func (s *Store) reanalysisOrderPage(ctx context.Context, owner string, page int, allSources bool) ([]ERA5OrderActivity, int, error) {
	sourceFilter := "r.source_id='" + copernicus.ERA5 + "'"
	if allSources {
		sourceFilter = "r.source_id IN " + reanalysisSourcesSQL
	}
	where := " WHERE " + sourceFilter + " AND (?='' OR r.owner_user_id=?)"
	var pages int
	if allSources {
		var total int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM download_requests r
			JOIN era5_order_inputs i ON i.request_id=r.id`+where, owner, owner).Scan(&total); err != nil {
			return nil, 0, err
		}
		pages = (total + reanalysisOrderPageSize - 1) / reanalysisOrderPageSize
	}
	rows, err := s.db.QueryContext(ctx, `SELECT r.id,r.collection_id,
		CASE WHEN r.state IN ('done','failed','cancelled','canceled','retry_wait','transferring','waiting_auth')
		 THEN r.state WHEN p.stage='awaiting_cds' THEN 'pending' ELSE COALESCE(b.stage,p.stage,r.state) END,
		r.start_ts,r.end_ts,r.cursor_ts,COALESCE(b.start_ts,p.start_ts,''),COALESCE(b.end_ts,p.end_ts,''),
		COALESCE(b.inputs_json,p.inputs_json,i.inputs_json),r.files_done,d.request_id IS NOT NULL
		FROM download_requests r JOIN era5_order_inputs i ON i.request_id=r.id
		LEFT JOIN era5_order_parts p ON p.request_id=r.id AND p.start_ts=r.cursor_ts
		LEFT JOIN era5_daily_batches b ON b.id=(SELECT bb.id FROM era5_daily_batches bb
			WHERE bb.request_id=r.id AND bb.stage NOT IN ('done','failed')
			ORDER BY CASE WHEN bb.stage IN ('downloading','verifying','archiving') THEN 0
			 WHEN bb.stage IN ('pending','gee_pending','cds_wait') THEN 2 ELSE 1 END,bb.start_ts,bb.id LIMIT 1)
		LEFT JOIN era5_daily_requests d ON d.request_id=r.id`+where+`
		ORDER BY CASE WHEN r.state IN ('done','failed','cancelled','canceled') THEN 1 ELSE 0 END,
		 r.id DESC LIMIT ? OFFSET ?`, owner, owner, reanalysisOrderPageSize, (page-1)*reanalysisOrderPageSize)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	items := make([]ERA5OrderActivity, 0)
	for rows.Next() {
		var item ERA5OrderActivity
		var inputs string
		if err := rows.Scan(&item.ID, &item.Collection, &item.Stage, &item.Start, &item.End, &item.Cursor,
			&item.PartStart, &item.PartEnd, &inputs, &item.FilesDone, &item.Daily); err != nil {
			return nil, 0, err
		}
		var selection struct {
			Variable []string `json:"variable"`
		}
		if err := json.Unmarshal([]byte(inputs), &selection); err != nil {
			return nil, 0, err
		}
		item.Variables = selection.Variable
		items = append(items, item)
	}
	return items, pages, rows.Err()
}

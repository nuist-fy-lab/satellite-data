package state

import (
	"context"
	"encoding/json"
)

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
	rows, err := s.db.QueryContext(ctx, `SELECT r.id,r.collection_id,
		CASE WHEN r.state IN ('done','failed','cancelled','canceled','retry_wait','transferring','waiting_auth')
		 THEN r.state WHEN p.stage='awaiting_cds' THEN 'pending' ELSE COALESCE(p.stage,r.state) END,
		r.start_ts,r.end_ts,r.cursor_ts,COALESCE(p.start_ts,''),COALESCE(p.end_ts,''),
		COALESCE(p.inputs_json,i.inputs_json),r.files_done,d.request_id IS NOT NULL
		FROM download_requests r JOIN era5_order_inputs i ON i.request_id=r.id
		LEFT JOIN era5_order_parts p ON p.request_id=r.id AND p.start_ts=r.cursor_ts
		LEFT JOIN era5_daily_requests d ON d.request_id=r.id
		WHERE r.source_id='era5' AND (?='' OR r.owner_user_id=?)
		ORDER BY CASE WHEN r.state IN ('done','failed','cancelled','canceled') THEN 1 ELSE 0 END,
		 r.id DESC LIMIT 30`, owner, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]ERA5OrderActivity, 0)
	for rows.Next() {
		var item ERA5OrderActivity
		var inputs string
		if err := rows.Scan(&item.ID, &item.Collection, &item.Stage, &item.Start, &item.End, &item.Cursor,
			&item.PartStart, &item.PartEnd, &inputs, &item.FilesDone, &item.Daily); err != nil {
			return nil, err
		}
		var selection struct {
			Variable []string `json:"variable"`
		}
		if err := json.Unmarshal([]byte(inputs), &selection); err != nil {
			return nil, err
		}
		item.Variables = selection.Variable
		items = append(items, item)
	}
	return items, rows.Err()
}

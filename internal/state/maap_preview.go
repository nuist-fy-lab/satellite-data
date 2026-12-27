package state

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/downloadfilter"
	"github.com/nuist-fy-lab/satellite-data/internal/earthcarearchive"
	"github.com/nuist-fy-lab/satellite-data/internal/maapbaseline"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/earthcare"
)

var ErrBaselineChoice = errors.New("请重新预览稳定业务，并确认跳过缺失时段或改选其他基线")

var ErrBaselineChanged = errors.New("基线或覆盖范围已更新，请重新预览后再提交")

func (s *Store) prepareSelection(ctx context.Context, source, key string, from, until time.Time, input downloadfilter.Selection) (downloadfilter.Selection, error) {
	if source != "earthcare" || maapType(key) == "" || (input.BaselineMode != "stable" && input.BaselineRevision == "") {
		return s.DownloadSelection(source, key, input)
	}
	p, sel, err := s.PreviewMAAP(ctx, key, from, until, input)
	if err == nil && sel.BaselineMode == "stable" && (input.BaselineRevision == "" || p.Blocked || (p.RequiresChoice && input.BaselineGapAction != "skip")) {
		return sel, ErrBaselineChoice
	}
	return sel, err
}

func (s *Store) PreviewMAAP(ctx context.Context, key string, from, until time.Time, input downloadfilter.Selection) (maapbaseline.Preview, downloadfilter.Selection, error) {
	var p maapbaseline.Preview
	snap := s.MAAPTimeline.Snapshot()
	revs := s.maapRevisions(key, snap)
	sel, err := selectDownload("earthcare", key, input, revs)
	if err != nil {
		return p, sel, err
	}
	if maapType(key) == "" || from.IsZero() || !until.After(from) || until.After(from.AddDate(20, 0, 0)) {
		return p, sel, errors.New("请选择 MAAP 产品和有效时段（最长 20 年）")
	}
	keys := []string{key}
	if sel.RelatedCollections {
		family := earthcare.CollectionFamily(key)
		if family == "" {
			return p, sel, errors.New("此产品不支持关联集合")
		}
		products, err := s.DownloadTaskProducts(ctx)
		if err != nil {
			return p, sel, err
		}
		for _, product := range products {
			if product.ProductKey != key && earthcare.CollectionFamily(product.ProductKey) == family {
				keys = append(keys, product.ProductKey)
			}
		}
	}
	days, err := s.maapDays(ctx, keys, from.UTC(), until.UTC())
	if err != nil {
		return p, sel, err
	}
	policy := maapbaseline.Recommendation(maapType(key))
	p = maapbaseline.Plan(sel.BaselineMode, sel.AllowedBaselines, revs, days, from, until, policy)
	if sel.BaselineMode == "stable" {
		sel.BaselineSchedule = slices.Clone(policy.Periods)
		sel.AllowedBaselines = nil
		for _, code := range p.Selected {
			if slices.ContainsFunc(revs, func(r maapbaseline.Revision) bool { return r.Code == code }) {
				sel.AllowedBaselines = append(sel.AllowedBaselines, code)
			}
		}
	}
	if strings.HasPrefix(maapType(key), "CPR_") && from.UTC().Format(time.DateOnly) < "2024-12-06" {
		p.Warnings = append(p.Warnings, "2024-12-06 之前的 CPR 观测可能受 I/Q 不平衡影响，多普勒速度问题无法通过重处理消除。")
	}
	// Bind the preview to the actual choices, not the polling timestamp.
	encoded, err := json.Marshal([]any{key, sel.RelatedCollections, from.UTC(), until.UTC(), p.Mode, p.Selected, p.ReviewedOn, p.Blocked, p.RequiresChoice, p.Segments, sel.AllowedBaselines, sel.BaselineSchedule})
	if err != nil {
		return p, sel, err
	}
	p.Revision = fmt.Sprintf("%x", sha256.Sum256(encoded))
	if input.BaselineRevision != "" && input.BaselineRevision != p.Revision {
		return p, sel, ErrBaselineChanged
	}
	if revs[0].Deployment == "" {
		p.Warnings = append(p.Warnings, "官方时间线未列出此产品，使用目录中的基线代码顺序，无法确认部署日期。")
	} else if snap == nil || snap.Stale {
		p.Warnings = append(p.Warnings, "官网同步尚未成功，沿用上次可用的基线表。")
	}
	// The durable policy is the mode plus ordered codes. Preview fingerprints
	// are transient and must not split otherwise identical orders.
	sel.BaselineRevision = ""
	return p, sel, nil
}

// Read day completeness and granule keys in one statement. Never scan assets
// or infer absence from a gap in the index.
func (s *Store) maapDays(ctx context.Context, keys []string, from, until time.Time) (map[string]*maapbaseline.Day, error) {
	table := "official_slots"
	if s.postgres {
		table = "pg_official_granule_keys"
	}
	in := "(" + strings.Repeat("?,", len(keys)-1) + "?)"
	first, last := dayFloor(from), dayFloor(until.Add(-time.Nanosecond)).AddDate(0, 0, 1)
	var args []any
	for _, key := range keys {
		args = append(args, key)
	}
	args = append(args, first.Format(time.DateOnly), last.Format(time.DateOnly))
	for _, key := range keys {
		args = append(args, key)
	}
	args = append(args, first.Format(time.DateOnly), last.Format(time.DateOnly))
	rows, err := s.db.QueryContext(ctx, `SELECT day,'' AS item FROM official_days
 WHERE product_key IN `+in+` AND day>=? AND day<? AND state IN ('present','official_missing')
 UNION ALL SELECT slot_ts,granule_id FROM `+table+`
 WHERE product_key IN `+in+` AND slot_ts>=? AND slot_ts<?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]*maapbaseline.Day{}
	count := map[string]int{}
	invalid := map[string]bool{}
	for rows.Next() {
		var slot, id string
		if err := rows.Scan(&slot, &id); err != nil {
			return nil, err
		}
		if len(slot) < 10 {
			return nil, errors.New("invalid MAAP slot")
		}
		date := slot[:10]
		d := result[date]
		if d == nil {
			d = &maapbaseline.Day{Observations: map[string][]string{}}
			result[date] = d
		}
		if len(slot) == 10 {
			count[date]++
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, slot)
		if err != nil {
			return nil, err
		}
		if at.Before(from) || !at.Before(until) {
			continue
		}
		channel, code := earthcarearchive.FileEdition(strings.TrimPrefix(id, "earthcare:"))
		if channel != earthcarearchive.MAAP {
			invalid[date] = true
			continue
		}
		k := maapbaseline.Observation(at, id)
		if !slices.Contains(d.Observations[k], code) {
			d.Observations[k] = append(d.Observations[k], code)
		}
	}
	for date, d := range result {
		d.Known = count[date] == len(keys) && !invalid[date]
	}
	return result, rows.Err()
}

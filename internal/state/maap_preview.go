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
	keys, err := s.maapKeys(ctx, key, sel.RelatedCollections)
	if err != nil {
		return p, sel, err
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

// maapDays prefers the catalogue listing and reads the per-day index only for
// days it does not cover. Never infer absence from a gap in either.
func (s *Store) maapDays(ctx context.Context, keys []string, from, until time.Time) (map[string]*maapbaseline.Day, error) {
	listed, err := s.maapCoverage(ctx, time.Now())
	if err != nil {
		return nil, err
	}
	result := map[string]*maapbaseline.Day{}
	count := map[string]int{}
	invalid := map[string]bool{}
	at := func(date string) *maapbaseline.Day {
		d := result[date]
		if d == nil {
			d = &maapbaseline.Day{Observations: map[string][]string{}}
			result[date] = d
		}
		return d
	}
	add := func(date, observation, code string) {
		d := at(date)
		if !slices.Contains(d.Observations[observation], code) {
			d.Observations[observation] = append(d.Observations[observation], code)
		}
	}
	first, last := dayFloor(from), dayFloor(until.Add(-time.Nanosecond))
	// Index bounds for the days that remain.
	var openFirst, openLast time.Time
	covered := map[string]map[string]bool{}
	for _, key := range keys {
		covered[key] = map[string]bool{}
		for day := first; !day.After(last); day = day.AddDate(0, 0, 1) {
			if listed.has(key, day) {
				date := day.Format(time.DateOnly)
				covered[key][date] = true
				at(date)
				count[date]++
				continue
			}
			if openFirst.IsZero() || day.Before(openFirst) {
				openFirst = day
			}
			if day.After(openLast) {
				openLast = day
			}
		}
		if len(covered[key]) == 0 {
			continue
		}
		var timeErr error
		if err := s.maapListed(ctx, key, first, last, func(observation, code string) {
			stamp, _, _ := strings.Cut(observation, "/")
			start, err := time.Parse(time.RFC3339Nano, stamp)
			if err != nil {
				timeErr = err
			} else if date := stamp[:10]; covered[key][date] && !start.Before(from) && start.Before(until) {
				add(date, observation, code)
			}
		}); err != nil || timeErr != nil {
			return nil, errors.Join(err, timeErr)
		}
	}
	if !openFirst.IsZero() {
		if err := s.maapIndexedDays(ctx, keys, openFirst, openLast.AddDate(0, 0, 1), func(key, slot, id string) error {
			if len(slot) < 10 {
				return errors.New("invalid MAAP slot")
			}
			date := slot[:10]
			if covered[key][date] {
				return nil
			}
			at(date)
			if len(slot) == 10 {
				count[date]++
				return nil
			}
			start, err := time.Parse(time.RFC3339Nano, slot)
			if err != nil {
				return err
			}
			if start.Before(from) || !start.Before(until) {
				return nil
			}
			channel, code := earthcarearchive.FileEdition(strings.TrimPrefix(id, "earthcare:"))
			if channel != earthcarearchive.MAAP {
				invalid[date] = true
				return nil
			}
			add(date, maapbaseline.Observation(start, id), code)
			return nil
		}); err != nil {
			return nil, err
		}
	}
	for date, d := range result {
		d.Known = count[date] == len(keys) && !invalid[date]
	}
	return result, nil
}

// Read day completeness and granule keys in one statement. Never scan assets.
func (s *Store) maapIndexedDays(ctx context.Context, keys []string, first, last time.Time, each func(key, slot, id string) error) error {
	table := "official_slots"
	if s.postgres {
		table = "pg_official_granule_keys"
	}
	in := "(" + strings.Repeat("?,", len(keys)-1) + "?)"
	var args []any
	for range 2 {
		for _, key := range keys {
			args = append(args, key)
		}
		args = append(args, first.Format(time.DateOnly), last.Format(time.DateOnly))
	}
	rows, err := s.db.QueryContext(ctx, `SELECT product_key,day,'' AS item FROM official_days
 WHERE product_key IN `+in+` AND day>=? AND day<? AND state IN ('present','official_missing')
 UNION ALL SELECT product_key,slot_ts,granule_id FROM `+table+`
 WHERE product_key IN `+in+` AND slot_ts>=? AND slot_ts<?`, args...)
	if err != nil {
		return err
	}
	return scanRows(rows, func() error {
		var key, slot, id string
		if err := rows.Scan(&key, &slot, &id); err != nil {
			return err
		}
		return each(key, slot, id)
	})
}

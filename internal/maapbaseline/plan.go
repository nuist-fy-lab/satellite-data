package maapbaseline

import (
	"slices"
	"strings"
	"time"
)

type Segment struct {
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
	Baselines []string  `json:"baselines"`
	Missing   []string  `json:"missing"`
	Unknown   bool      `json:"unknown,omitempty"`
}

// Indexing counts the UTC days still being looked up in the official
// catalogue. Failed days are waiting for their retry.
type Indexing struct {
	Pending int `json:"pending"`
	Failed  int `json:"failed"`
}
type Preview struct {
	Indexing       Indexing  `json:"indexing"`
	RequiresChoice bool      `json:"requires_choice"`
	Blocked        bool      `json:"blocked"`
	ReviewedOn     string    `json:"reviewed_on,omitempty"`
	Mode           string    `json:"baseline_mode"`
	Selected       []string  `json:"processing_baselines"`
	Segments       []Segment `json:"segments"`
	Warnings       []string  `json:"warnings"`
	Revision       string    `json:"revision"`
	Reason         string    `json:"reason"`
}

// Preserve distinct orbit frames if they share a timestamp. Generation time
// and processing code are intentionally not part of an observation's key.
func Observation(start time.Time, id string) string {
	key := start.UTC().Format(time.RFC3339Nano)
	if i := strings.LastIndexByte(id, '_'); i >= 0 && len(id)-i == 7 {
		frame := id[i+1:]
		if frame[0] >= '0' && frame[0] <= '9' {
			key += "/" + frame
		}
	}
	return key
}

// Item is one catalogue entry. Observation is the key described above.
type Item struct{ Product, Observation, Code string }

type Day struct {
	Known        bool
	Observations map[string][]string
}

// Priority is stored in increasing order. Resolve against actual candidates,
// once per observation after collecting all pages and related collections.
func Pick(priority, candidates []string) string {
	for i := len(priority) - 1; i >= 0; i-- {
		if slices.Contains(candidates, priority[i]) {
			return priority[i]
		}
	}
	return ""
}

// Plan aggregates decisions by UTC day. Unindexed dates get a provisional
// effective-date projection only. Deployment end is not an observation cutoff.
func Plan(mode string, priority []string, revs []Revision, days map[string]*Day, start, end time.Time, policy Policy) Preview {
	p := Preview{Segments: []Segment{}, Mode: mode, Selected: []string{}, Warnings: []string{}}
	switch mode {
	case "latest":
		p.Reason = "同一观测仅下载实际可用、部署时间最新的基线。"
	case "uniform":
		p.Selected = slices.Clone(priority)
		p.Reason = "仅下载所选基线。缺失时跳过，不用其他版本补齐。"
	case "stable":
		p.ReviewedOn = policy.ReviewedOn
		p.Reason = policy.Reason
		if policy.ReviewedOn == "" {
			p.Blocked = true
			p.Reason = "该产品尚无人工审核通过的推荐，请改选统一基线或最新基线。"
			return p
		}
	}
	var unknown, missing, uncovered, possibleMatch bool

	for at := start.UTC(); at.Before(end); {
		date := at.Format(time.DateOnly)
		until := at.Truncate(24*time.Hour).AddDate(0, 0, 1)
		if until.After(end) {
			until = end.UTC()
		}
		d := days[date]
		seg := Segment{Start: at, End: until, Baselines: []string{}, Missing: []string{}, Unknown: d == nil || !d.Known}
		wanted := priority
		if mode == "stable" {
			code := policy.Periods.CodeAt(date)
			wanted = nil
			if code == "" {
				uncovered = true
			} else {
				wanted = []string{code}
				if !slices.Contains(p.Selected, code) {
					p.Selected = append(p.Selected, code)
				}
			}
		}
		seen := map[string]bool{}
		lacks := map[string]bool{}
		consider := func(codes []string, confirmed bool) {
			if mode == "uniform" || mode == "stable" {
				for _, c := range wanted {
					if slices.Contains(priority, c) && slices.Contains(codes, c) {
						seen[c] = true
					} else if confirmed {
						lacks[c] = true
					}
				}
			} else if c := Pick(priority, codes); c != "" {
				seen[c] = true
			}
		}
		if d != nil {
			for _, codes := range d.Observations {
				consider(codes, !seg.Unknown)
			}
		}
		if seg.Unknown {
			unknown = true
			if len(seen) == 0 {
				var possible []string
				for _, r := range revs {
					if r.ValidFrom != "" && r.ValidFrom <= date {
						possible = append(possible, r.Code)
					}
				}
				consider(possible, false)
			}
		} else if len(d.Observations) == 0 {
			consider(nil, true)
		}
		for _, c := range wanted {
			if seen[c] {
				seg.Baselines = append(seg.Baselines, c)
				possibleMatch = true
			}
			if lacks[c] || (mode == "stable" && !slices.Contains(priority, c)) {
				seg.Missing = append(seg.Missing, c)
				missing = true
			}
		}
		n := len(p.Segments)
		if n > 0 && p.Segments[n-1].Unknown == seg.Unknown && slices.Equal(p.Segments[n-1].Baselines, seg.Baselines) && slices.Equal(p.Segments[n-1].Missing, seg.Missing) {
			p.Segments[n-1].End = until
		} else {
			p.Segments = append(p.Segments, seg)
		}
		at = until
	}
	if mode == "stable" {
		p.RequiresChoice = unknown || missing || uncovered
		if uncovered {
			p.Warnings = append(p.Warnings, "部分日期没有经审核的推荐，不会自动换用其他版本。")
		}
		if !possibleMatch {
			p.Blocked = true
			p.Warnings = append(p.Warnings, "当前时段没有可下载的推荐基线，请改选基线或调整时段。")
		}
	}
	if unknown {
		p.Warnings = append(p.Warnings, "部分日期目录尚未完整索引，按适用起始日推测的版本仅供参考，实际以检索结果为准。")
	}
	if missing {
		p.Warnings = append(p.Warnings, "时间轴标出的基线在对应日期有部分或全部观测缺失。")
	}
	return p
}

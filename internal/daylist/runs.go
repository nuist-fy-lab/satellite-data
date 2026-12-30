// Package daylist finds the days on which an official archive holds a product.
// It lists directories and catalogue summaries, never the files themselves.
package daylist

import (
	"slices"
	"time"
)

// Runs are inclusive ranges of days since 1970-01-01, in order, with at least
// one day between two ranges.
type Runs [][2]int

func Day(t time.Time) int { return int(t.UTC().Unix() / 86400) }

func Date(day int) time.Time { return time.Unix(int64(day)*86400, 0).UTC() }

// Merge orders ranges and joins the ones that touch.
func Merge(ranges ...[2]int) Runs {
	slices.SortFunc(ranges, func(a, b [2]int) int { return a[0] - b[0] })
	var out Runs
	for _, r := range ranges {
		if n := len(out); n > 0 && r[0] <= out[n-1][1]+1 {
			out[n-1][1] = max(out[n-1][1], r[1])
		} else {
			out = append(out, r)
		}
	}
	return out
}

func FromDays(days map[int]bool) Runs {
	ranges := make([][2]int, 0, len(days))
	for day := range days {
		ranges = append(ranges, [2]int{day, day})
	}
	return Merge(ranges...)
}

// Clip keeps the part from first to last.
func (r Runs) Clip(first, last int) Runs {
	var out Runs
	for _, run := range r {
		if from, to := max(run[0], first), min(run[1], last); from <= to {
			out = append(out, [2]int{from, to})
		}
	}
	return out
}

// Update replaces everything from day on with a newer listing.
func (r Runs) Update(day int, newer Runs) Runs {
	old := r.Clip(0, day-1)
	return Merge(slices.Concat(old, newer.Clip(day, 1<<30))...)
}

// Pack writes the first day, then alternating lengths and gaps.
func (r Runs) Pack() []int {
	out := make([]int, 0, 2*len(r))
	at := 0
	for _, run := range r {
		out = append(out, run[0]-at, run[1]-run[0]+1)
		at = run[1] + 1
	}
	return out
}

func Unpack(packed []int) Runs {
	var out Runs
	at := 0
	for i := 0; i+1 < len(packed); i += 2 {
		from := at + packed[i]
		at = from + packed[i+1]
		out = append(out, [2]int{from, at - 1})
	}
	return out
}

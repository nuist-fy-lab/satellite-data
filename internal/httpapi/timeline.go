package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/daylist"
	"github.com/nuist-fy-lab/satellite-data/internal/maapbaseline"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

// A row is one processing baseline or version of a product.
type timelineRow struct {
	Code string `json:"code,omitempty"`
	Tone string `json:"tone,omitempty"`
	// Days alternate gaps and lengths, starting at 1970-01-01.
	Days  []int `json:"days,omitempty"`
	Local []int `json:"local,omitempty"`
	// Pending rows still wait for their first official listing.
	Pending bool `json:"pending,omitempty"`

	order []int
}

type timelineProduct struct {
	Source     string        `json:"source"`
	Satellite  string        `json:"satellite"`
	Instrument string        `json:"instrument,omitempty"`
	Level      string        `json:"level,omitempty"`
	Name       string        `json:"name"`
	Title      string        `json:"title,omitempty"`
	Access     string        `json:"access,omitempty"`
	Rows       []timelineRow `json:"rows"`
}

type timelineResponse struct {
	Today    int               `json:"today"`
	Products []timelineProduct `json:"products"`
}

func buildTimelines(ctx context.Context, store *state.Store, now time.Time) (timelineResponse, error) {
	out := timelineResponse{Today: daylist.Day(now), Products: []timelineProduct{}}
	products, err := store.Products(ctx, "")
	if err != nil {
		return out, err
	}
	official, err := store.Timelines(ctx)
	if err != nil {
		return out, err
	}
	local, err := store.ArchivedDays(ctx)
	if err != nil {
		return out, err
	}
	baselines := store.MAAPTimeline.Catalog()
	at := map[string]int{}
	for _, p := range products {
		if daylist.Archive(p) == "" {
			continue
		}
		listed, ok := official[p.ProductKey]
		if p.SourceID == "earthcare" {
			item := timelineItem(p, p.DataType)
			item.Access = p.Metadata["access_class"]
			codes := map[string]bool{}
			for code := range listed.Days {
				codes[code] = true
			}
			for code := range local[p.ProductKey] {
				codes[code] = true
			}
			for _, code := range slices.Sorted(maps.Keys(codes)) {
				item.Rows = append(item.Rows, timelineRow{Code: code, Tone: baselineTone(baselines, p.DataType, code),
					Days: listed.Days[code].Pack(), Local: local[p.ProductKey][code].Pack()})
			}
			if len(item.Rows) == 0 {
				item.Rows = []timelineRow{{Pending: !ok}}
			}
			out.Products = append(out.Products, item)
			continue
		}
		name, code, order := productVersion(p)
		row := timelineRow{Code: code, Days: listed.Days[""].Pack(), Local: local[p.ProductKey][""].Pack(), Pending: !ok, order: order}
		id := p.SourceID + "|" + p.Satellite + "|" + name
		i, seen := at[id]
		if !seen {
			i = len(out.Products)
			at[id] = i
			out.Products = append(out.Products, timelineItem(p, name))
		}
		out.Products[i].Rows = append(out.Products[i].Rows, row)
	}
	for i := range out.Products {
		rankVersions(out.Products[i].Rows)
	}
	return out, nil
}

func timelineItem(p model.Product, name string) timelineProduct {
	item := timelineProduct{Source: p.SourceID, Satellite: p.Satellite, Instrument: p.Instrument, Level: p.Level, Name: name, Title: p.DisplayName}
	if item.Title == name || item.Title == p.DataType {
		item.Title = ""
	}
	return item
}

var (
	calipsoVersion  = regexp.MustCompile(`-V\d+-\d+$`)
	cloudsatVersion = regexp.MustCompile(`^(.+)\.(?:P(\d*)_)?R(\d+)`)
	digits          = regexp.MustCompile(`\d+`)
)

const reprocessed = "重处理"

// productVersion splits a catalogue product into the name shared by all its
// versions, the version and its age.
func productVersion(p model.Product) (name, code string, order []int) {
	numbers := func(text string) []int {
		var out []int
		for _, part := range digits.FindAllString(text, -1) {
			n, _ := strconv.Atoi(part)
			out = append(out, n)
		}
		return out
	}
	name = p.DataType
	switch source := p.SourceID; {
	case strings.HasPrefix(name, "EO:EUM:"):
		return p.DisplayName, "", nil
	case strings.HasPrefix(source, "goes"):
		// Reprocessing replaces the operational files without retiring them.
		if base, ok := strings.CutSuffix(name, "-Reproc"); ok {
			return base, reprocessed, nil
		}
	case source == "cloudsat":
		if m := cloudsatVersion.FindStringSubmatch(name); m != nil {
			return m[1], strings.TrimPrefix(name, m[1]+"."), append(numbers(m[3]), append(numbers(m[2]), 0)[0])
		}
	case p.Version != "" && daylist.Archive(p) == daylist.NASA:
		code = p.Version
		if source == "modis" || source == "viirs" {
			code = "C" + code
		} else if code[0] >= '0' && code[0] <= '9' {
			code = "V" + code
		}
		return calipsoVersion.ReplaceAllString(name, ""), code, numbers(p.Version)
	}
	return name, "", nil
}

// rankVersions orders versions from old to new and marks the newest one.
func rankVersions(rows []timelineRow) {
	slices.SortStableFunc(rows, func(a, b timelineRow) int { return slices.Compare(a.order, b.order) })
	for i := range rows {
		switch {
		case len(rows) == 1 || rows[i].order == nil:
		case i == len(rows)-1:
			rows[i].Tone = "latest"
		default:
			rows[i].Tone = "older"
		}
	}
	for i := range rows {
		if rows[i].Code == "" && slices.ContainsFunc(rows, func(row timelineRow) bool { return row.Code == reprocessed }) {
			rows[i].Code = "原始"
		}
	}
}

// baselineTone follows maapToneOf in web/static/app.js.
func baselineTone(c maapbaseline.Catalog, product, code string) string {
	if code == "" {
		return ""
	}
	policy := c.Recommendations[product]
	for _, period := range policy.Periods {
		if period.Code == code {
			if policy.Evidence == "weak" {
				return "weak"
			}
			return "stable"
		}
	}
	var newest maapbaseline.Period
	for _, period := range c.History[product] {
		if period.Available && period.Deployment >= newest.Deployment {
			newest = period
		}
	}
	switch newest.Code {
	case "":
		return ""
	case code:
		return "frontier"
	}
	return "older"
}

const timelineFresh = 5 * time.Minute

// The timelines change a few times a day. Requests get the last copy at once
// and an old copy is rebuilt behind them.
type timelineCache struct {
	mu       sync.Mutex
	body     json.RawMessage
	built    time.Time
	building bool
}

func (s *Server) timeline(w http.ResponseWriter, r *http.Request) {
	c := &s.timelines
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.body == nil {
		body, err := s.timelineBody(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		c.body, c.built = body, time.Now()
	} else if time.Since(c.built) > timelineFresh && !c.building {
		c.building = true
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			body, err := s.timelineBody(ctx)
			c.mu.Lock()
			defer c.mu.Unlock()
			c.building, c.built = false, time.Now()
			if err != nil {
				slog.Warn("rebuild product timelines", "error", err)
				return
			}
			c.body = body
		}()
	}
	writeCoverage(w, r, c.body)
}

func (s *Server) timelineBody(ctx context.Context) (json.RawMessage, error) {
	payload, err := buildTimelines(ctx, s.store, time.Now())
	if err != nil {
		return nil, err
	}
	return json.Marshal(payload)
}

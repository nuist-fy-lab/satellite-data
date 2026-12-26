package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/downloadfilter"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

var (
	maapCodeRe = regexp.MustCompile(`^[A-Z]{2}$`)
	jaxaCodeRe = regexp.MustCompile(`^v[A-Z][a-z]$`)
)

// One immutable view per revision. Unchanged panels and day buffers are
// shared with prior revisions. Only connected clients drive refreshes.
type calendarPanel struct {
	Product     string                     `json:"product"`
	Spans       [][3]int                   `json:"spans,omitempty"`
	Coverage    bool                       `json:"coverage,omitempty"`
	Bands       []int                      `json:"bands,omitempty"`
	Pending     int                        `json:"pending,omitempty"`
	Days        map[string]json.RawMessage `json:"days,omitempty"`
	Removed     []string                   `json:"removed,omitempty"`
	Revisions   *[]string                  `json:"revisions,omitempty"`
	PendingMAAP *map[string]map[string]int `json:"pending_maap,omitempty"`
	Capacity    *calendarCapacityResult    `json:"capacity,omitempty"`
	detailed    bool
}

type calendarView struct {
	id     string
	panels map[string]*calendarPanel
}

type calendarPatch struct {
	Reset   bool             `json:"reset,omitempty"`
	Panels  []*calendarPanel `json:"panels,omitempty"`
	Removed []string         `json:"removed,omitempty"`
}

type calendarFeed struct {
	sync.Mutex
	subscribers         int
	deferred            bool
	checked, reconciled time.Time
	stamps              map[string]string
	history             []*calendarView
}

type calendarCache struct {
	sync.Mutex
	feeds map[string]*calendarFeed
	keys  []string
}

func (c *calendarCache) acquire(key string) *calendarFeed {
	c.Lock()
	defer c.Unlock()
	if c.feeds == nil {
		c.feeds = map[string]*calendarFeed{}
	}
	if i := slices.Index(c.keys, key); i >= 0 {
		c.keys = slices.Delete(c.keys, i, i+1)
		f := c.feeds[key]
		f.subscribers++
		c.keys = append(c.keys, key)
		return f
	}
	for i := 0; len(c.keys) >= 64 && i < len(c.keys); {
		candidate := c.keys[i]
		if c.feeds[candidate].subscribers == 0 {
			delete(c.feeds, candidate)
			c.keys = slices.Delete(c.keys, i, i+1)
			continue
		}
		i++
	}
	f := &calendarFeed{subscribers: 1}
	c.feeds[key] = f
	c.keys = append(c.keys, key)
	return f
}

func (c *calendarCache) release(key string, f *calendarFeed) {
	c.Lock()
	defer c.Unlock()
	if c.feeds[key] == f && f.subscribers > 0 {
		f.subscribers--
	}
}

func ptrInt64Equal(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func capacityEqual(a, b *calendarCapacityResult) bool {
	if a == nil || b == nil {
		return a == b
	}
	return maps.Equal(a.RevisionBytes, b.RevisionBytes) &&
		ptrInt64Equal(a.ArchivedBytes, b.ArchivedBytes) &&
		a.ArchivePending == b.ArchivePending &&
		ptrInt64Equal(a.InFlightBytes, b.InFlightBytes) &&
		ptrInt64Equal(a.InFlightFiles, b.InFlightFiles) &&
		a.InFlightScope == b.InFlightScope &&
		a.Unestimated == b.Unestimated
}

func stringSlicePtrEqual(a, b *[]string) bool {
	if a == nil || len(*a) == 0 {
		return b == nil || len(*b) == 0
	}
	if b == nil {
		return false
	}
	return slices.Equal(*a, *b)
}

func pendingMAAPEqual(a, b *map[string]map[string]int) bool {
	if a == nil || len(*a) == 0 {
		return b == nil || len(*b) == 0
	}
	if b == nil {
		return false
	}
	return maps.EqualFunc(*a, *b, maps.Equal[map[string]int, map[string]int])
}

func calendarPanelEqual(a, b *calendarPanel) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Product == b.Product &&
		a.detailed == b.detailed &&
		slices.Equal(a.Spans, b.Spans) &&
		a.Coverage == b.Coverage &&
		a.Pending == b.Pending &&
		slices.Equal(a.Bands, b.Bands) &&
		maps.EqualFunc(a.Days, b.Days, func(x, y json.RawMessage) bool { return bytes.Equal(x, y) }) &&
		stringSlicePtrEqual(a.Revisions, b.Revisions) &&
		pendingMAAPEqual(a.PendingMAAP, b.PendingMAAP) &&
		capacityEqual(a.Capacity, b.Capacity)
}

func (v *calendarView) diff(old *calendarView) calendarPatch {
	p := calendarPatch{Reset: old == nil}
	for _, key := range slices.Sorted(maps.Keys(v.panels)) {
		panel := v.panels[key]
		if old == nil {
			p.Panels = append(p.Panels, panel)
			continue
		}
		before := old.panels[key]
		if before == panel {
			continue
		}
		if before == nil {
			p.Panels = append(p.Panels, panel)
			continue
		}
		if !panel.detailed {
			spansChanged := !slices.Equal(before.Spans, panel.Spans)
			capChanged := !capacityEqual(before.Capacity, panel.Capacity)
			if !spansChanged && !capChanged {
				continue
			}
			delta := &calendarPanel{Product: panel.Product}
			if spansChanged {
				delta.Spans = panel.Spans
			}
			if capChanged {
				delta.Capacity = panel.Capacity
			}
			p.Panels = append(p.Panels, delta)
			continue
		}
		delta := calendarPanel{Product: panel.Product, Coverage: panel.Coverage, Pending: panel.Pending}
		changed := before.Coverage != panel.Coverage || before.Pending != panel.Pending
		days := map[string]json.RawMessage{}
		for day, row := range panel.Days {
			if !bytes.Equal(before.Days[day], row) {
				days[day] = row
				changed = true
			}
		}
		if len(days) > 0 {
			delta.Days = days
		}
		for day := range before.Days {
			if _, ok := panel.Days[day]; !ok {
				delta.Removed = append(delta.Removed, day)
				changed = true
			}
		}
		slices.Sort(delta.Removed)
		if !slices.Equal(before.Bands, panel.Bands) {
			delta.Bands = panel.Bands
			changed = true
		}
		if !stringSlicePtrEqual(before.Revisions, panel.Revisions) {
			if panel.Revisions == nil {
				empty := []string{}
				delta.Revisions = &empty
			} else {
				delta.Revisions = panel.Revisions
			}
			changed = true
		}
		if !pendingMAAPEqual(before.PendingMAAP, panel.PendingMAAP) {
			if panel.PendingMAAP == nil {
				empty := map[string]map[string]int{}
				delta.PendingMAAP = &empty
			} else {
				delta.PendingMAAP = panel.PendingMAAP
			}
			changed = true
		}
		if !capacityEqual(before.Capacity, panel.Capacity) {
			delta.Capacity = panel.Capacity
			changed = true
		}
		if changed {
			p.Panels = append(p.Panels, &delta)
		}
	}
	if old != nil {
		for k := range old.panels {
			if v.panels[k] == nil {
				p.Removed = append(p.Removed, k)
			}
		}
		slices.Sort(p.Removed)
	}
	return p
}

type calendarQuery struct {
	sources, products []string
	year              int
	bands             bool
	detail            bool
	baseline, version string
	revs              map[string]string
}

func (q calendarQuery) feedKey() string {
	values := url.Values{}
	values.Set("year", strconv.Itoa(q.year))
	if len(q.sources) > 0 {
		sources := slices.Clone(q.sources)
		slices.Sort(sources)
		values.Set("sources", strings.Join(sources, ","))
		if q.detail {
			values.Set("detail", "1")
			for _, key := range slices.Sorted(maps.Keys(q.revs)) {
				values.Add("rev", key+"="+q.revs[key])
			}
		}
	} else {
		products := slices.Clone(q.products)
		slices.Sort(products)
		for _, product := range products {
			values.Add("product", product)
		}
		if q.bands {
			values.Set("bands", "1")
		}
		if q.baseline != "" {
			values.Set("baseline", q.baseline)
		}
		if q.version != "" {
			values.Set("version", q.version)
		}
	}
	return values.Encode()
}

func earthcareStamp(stamps map[string]string, key string) string {
	_, dataType, ok := strings.Cut(key, ":")
	if ok {
		if idx := strings.LastIndex(dataType, ":"); idx >= 0 {
			dataType = dataType[idx+1:]
		}
	}
	return stamps[key] + "|" + stamps["type:"+dataType] + "|" + stamps[""]
}

func isEarthCAREJAXA(key string) bool {
	return strings.HasPrefix(key, "earthcare:GPortal:")
}

func filterEarthCARERevisions(key string, raw []string) []string {
	valid := maapCodeRe
	if isEarthCAREJAXA(key) {
		valid = jaxaCodeRe
	}
	seen := map[string]bool{}
	var out []string
	for _, code := range raw {
		if valid.MatchString(code) && !seen[code] {
			seen[code] = true
			out = append(out, code)
		}
	}
	slices.Sort(out)
	slices.Reverse(out)
	return out
}

func parseEarthCARERevisionList(key, raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	isJAXA := isEarthCAREJAXA(key)
	valid := maapCodeRe
	if isJAXA {
		valid = jaxaCodeRe
	}
	parts := strings.Split(raw, ",")
	if len(parts) > 26*26 {
		return "", false
	}
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		code := strings.TrimSpace(part)
		if !isJAXA {
			code = strings.ToUpper(code)
		}
		if !valid.MatchString(code) {
			return "", false
		}
		out = append(out, code)
	}
	return strings.Join(out, ","), true
}

func (s *Server) readEarthCAREDetailPanel(ctx context.Context, key string, year int, rev string, availRevs []string, pending map[string]map[string]int, capVal *calendarCapacityResult) (*calendarPanel, error) {
	p := &calendarPanel{
		Product:  key,
		Days:     map[string]json.RawMessage{},
		Capacity: capVal,
		detailed: true,
	}
	if len(availRevs) > 0 {
		revs := slices.Clone(availRevs)
		p.Revisions = &revs
	}
	if len(pending) > 0 {
		filtered := make(map[string]map[string]int, len(pending))
		for day, counts := range pending {
			filtered[day] = maps.Clone(counts)
		}
		p.PendingMAAP = &filtered
	}
	var data state.YearResponse
	var err error
	if rev != "" {
		if isEarthCAREJAXA(key) {
			data, err = s.store.YearForRevision(ctx, key, "", rev, year)
		} else {
			data, err = s.store.YearForRevision(ctx, key, rev, "", year)
		}
	} else {
		data, err = s.store.Year(ctx, key, year)
	}
	if err != nil {
		return nil, err
	}
	for _, row := range data.Days {
		p.Days[row.Day], err = json.Marshal(row)
		if err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (s *Server) readCalendar(ctx context.Context, q calendarQuery, f *calendarFeed, prev *calendarView) (*calendarView, bool, error) {
	v := &calendarView{panels: map[string]*calendarPanel{}}
	put := func(p *calendarPanel) {
		old := prev.panels[p.Product]
		if calendarPanelEqual(old, p) {
			p = old
		}
		v.panels[p.Product] = p
	}
	capCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	deferred := false
	readCap := func(key string) *calendarCapacityResult {
		capVal, capDeferred := s.panelCapacity(capCtx, key, q.year, capCtx.Err() == nil)
		if capDeferred {
			deferred = true
		}
		return capVal
	}
	refreshCapacities := func() {
		for _, key := range slices.Sorted(maps.Keys(prev.panels)) {
			old := prev.panels[key]
			capVal := readCap(key)
			if capacityEqual(old.Capacity, capVal) {
				v.panels[key] = old
				continue
			}
			copied := *old
			copied.Capacity = capVal
			v.panels[key] = &copied
		}
	}

	reconcile := f.reconciled.IsZero() || time.Since(f.reconciled) >= 2*time.Minute
	if len(q.sources) > 0 && !q.detail {
		stamps, err := s.store.CalendarOverviewRevisions(ctx, q.sources, q.year)
		if err != nil {
			return nil, false, err
		}
		if !reconcile && prev.id != "" && maps.Equal(stamps, f.stamps) {
			refreshCapacities()
			if maps.Equal(prev.panels, v.panels) {
				return prev, deferred, nil
			}
			v.id = rand.Text()
			return v, deferred, nil
		}
		err = s.store.VisitCalendarOverview(ctx, q.sources, q.year, func(row state.CalendarProductSpans) error {
			put(&calendarPanel{Product: row.Product, Spans: row.Spans, Capacity: readCap(row.Product)})
			return nil
		})
		if err != nil {
			return nil, false, err
		}
		f.stamps = stamps
		if reconcile {
			f.reconciled = time.Now()
		}
	} else if len(q.sources) > 0 && q.detail {
		stamps, err := s.store.CalendarOverviewRevisions(ctx, q.sources, q.year)
		if err != nil {
			return nil, false, err
		}
		if !reconcile && prev.id != "" && maps.Equal(stamps, f.stamps) {
			refreshCapacities()
			if maps.Equal(prev.panels, v.panels) {
				return prev, deferred, nil
			}
			v.id = rand.Text()
			return v, deferred, nil
		}
		yearStr := strconv.Itoa(q.year)
		yearPrefix := yearStr + "-"
		overviewSpans := map[string][][3]int{}
		productSet := map[string]struct{}{}
		err = s.store.VisitCalendarOverview(ctx, q.sources, q.year, func(row state.CalendarProductSpans) error {
			productSet[row.Product] = struct{}{}
			if !strings.HasPrefix(row.Product, "earthcare:") {
				overviewSpans[row.Product] = row.Spans
			}
			return nil
		})
		if err != nil {
			return nil, false, err
		}
		archived, err := s.store.ArchivedEarthCARERevisions(ctx)
		if err != nil {
			return nil, false, err
		}
		availByKey := map[string][]string{}
		for key, byYear := range archived {
			if codes := filterEarthCARERevisions(key, byYear[yearStr]); len(codes) > 0 {
				availByKey[key] = codes
				productSet[key] = struct{}{}
			}
		}
		pendingAll, err := s.store.PendingMAAPFiles(ctx)
		if err != nil {
			return nil, false, err
		}
		catalog, err := s.store.ProductsBySources(ctx, q.sources)
		if err != nil {
			return nil, false, err
		}
		pendingByKey := map[string]map[string]map[string]int{}
		for _, item := range catalog {
			if !strings.Contains(item.ProductKey, "_MAAP:") {
				continue
			}
			if byDay := pendingAll[item.DataType]; len(byDay) > 0 {
				filtered := map[string]map[string]int{}
				for day, counts := range byDay {
					if strings.HasPrefix(day, yearPrefix) {
						filtered[day] = counts
					}
				}
				if len(filtered) > 0 {
					pendingByKey[item.ProductKey] = filtered
					productSet[item.ProductKey] = struct{}{}
				}
			}
		}
		for _, key := range slices.Sorted(maps.Keys(productSet)) {
			if !strings.HasPrefix(key, "earthcare:") {
				put(&calendarPanel{Product: key, Spans: overviewSpans[key], Capacity: readCap(key)})
				continue
			}
			if !reconcile && prev.panels[key] != nil && prev.panels[key].detailed && earthcareStamp(f.stamps, key) == earthcareStamp(stamps, key) {
				old := prev.panels[key]
				capVal := readCap(key)
				if capacityEqual(old.Capacity, capVal) {
					v.panels[key] = old
				} else {
					copied := *old
					copied.Capacity = capVal
					v.panels[key] = &copied
				}
				continue
			}
			availRevs := availByKey[key]
			rev := q.revs[key]
			if rev == "" && len(availRevs) > 0 {
				rev = strings.Join(availRevs, ",")
			}
			p, err := s.readEarthCAREDetailPanel(ctx, key, q.year, rev, availRevs, pendingByKey[key], readCap(key))
			if err != nil {
				return nil, false, err
			}
			put(p)
		}
		f.stamps = stamps
		if reconcile {
			f.reconciled = time.Now()
		}
	} else {
		stamps, err := s.store.CalendarProductRevisions(ctx, q.products, q.year, q.bands)
		if err != nil {
			return nil, false, err
		}
		for _, key := range q.products {
			curStamp := stamps[key] + "|" + stamps[""]
			prevStamp := f.stamps[key] + "|" + f.stamps[""]
			if strings.HasPrefix(key, "earthcare:") {
				curStamp = earthcareStamp(stamps, key)
				prevStamp = earthcareStamp(f.stamps, key)
			}
			if !reconcile && prev.panels[key] != nil && prevStamp == curStamp {
				old := prev.panels[key]
				capVal := readCap(key)
				if capacityEqual(old.Capacity, capVal) {
					v.panels[key] = old
				} else {
					copied := *old
					copied.Capacity = capVal
					v.panels[key] = &copied
				}
				continue
			}
			p := &calendarPanel{Product: key, Coverage: q.bands, Days: map[string]json.RawMessage{}, Capacity: readCap(key), detailed: true}
			if q.bands {
				data, err := s.store.BandCoverageYear(ctx, key, q.year)
				if err != nil {
					return nil, false, err
				}
				p.Bands, p.Pending = data.Bands, data.Pending
				for _, row := range data.Days {
					ordinal := row[0].(int)
					day := time.Date(q.year, 1, ordinal+1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
					p.Days[day], err = json.Marshal(row)
					if err != nil {
						return nil, false, err
					}
				}
			} else {
				var data state.YearResponse
				var err error
				if q.baseline != "" || q.version != "" {
					data, err = s.store.YearForRevision(ctx, key, q.baseline, q.version, q.year)
				} else {
					data, err = s.store.Year(ctx, key, q.year)
				}
				if err != nil {
					return nil, false, err
				}
				for _, row := range data.Days {
					p.Days[row.Day], err = json.Marshal(row)
					if err != nil {
						return nil, false, err
					}
				}
			}
			put(p)
		}
		f.stamps = stamps
		if reconcile {
			f.reconciled = time.Now()
		}
	}
	if prev.id != "" && maps.Equal(prev.panels, v.panels) {
		return prev, deferred, nil
	}
	v.id = rand.Text()
	return v, deferred, nil
}

func (s *Server) calendarChanges(ctx context.Context, q calendarQuery, f *calendarFeed, cursor string, force bool, minCheck time.Duration) (*calendarView, *calendarView, bool, error) {
	f.Lock()
	defer f.Unlock()
	var old *calendarView
	latest := &calendarView{}
	for _, v := range f.history {
		latest = v
		if cursor == v.id {
			old = v
		}
	}
	if force {
		f.reconciled = time.Time{}
	}
	if force || latest.id == "" || time.Since(f.checked) >= minCheck {
		next, deferred, err := s.readCalendar(ctx, q, f, latest)
		if err != nil {
			return nil, nil, false, err
		}
		f.checked = time.Now()
		f.deferred = deferred
		if next != latest {
			if len(f.history) == 24 {
				f.history = slices.Delete(f.history, 0, 1)
			}
			f.history = append(f.history, next)
			latest = next
		}
	}
	return latest, old, f.deferred, nil
}

func (s *Server) calendarStream(w http.ResponseWriter, r *http.Request) {
	params := r.URL.Query()
	year, _ := strconv.Atoi(params.Get("year"))
	sources, err := calendarSourceIDs(params.Get("sources"))
	baseline := strings.ToUpper(strings.TrimSpace(params.Get("processing_baseline")))
	if baseline == "" {
		baseline = strings.ToUpper(strings.TrimSpace(params.Get("baseline")))
	}
	version := strings.TrimSpace(params.Get("processing_version"))
	rawProducts := params["product"]
	products := make([]string, 0, len(rawProducts))
	seenProduct := map[string]bool{}
	mainProduct := ""
	for _, raw := range rawProducts {
		key := strings.TrimSpace(raw)
		if key == "" {
			continue
		}
		if mainProduct == "" {
			mainProduct = key
		}
		if !seenProduct[key] {
			seenProduct[key] = true
			products = append(products, key)
		}
	}
	detail := len(sources) > 0 && params.Get("detail") == "1" && slices.Contains(sources, "earthcare")
	q := calendarQuery{sources: sources, products: products, year: year, detail: detail, baseline: baseline, version: version}
	if err != nil || year < 1970 || year > 2100 || (len(sources) == 0) == (len(q.products) == 0) || len(q.products) > 32 ||
		(q.baseline != "" && q.version != "") || ((q.baseline != "" || q.version != "") && len(q.products) != 1) {
		writeError(w, http.StatusBadRequest, errors.New("invalid calendar selection"))
		return
	}
	rawRevs := params["rev"]
	if len(rawRevs) > 0 {
		if !q.detail || len(rawRevs) > 32 {
			writeError(w, http.StatusBadRequest, errors.New("invalid calendar revision override"))
			return
		}
		q.revs = make(map[string]string, len(rawRevs))
		for _, entry := range rawRevs {
			key, rawCodes, ok := strings.Cut(entry, "=")
			key = strings.TrimSpace(key)
			if !ok || !strings.HasPrefix(key, "earthcare:") {
				writeError(w, http.StatusBadRequest, errors.New("invalid calendar revision override"))
				return
			}
			codes, valid := parseEarthCARERevisionList(key, rawCodes)
			if !valid {
				writeError(w, http.StatusBadRequest, errors.New("invalid EarthCARE revision code"))
				return
			}
			if source, _, err := s.store.ProductSource(r.Context(), key); err != nil || source != "earthcare" {
				writeError(w, http.StatusBadRequest, errors.New("invalid calendar revision product"))
				return
			}
			q.revs[key] = codes
		}
	}
	for _, key := range q.products {
		source, product, err := s.store.ProductSource(r.Context(), key)
		if err != nil || ((q.baseline != "" || q.version != "") && source != "earthcare") {
			writeError(w, http.StatusBadRequest, errors.New("invalid calendar product"))
			return
		}
		q.bands = len(q.products) == 1 && params.Get("bands") == "1" && downloadfilter.ForProduct(source, product.ProductKey) != nil
	}
	cursor := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if cursor == "" {
		cursor = params.Get("cursor")
	}
	force := params.Get("refresh") == "1" && cursor == ""
	feedKey := q.feedKey()
	f := s.calendars.acquire(feedKey)
	defer s.calendars.release(feedKey, f)

	stream, err := newSSEWriter(w)
	if err != nil {
		return
	}
	var heartbeat time.Time
	warming := false
	for first := true; ; first = false {
		minCheck := 4 * time.Second
		if warming {
			minCheck = 1500 * time.Millisecond
		}
		v, old, deferred, err := s.calendarChanges(r.Context(), q, f, cursor, force && first, minCheck)
		if err != nil {
			if r.Context().Err() == nil {
				_, _ = stream.event("unavailable", struct{}{}, false)
			}
			return
		}
		warming = deferred
		for _, panel := range v.panels {
			if panel.Pending > 0 {
				warming = true
				break
			}
		}
		if first || v != old {
			if _, err = stream.eventWithID("calendar", "calendar", v.id, v.diff(old), false); err != nil {
				return
			}
			delete(stream.last, "calendar")
			cursor = v.id
			if first && old == nil {
				for _, key := range q.products {
					if panel := v.panels[key]; panel != nil {
						s.queueCalendarYear(key, year, len(panel.Days))
					}
				}
			}
		}
		if first || time.Since(heartbeat) >= 15*time.Second {
			heartbeat = time.Now()
			if mainProduct != "" {
				status, e := s.store.ProductArchiveIndexStatus(r.Context(), mainProduct, year)
				if e == nil {
					if _, err = stream.event("archive", status, true); err != nil {
						return
					}
				}
			}
			if !first {
				if stream.heartbeat() != nil {
					return
				}
			}
		}
		sleep := 5 * time.Second
		if warming {
			sleep = 2 * time.Second
		}
		timer := time.NewTimer(sleep)
		select {
		case <-r.Context().Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

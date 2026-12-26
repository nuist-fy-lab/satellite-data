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
	"github.com/nuist-fy-lab/satellite-data/internal/model"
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

type earthcarePanelKey struct {
	product string
	year    int
	rev     string
}

type earthcarePanelEntry struct {
	stamp string
	gen   uint64
	days  map[string]json.RawMessage
}

type earthcarePanelCache struct {
	mu      sync.Mutex
	gen     uint64
	entries map[earthcarePanelKey]earthcarePanelEntry
	keys    []earthcarePanelKey
}

func (c *earthcarePanelCache) nextGen() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	return c.gen
}

func (c *earthcarePanelCache) get(key earthcarePanelKey) (earthcarePanelEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return earthcarePanelEntry{}, false
	}
	if i := slices.Index(c.keys, key); i >= 0 && i != len(c.keys)-1 {
		c.keys = slices.Delete(c.keys, i, i+1)
		c.keys = append(c.keys, key)
	}
	return entry, true
}

func (c *earthcarePanelCache) put(key earthcarePanelKey, stamp string, gen uint64, days map[string]json.RawMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[earthcarePanelKey]earthcarePanelEntry{}
	}
	if prev, ok := c.entries[key]; ok {
		if stamp == prev.stamp && gen < prev.gen {
			return
		}
		if i := slices.Index(c.keys, key); i >= 0 {
			c.keys = slices.Delete(c.keys, i, i+1)
		}
	} else if len(c.keys) >= 64 {
		oldest := c.keys[0]
		delete(c.entries, oldest)
		c.keys = c.keys[1:]
	}
	c.entries[key] = earthcarePanelEntry{stamp: stamp, gen: gen, days: days}
	c.keys = append(c.keys, key)
}

type pendingWarmTarget struct {
	rev string
	gen uint64
}

type warmJob struct {
	key       string
	stamp     string
	rev       string
	availRevs []string
	pending   map[string]map[string]int
	explicit  bool
}

type calendarFeed struct {
	sync.Mutex
	subscribers         int
	deferred            bool
	checked, reconciled time.Time
	stamps              map[string]string
	history             []*calendarView
	warmMu              sync.Mutex
	warmActive          bool
	warmDone            chan struct{}
	pendingWarm         map[string]pendingWarmTarget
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
		if before == nil || before.detailed != panel.detailed {
			p.Panels = append(p.Panels, panel)
			continue
		}
		if !panel.detailed {
			spansChanged := !slices.Equal(before.Spans, panel.Spans)
			capChanged := !capacityEqual(before.Capacity, panel.Capacity)
			pendingChanged := before.Pending != panel.Pending
			revsChanged := !stringSlicePtrEqual(before.Revisions, panel.Revisions)
			pendingMAAPChanged := !pendingMAAPEqual(before.PendingMAAP, panel.PendingMAAP)
			if !spansChanged && !capChanged && !pendingChanged && !revsChanged && !pendingMAAPChanged {
				continue
			}
			delta := &calendarPanel{Product: panel.Product, Pending: panel.Pending}
			if spansChanged {
				delta.Spans = panel.Spans
			}
			if revsChanged {
				if panel.Revisions == nil {
					empty := []string{}
					delta.Revisions = &empty
				} else {
					delta.Revisions = panel.Revisions
				}
			}
			if pendingMAAPChanged {
				if panel.PendingMAAP == nil {
					empty := map[string]map[string]int{}
					delta.PendingMAAP = &empty
				} else {
					delta.PendingMAAP = panel.PendingMAAP
				}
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
	only              []string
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
			for _, key := range q.only {
				values.Add("only", key)
			}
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

type earthcareArchiveMetaCall[T any] struct {
	done  chan struct{}
	stamp string
	value T
	err   error
}

type earthcareArchiveMetaCache struct {
	mu           sync.Mutex
	archiveValid bool
	archiveStamp string
	archiveValue map[string]map[string][]string
	archiveCall  *earthcareArchiveMetaCall[map[string]map[string][]string]

	pendingValid bool
	pendingStamp string
	pendingValue map[string]map[string]map[string]int
	pendingCall  *earthcareArchiveMetaCall[map[string]map[string]map[string]int]
}

func (s *Server) cachedEarthCAREArchivedRevisions(ctx context.Context, stamp string, bypass bool) (map[string]map[string][]string, error) {
	c := &s.ecMeta
	c.mu.Lock()
	if !bypass && c.archiveValid && c.archiveStamp == stamp {
		val := c.archiveValue
		c.mu.Unlock()
		return val, nil
	}
	if !bypass && c.archiveCall != nil && c.archiveCall.stamp == stamp {
		call := c.archiveCall
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.value, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &earthcareArchiveMetaCall[map[string]map[string][]string]{done: make(chan struct{}), stamp: stamp}
	c.archiveCall = call
	c.mu.Unlock()

	go func() {
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		val, err := s.store.ArchivedEarthCARERevisions(loadCtx)
		cancel()
		call.value, call.err = val, err
		c.mu.Lock()
		if err == nil && c.archiveCall == call {
			c.archiveValid = true
			c.archiveStamp = stamp
			c.archiveValue = val
		}
		if c.archiveCall == call {
			c.archiveCall = nil
		}
		close(call.done)
		c.mu.Unlock()
	}()
	select {
	case <-call.done:
		return call.value, call.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Server) cachedEarthCAREPendingMAAP(ctx context.Context, stamp string, bypass bool) (map[string]map[string]map[string]int, error) {
	c := &s.ecMeta
	c.mu.Lock()
	if !bypass && c.pendingValid && c.pendingStamp == stamp {
		val := c.pendingValue
		c.mu.Unlock()
		return val, nil
	}
	if !bypass && c.pendingCall != nil && c.pendingCall.stamp == stamp {
		call := c.pendingCall
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.value, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &earthcareArchiveMetaCall[map[string]map[string]map[string]int]{done: make(chan struct{}), stamp: stamp}
	c.pendingCall = call
	c.mu.Unlock()

	go func() {
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		val, err := s.store.PendingMAAPFiles(loadCtx)
		cancel()
		call.value, call.err = val, err
		c.mu.Lock()
		if err == nil && c.pendingCall == call {
			c.pendingValid = true
			c.pendingStamp = stamp
			c.pendingValue = val
		}
		if c.pendingCall == call {
			c.pendingCall = nil
		}
		close(call.done)
		c.mu.Unlock()
	}()
	select {
	case <-call.done:
		return call.value, call.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func earthcareArchiveStamp(stamps map[string]string) string {
	var parts []string
	for k, v := range stamps {
		if strings.HasPrefix(k, "type:") {
			parts = append(parts, k+"="+v)
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, "|")
}

func earthcareCoreStampsEqual(a, b map[string]string) bool {
	for k, v := range a {
		if k == "" {
			continue
		}
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	for k, v := range b {
		if k == "" {
			continue
		}
		if av, ok := a[k]; !ok || av != v {
			return false
		}
	}
	return true
}

func clonePendingMAAP(pm map[string]map[string]int) *map[string]map[string]int {
	if len(pm) == 0 {
		return nil
	}
	filtered := make(map[string]map[string]int, len(pm))
	for day, counts := range pm {
		filtered[day] = maps.Clone(counts)
	}
	return &filtered
}

func filterPendingMAAPByYear(pendingAll map[string]map[string]map[string]int, catalog []model.Product, yearPrefix string) map[string]map[string]map[string]int {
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
			}
		}
	}
	return pendingByKey
}

func earthcareStamp(stamps map[string]string, key string) string {
	_, dataType, ok := strings.Cut(key, ":")
	if ok {
		if idx := strings.LastIndex(dataType, ":"); idx >= 0 {
			dataType = dataType[idx+1:]
		}
	}
	return stamps[key] + "|" + stamps["type:"+dataType]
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

func buildEarthCAREDetailPanel(key string, days map[string]json.RawMessage, availRevs []string, pending map[string]map[string]int, capVal *calendarCapacityResult) *calendarPanel {
	p := &calendarPanel{
		Product:     key,
		Days:        days,
		PendingMAAP: clonePendingMAAP(pending),
		Capacity:    capVal,
		detailed:    true,
	}
	if len(availRevs) > 0 {
		revs := slices.Clone(availRevs)
		p.Revisions = &revs
	}
	return p
}

func (s *Server) readEarthCAREDays(ctx context.Context, key string, year int, rev string) (map[string]json.RawMessage, error) {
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
	days := make(map[string]json.RawMessage, len(data.Days))
	for _, row := range data.Days {
		days[row.Day], err = json.Marshal(row)
		if err != nil {
			return nil, err
		}
	}
	return days, nil
}

func (s *Server) readEarthCAREDetailPanel(ctx context.Context, key string, year int, rev string, availRevs []string, pending map[string]map[string]int, capVal *calendarCapacityResult) (*calendarPanel, error) {
	days, err := s.readEarthCAREDays(ctx, key, year, rev)
	if err != nil {
		return nil, err
	}
	return buildEarthCAREDetailPanel(key, days, availRevs, pending, capVal), nil
}

func (s *Server) readCalendar(ctx context.Context, q calendarQuery, f *calendarFeed, prev *calendarView, force bool) (*calendarView, bool, error) {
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
		hasPlaceholder := false
		for _, panel := range prev.panels {
			if panel.Pending > 0 {
				hasPlaceholder = true
				break
			}
		}
		for key := range f.pendingWarm {
			if prev.panels[key] == nil {
				delete(f.pendingWarm, key)
			}
		}
		yearStr := strconv.Itoa(q.year)
		yearPrefix := yearStr + "-"
		if !reconcile && prev.id != "" && earthcareCoreStampsEqual(stamps, f.stamps) {
			scanChanged := stamps[""] != f.stamps[""]
			if !hasPlaceholder && len(f.pendingWarm) == 0 && !scanChanged {
				refreshCapacities()
				if maps.Equal(prev.panels, v.panels) {
					return prev, deferred, nil
				}
				v.id = rand.Text()
				return v, deferred, nil
			}
			var scanPending map[string]map[string]map[string]int
			needDiscovery := false
			if scanChanged {
				pendingAll, pErr := s.cachedEarthCAREPendingMAAP(ctx, stamps[""], force)
				if pErr != nil {
					return nil, false, pErr
				}
				catalog, cErr := s.store.ProductsBySources(ctx, q.sources)
				if cErr != nil {
					return nil, false, cErr
				}
				scanPending = filterPendingMAAPByYear(pendingAll, catalog, yearPrefix)
				for key := range scanPending {
					if prev.panels[key] == nil {
						needDiscovery = true
						break
					}
				}
			}
			if !needDiscovery {
				f.warmMu.Lock()
				active := f.warmActive
				f.warmMu.Unlock()
				for _, key := range slices.Sorted(maps.Keys(prev.panels)) {
					old := prev.panels[key]
					target, waiting := f.pendingWarm[key]
					if old.Pending == 0 && !waiting {
						capVal := readCap(key)
						if scanChanged {
							copied := *old
							copied.Capacity = capVal
							copied.PendingMAAP = clonePendingMAAP(scanPending[key])
							put(&copied)
						} else if capacityEqual(old.Capacity, capVal) {
							v.panels[key] = old
						} else {
							copied := *old
							copied.Capacity = capVal
							v.panels[key] = &copied
						}
						continue
					}
					rev := target.rev
					var availRevs []string
					if old.Revisions != nil {
						availRevs = *old.Revisions
						if rev == "" {
							rev = q.revs[key]
							if rev == "" && len(availRevs) > 0 {
								rev = strings.Join(availRevs, ",")
							}
						}
					}
					var pm map[string]map[string]int
					if scanChanged {
						pm = scanPending[key]
					} else if old.PendingMAAP != nil {
						pm = *old.PendingMAAP
					}
					curStamp := earthcareStamp(stamps, key)
					if entry, ok := s.ecPanels.get(earthcarePanelKey{product: key, year: q.year, rev: rev}); ok && entry.days != nil {
						if entry.stamp == curStamp && entry.gen >= target.gen {
							delete(f.pendingWarm, key)
							put(buildEarthCAREDetailPanel(key, entry.days, availRevs, pm, readCap(key)))
							continue
						}
						if old.Pending > 0 {
							// Immediately clear placeholders using cached days for the exact same revision.
							put(buildEarthCAREDetailPanel(key, entry.days, availRevs, pm, readCap(key)))
							deferred = true
							if !active {
								needDiscovery = true
							}
							continue
						}
					}
					if !active {
						needDiscovery = true
						break
					}
					deferred = true
					capVal := readCap(key)
					if scanChanged {
						copied := *old
						copied.Capacity = capVal
						copied.PendingMAAP = clonePendingMAAP(scanPending[key])
						put(&copied)
					} else if capacityEqual(old.Capacity, capVal) {
						v.panels[key] = old
					} else {
						copied := *old
						copied.Capacity = capVal
						v.panels[key] = &copied
					}
				}
				if scanChanged {
					f.stamps = stamps
				}
				if !needDiscovery {
					if maps.Equal(prev.panels, v.panels) {
						return prev, deferred, nil
					}
					v.id = rand.Text()
					return v, deferred, nil
				}
				clear(v.panels)
				deferred = false
			}
		}
		overviewSpans := map[string][][3]int{}
		productSet := map[string]struct{}{}
		var overviewErr, archivedErr, pendingErr, catalogErr error
		var archived map[string]map[string][]string
		var pendingAll map[string]map[string]map[string]int
		var catalog []model.Product
		var wg sync.WaitGroup
		wg.Add(4)
		go func() {
			defer wg.Done()
			overviewErr = s.store.VisitCalendarOverview(ctx, q.sources, q.year, func(row state.CalendarProductSpans) error {
				overviewSpans[row.Product] = row.Spans
				return nil
			})
		}()
		go func() {
			defer wg.Done()
			archived, archivedErr = s.cachedEarthCAREArchivedRevisions(ctx, earthcareArchiveStamp(stamps), force)
		}()
		go func() {
			defer wg.Done()
			pendingAll, pendingErr = s.cachedEarthCAREPendingMAAP(ctx, stamps[""], force)
		}()
		go func() {
			defer wg.Done()
			catalog, catalogErr = s.store.ProductsBySources(ctx, q.sources)
		}()
		wg.Wait()
		if overviewErr != nil {
			return nil, false, overviewErr
		}
		if archivedErr != nil {
			return nil, false, archivedErr
		}
		if pendingErr != nil {
			return nil, false, pendingErr
		}
		if catalogErr != nil {
			return nil, false, catalogErr
		}
		for key := range overviewSpans {
			productSet[key] = struct{}{}
		}
		availByKey := map[string][]string{}
		for key, byYear := range archived {
			if codes := filterEarthCARERevisions(key, byYear[yearStr]); len(codes) > 0 {
				availByKey[key] = codes
				productSet[key] = struct{}{}
			}
		}
		pendingByKey := filterPendingMAAPByYear(pendingAll, catalog, yearPrefix)
		for key := range pendingByKey {
			productSet[key] = struct{}{}
		}
		onlySet := map[string]bool{}
		for _, key := range q.only {
			onlySet[key] = true
		}
		clear(f.pendingWarm)
		var missing []warmJob
		for _, key := range slices.Sorted(maps.Keys(productSet)) {
			if !strings.HasPrefix(key, "earthcare:") {
				put(&calendarPanel{Product: key, Spans: overviewSpans[key], Capacity: readCap(key)})
				continue
			}
			availRevs := availByKey[key]
			rev := q.revs[key]
			if rev == "" && len(availRevs) > 0 {
				rev = strings.Join(availRevs, ",")
			}
			// Scoped-out EarthCARE products stay lightweight even if sharing pending MAAP inventory by DataType.
			if len(onlySet) > 0 && !onlySet[key] && q.revs[key] == "" {
				p := &calendarPanel{
					Product:     key,
					Spans:       overviewSpans[key],
					PendingMAAP: clonePendingMAAP(pendingByKey[key]),
					Capacity:    readCap(key),
				}
				if len(availRevs) > 0 {
					revs := slices.Clone(availRevs)
					p.Revisions = &revs
				}
				put(p)
				continue
			}
			curStamp := earthcareStamp(stamps, key)
			panelKey := earthcarePanelKey{product: key, year: q.year, rev: rev}
			// Non-revision EarthCARE products use fast s.store.Year directly and share s.ecPanels.
			if len(availRevs) == 0 && rev == "" {
				if !reconcile && prev.panels[key] != nil && prev.panels[key].detailed && earthcareStamp(f.stamps, key) == curStamp {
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
				if !reconcile {
					if entry, ok := s.ecPanels.get(panelKey); ok && entry.stamp == curStamp && entry.days != nil {
						put(buildEarthCAREDetailPanel(key, entry.days, nil, pendingByKey[key], readCap(key)))
						continue
					}
				}
				days, err := s.readEarthCAREDays(ctx, key, q.year, "")
				if err != nil {
					return nil, false, err
				}
				s.ecPanels.put(panelKey, curStamp, s.ecPanels.nextGen(), days)
				put(buildEarthCAREDetailPanel(key, days, nil, pendingByKey[key], readCap(key)))
				continue
			}
			if !reconcile && prev.panels[key] != nil && prev.panels[key].detailed && earthcareStamp(f.stamps, key) == curStamp {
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
			if !reconcile {
				if entry, ok := s.ecPanels.get(panelKey); ok && entry.stamp == curStamp && entry.days != nil {
					put(buildEarthCAREDetailPanel(key, entry.days, availRevs, pendingByKey[key], readCap(key)))
					continue
				}
			}
			missing = append(missing, warmJob{
				key:       key,
				stamp:     curStamp,
				rev:       rev,
				availRevs: availRevs,
				pending:   pendingByKey[key],
				explicit:  q.revs[key] != "",
			})
		}
		if len(missing) > 0 {
			slices.SortStableFunc(missing, func(a, b warmJob) int {
				if a.explicit == b.explicit {
					return 0
				}
				if a.explicit {
					return -1
				}
				return 1
			})
			hasUnwarmedPlaceholder := false
			allExplicit := true
			for _, job := range missing {
				if !job.explicit {
					allExplicit = false
				}
				old := prev.panels[job.key]
				entry, ok := s.ecPanels.get(earthcarePanelKey{product: job.key, year: q.year, rev: job.rev})
				if (old == nil || !old.detailed) && (!ok || entry.days == nil) {
					hasUnwarmedPlaceholder = true
				}
			}
			f.warmMu.Lock()
			var done chan struct{}
			var batchGen uint64
			if !f.warmActive {
				f.warmActive = true
				batchGen = s.ecPanels.nextGen()
				done = make(chan struct{})
				f.warmDone = done
				jobs := slices.Clone(missing)
				year := q.year
				go func() {
					defer func() {
						f.warmMu.Lock()
						f.warmActive = false
						f.warmMu.Unlock()
						close(done)
					}()
					wctx, wcancel := context.WithTimeout(context.Background(), 60*time.Second)
					defer wcancel()
					sem := make(chan struct{}, 4)
					var wg sync.WaitGroup
					for _, job := range jobs {
						wg.Add(1)
						go func(job warmJob) {
							defer wg.Done()
							select {
							case sem <- struct{}{}:
							case <-wctx.Done():
								return
							}
							defer func() { <-sem }()
							days, err := s.readEarthCAREDays(wctx, job.key, year, job.rev)
							if err != nil {
								return
							}
							s.ecPanels.put(earthcarePanelKey{product: job.key, year: year, rev: job.rev}, job.stamp, batchGen, days)
						}(job)
					}
					wg.Wait()
				}()
			} else {
				done = f.warmDone
				batchGen = s.ecPanels.nextGen()
			}
			f.warmMu.Unlock()

			if hasUnwarmedPlaceholder || force {
				waitDur := 600 * time.Millisecond
				if allExplicit || (len(missing) <= 2 && len(q.revs) > 0) {
					waitDur = 3500 * time.Millisecond
				}
				timer := time.NewTimer(waitDur)
				select {
				case <-done:
					timer.Stop()
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return nil, false, ctx.Err()
				}
			}

			for _, job := range missing {
				entry, ok := s.ecPanels.get(earthcarePanelKey{product: job.key, year: q.year, rev: job.rev})
				if ok && entry.stamp == job.stamp && entry.gen >= batchGen && entry.days != nil {
					put(buildEarthCAREDetailPanel(job.key, entry.days, job.availRevs, job.pending, readCap(job.key)))
					continue
				}
				if f.pendingWarm == nil {
					f.pendingWarm = map[string]pendingWarmTarget{}
				}
				f.pendingWarm[job.key] = pendingWarmTarget{rev: job.rev, gen: batchGen}
				deferred = true
				if ok && entry.days != nil {
					put(buildEarthCAREDetailPanel(job.key, entry.days, job.availRevs, job.pending, readCap(job.key)))
					continue
				}
				if old := prev.panels[job.key]; old != nil && old.detailed {
					capVal := readCap(job.key)
					if capacityEqual(old.Capacity, capVal) {
						v.panels[job.key] = old
					} else {
						copied := *old
						copied.Capacity = capVal
						v.panels[job.key] = &copied
					}
					continue
				}
				var spans [][3]int
				if !job.explicit {
					spans = overviewSpans[job.key]
				}
				placeholder := &calendarPanel{
					Product:     job.key,
					Spans:       spans,
					Pending:     1,
					PendingMAAP: clonePendingMAAP(job.pending),
					Capacity:    readCap(job.key),
					detailed:    false,
				}
				if len(job.availRevs) > 0 {
					revs := slices.Clone(job.availRevs)
					placeholder.Revisions = &revs
				}
				put(placeholder)
			}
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
				isEC := strings.HasPrefix(key, "earthcare:")
				rev := q.baseline
				if rev == "" {
					rev = q.version
				}
				if isEC && !force {
					if entry, ok := s.ecPanels.get(earthcarePanelKey{product: key, year: q.year, rev: rev}); ok && entry.stamp == curStamp && entry.days != nil {
						p.Days = entry.days
						put(p)
						continue
					}
				}
				if isEC {
					days, err := s.readEarthCAREDays(ctx, key, q.year, rev)
					if err != nil {
						return nil, false, err
					}
					s.ecPanels.put(earthcarePanelKey{product: key, year: q.year, rev: rev}, curStamp, s.ecPanels.nextGen(), days)
					p.Days = days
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

func (s *Server) calendarChanges(ctx context.Context, q calendarQuery, f *calendarFeed, cursor string, force, immediateResume bool, minCheck time.Duration) (*calendarView, *calendarView, bool, bool, error) {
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
	if immediateResume && !force && old != nil && latest.id != "" {
		return latest, old, f.deferred, time.Since(f.checked) >= minCheck, nil
	}
	if force {
		f.reconciled = time.Time{}
	}
	if force || latest.id == "" || time.Since(f.checked) >= minCheck {
		next, deferred, err := s.readCalendar(ctx, q, f, latest, force)
		if err != nil {
			return nil, nil, false, false, err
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
	return latest, old, f.deferred, false, nil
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
	rawOnly := params["only"]
	if len(rawOnly) > 0 {
		if !q.detail || len(rawOnly) > 32 {
			writeError(w, http.StatusBadRequest, errors.New("invalid calendar product filter"))
			return
		}
		seenOnly := map[string]bool{}
		for _, raw := range rawOnly {
			key := strings.TrimSpace(raw)
			if !strings.HasPrefix(key, "earthcare:") {
				writeError(w, http.StatusBadRequest, errors.New("invalid calendar product filter"))
				return
			}
			if source, _, err := s.store.ProductSource(r.Context(), key); err != nil || source != "earthcare" {
				writeError(w, http.StatusBadRequest, errors.New("invalid calendar product filter"))
				return
			}
			if !seenOnly[key] {
				seenOnly[key] = true
				q.only = append(q.only, key)
			}
		}
		slices.Sort(q.only)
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
			minCheck = 1 * time.Second
		}
		v, old, deferred, recheckSoon, err := s.calendarChanges(r.Context(), q, f, cursor, force && first, first, minCheck)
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
		if recheckSoon {
			sleep = 100 * time.Millisecond
		} else if warming {
			sleep = 1500 * time.Millisecond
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

package httpapi

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/authstore"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

func readCalendarEvent(t *testing.T, serverURL, query, cursor, header, bearer string) (string, calendarPatch) {
	t.Helper()
	client := http.Client{Timeout: 4 * time.Second}
	u := serverURL + "/api/calendar/stream?" + query
	if cursor != "" {
		u += "&cursor=" + url.QueryEscape(cursor)
	}
	req, _ := http.NewRequest("GET", u, nil)
	if header != "" {
		req.Header.Set("Last-Event-ID", header)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("calendar stream status %d for %s", res.StatusCode, u)
	}
	scan := bufio.NewScanner(res.Body)
	var eventName, id string
	var p calendarPatch
	for scan.Scan() {
		line := scan.Text()
		if strings.HasPrefix(line, "event: ") {
			eventName = line[7:]
		}
		if strings.HasPrefix(line, "id: ") {
			id = line[4:]
		}
		if strings.HasPrefix(line, "data: ") && eventName == "calendar" {
			if id == "" || json.Unmarshal([]byte(line[6:]), &p) != nil {
				t.Fatal(line)
			}
			return id, p
		}
	}
	t.Fatalf("no calendar event %d %v", res.StatusCode, scan.Err())
	return "", p
}

func TestCalendarStreamResume(t *testing.T) {
	db, err := state.Open(filepath.Join(t.TempDir(), "calendar.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	key := "goes18:GLM-L2-LCFA"
	if err := db.UpsertProducts(t.Context(), "goes18", []model.Product{{ProductKey: key, SourceID: "goes18"}}); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(New(provider.NewRegistry(), db))
	defer server.Close()

	scope := "year=2025&sources=goes18"
	first, p := readCalendarEvent(t, server.URL, scope, "", "", "")
	if first == "" || !p.Reset || len(p.Panels) != 0 {
		t.Fatal(p)
	}
	if err := db.SaveOfficialBatch(t.Context(), state.WorkBatch{Product: key, Days: []string{"2025-02-01"}}, nil); err != nil {
		t.Fatal(err)
	}
	second, p := readCalendarEvent(t, server.URL, scope+"&refresh=1", "", "", "")
	if second == first || !p.Reset || len(p.Panels) != 1 {
		t.Fatal(p)
	}
	_, p = readCalendarEvent(t, server.URL, scope, "expired", first, "")
	if p.Reset || len(p.Panels) != 1 || p.Panels[0].Product != key {
		t.Fatal(p)
	}
	_, p = readCalendarEvent(t, server.URL, scope, second, "", "")
	if p.Reset || len(p.Panels) != 0 {
		t.Fatal(p)
	}
	_, p = readCalendarEvent(t, server.URL, "year=2025&product="+url.QueryEscape(key), second, "", "")
	if !p.Reset || len(p.Panels) != 1 || len(p.Panels[0].Days) != 1 {
		t.Fatal(p)
	}
}

func TestCalendarDayDelta(t *testing.T) {
	old := &calendarView{panels: map[string]*calendarPanel{"a": {detailed: true, Days: map[string]json.RawMessage{"one": {1}, "two": {2}, "gone": {3}}}, "b": {}}}
	next := &calendarView{panels: map[string]*calendarPanel{"a": {detailed: true, Days: map[string]json.RawMessage{"one": {1}, "two": {4}}}}}
	p := next.diff(old)
	if p.Reset || len(p.Panels) != 1 || len(p.Panels[0].Days) != 1 || p.Panels[0].Days["two"][0] != 4 || p.Panels[0].Removed[0] != "gone" || p.Removed[0] != "b" {
		t.Fatal(p)
	}

	// Clearing Revisions and PendingMAAP emits empty values rather than omitting them.
	revs := []string{"BC"}
	pending := map[string]map[string]int{"2025-01-01": {"BC": 1}}
	oldEC := &calendarView{panels: map[string]*calendarPanel{"ec": {Product: "ec", detailed: true, Revisions: &revs, PendingMAAP: &pending}}}
	nextEC := &calendarView{panels: map[string]*calendarPanel{"ec": {Product: "ec", detailed: true}}}
	pEC := nextEC.diff(oldEC)
	if pEC.Reset || len(pEC.Panels) != 1 || pEC.Panels[0].Revisions == nil || len(*pEC.Panels[0].Revisions) != 0 || pEC.Panels[0].PendingMAAP == nil || len(*pEC.Panels[0].PendingMAAP) != 0 {
		t.Fatalf("expected explicit clear for revisions/pending_maap, got %+v", pEC.Panels)
	}

	// Upgrading from placeholder (detailed:false, Pending:1, Spans) to ready detailed panel emits full days payload.
	oldPlaceholder := &calendarView{panels: map[string]*calendarPanel{
		"ec": {Product: "ec", detailed: false, Pending: 1, Spans: [][3]int{{0, 1, 1}}, Revisions: &revs},
	}}
	readyDetailed := &calendarView{panels: map[string]*calendarPanel{
		"ec": {Product: "ec", detailed: true, Days: map[string]json.RawMessage{"2025-01-01": json.RawMessage(`{"day":"2025-01-01","status":"complete"}`)}, Revisions: &revs},
	}}
	pUpgrade := readyDetailed.diff(oldPlaceholder)
	if pUpgrade.Reset || len(pUpgrade.Panels) != 1 || pUpgrade.Panels[0].Pending != 0 || len(pUpgrade.Panels[0].Spans) != 0 || len(pUpgrade.Panels[0].Days) != 1 {
		t.Fatalf("expected full detailed panel on placeholder upgrade, got %+v", pUpgrade.Panels)
	}
}

func TestCalendarStreamCapacityOnlyDelta(t *testing.T) {
	db, err := state.Open(filepath.Join(t.TempDir(), "calendar.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	key := "goes18:GLM-L2-LCFA"
	if err := db.UpsertProducts(t.Context(), "goes18", []model.Product{{ProductKey: key, SourceID: "goes18"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveOfficialBatch(t.Context(), state.WorkBatch{Product: key, Days: []string{"2025-02-01"}}, []model.Granule{
		{ID: "g1", Start: time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC), Assets: []model.Asset{{Name: "a.nc", Size: 4096}}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReplaceLocalFiles(t.Context(), []state.LocalFile{{
		Path: filepath.Join(t.TempDir(), "a.nc"), Filename: "a.nc", Size: 4096, State: "ok",
	}}, "cap-1"); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(New(provider.NewRegistry(), db))
	defer server.Close()

	// Overview stream
	overviewScope := "year=2025&sources=goes18"
	c1, p1 := readCalendarEvent(t, server.URL, overviewScope, "", "", "")
	if !p1.Reset || len(p1.Panels) != 1 || p1.Panels[0].Capacity == nil || !p1.Panels[0].Capacity.ArchivePending {
		t.Fatalf("unexpected initial overview capacity: %+v", p1)
	}
	if _, err := db.RefreshCalendarArchiveCapacity(t.Context()); err != nil {
		t.Fatal(err)
	}
	c2, p2 := readCalendarEvent(t, server.URL, overviewScope+"&refresh=1", "", "", "")
	if c2 == c1 || !p2.Reset || len(p2.Panels) != 1 {
		t.Fatalf("expected updated capacity snapshot: %+v", p2)
	}
	_, p2 = readCalendarEvent(t, server.URL, overviewScope, c1, "", "")
	if p2.Reset || len(p2.Panels) != 1 || p2.Panels[0].Spans != nil || p2.Panels[0].Capacity == nil || p2.Panels[0].Capacity.ArchivedBytes == nil || *p2.Panels[0].Capacity.ArchivedBytes != 4096 {
		t.Fatalf("expected spans-less capacity-only delta, got %+v", p2)
	}
	_, pUnchanged := readCalendarEvent(t, server.URL, overviewScope, c2, "", "")
	if pUnchanged.Reset || len(pUnchanged.Panels) != 0 {
		t.Fatalf("expected empty delta on unchanged cursor, got %+v", pUnchanged)
	}

	// Single-product stream
	prodScope := "year=2025&product=" + url.QueryEscape(key)
	pc1, pp1 := readCalendarEvent(t, server.URL, prodScope, "", "", "")
	if !pp1.Reset || len(pp1.Panels) != 1 || pp1.Panels[0].Capacity == nil || pp1.Panels[0].Capacity.ArchivedBytes == nil || *pp1.Panels[0].Capacity.ArchivedBytes != 4096 {
		t.Fatalf("unexpected product initial capacity: %+v", pp1)
	}
	_, ppUnchanged := readCalendarEvent(t, server.URL, prodScope, pc1, "", "")
	if ppUnchanged.Reset || len(ppUnchanged.Panels) != 0 {
		t.Fatalf("expected empty product delta, got %+v", ppUnchanged)
	}
}

func TestCalendarStreamEarthCAREDetailAndRevisionOverride(t *testing.T) {
	db, err := state.Open(filepath.Join(t.TempDir(), "calendar.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const ecKey = "earthcare:EarthCAREL2Validated_MAAP:AC__TC__2B"
	if err := db.UpsertProducts(t.Context(), "earthcare", []model.Product{{ProductKey: ecKey, SourceID: "earthcare", DataType: "AC__TC__2B"}}); err != nil {
		t.Fatal(err)
	}
	day1 := time.Date(2025, 3, 1, 10, 0, 0, 0, time.UTC)
	day2 := time.Date(2025, 3, 2, 10, 0, 0, 0, time.UTC)
	g1 := model.Granule{ID: "earthcare:ECA_EXBC_AC__TC__2B_20250301T100000Z_00001A", Start: day1, Assets: []model.Asset{{Name: "bc.h5", Size: 100}}}
	g2 := model.Granule{ID: "earthcare:ECA_EXBD_AC__TC__2B_20250302T100000Z_00002A", Start: day2, Assets: []model.Asset{{Name: "bd.h5", Size: 200}}}
	if err := db.SaveOfficialBatch(t.Context(), state.WorkBatch{Product: ecKey, Days: []string{"2025-03-01", "2025-03-02"}}, []model.Granule{g1, g2}); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordVerifiedArchiveFile(t.Context(), "/archive/EarthCARE/MAAP/L2B/AC__TC__2B/BC/2025/03/01/bc.h5", 100, 1, "aa", "earthcare", ecKey, g1.ID, "bc.h5"); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordVerifiedArchiveFile(t.Context(), "/archive/EarthCARE/MAAP/L2B/AC__TC__2B/BD/2025/03/02/bd.h5", 200, 2, "bb", "earthcare", ecKey, g2.ID, "bd.h5"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReplaceLocalFiles(t.Context(), []state.LocalFile{
		{Path: "/archive/EarthCARE/MAAP/L2B/AC__TC__2B/BC/2025/03/01/bc.h5", Filename: "bc.h5", Size: 100, MtimeNS: 1, State: "ok"},
		{Path: "/archive/EarthCARE/MAAP/L2B/AC__TC__2B/BD/2025/03/02/bd.h5", Filename: "bd.h5", Size: 200, MtimeNS: 2, State: "ok"},
	}, "ec-1"); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(New(provider.NewRegistry(), db))
	defer server.Close()

	scope := "year=2025&sources=earthcare&detail=1"
	c1, p1 := readCalendarEvent(t, server.URL, scope, "", "", "")
	if !p1.Reset || len(p1.Panels) != 1 || p1.Panels[0].Product != ecKey || p1.Panels[0].Revisions == nil || strings.Join(*p1.Panels[0].Revisions, ",") != "BD,BC" {
		t.Fatalf("unexpected earthcare detail snapshot: %+v", p1.Panels[0])
	}
	if len(p1.Panels[0].Days) != 2 {
		t.Fatalf("expected 2 days in union revision, got %d", len(p1.Panels[0].Days))
	}

	// Unchanged resume returns empty patch.
	_, pSame := readCalendarEvent(t, server.URL, scope, c1, "", "")
	if pSame.Reset || len(pSame.Panels) != 0 {
		t.Fatalf("expected empty patch on unchanged earthcare resume: %+v", pSame)
	}

	// Revision override scopes calendar to BC only while keeping full available Revisions.
	overrideScope := scope + "&rev=" + url.QueryEscape(ecKey+"=BC")
	_, pRev := readCalendarEvent(t, server.URL, overrideScope, "", "", "")
	if !pRev.Reset || len(pRev.Panels) != 1 || pRev.Panels[0].Revisions == nil || strings.Join(*pRev.Panels[0].Revisions, ",") != "BD,BC" {
		t.Fatalf("unexpected revision override panel: %+v", pRev.Panels)
	}
	var day2Row state.YearDay
	if err := json.Unmarshal(pRev.Panels[0].Days["2025-03-02"], &day2Row); err != nil || day2Row.Status != "no_revision" {
		t.Fatalf("expected day2 to be no_revision for BC override, got %+v err=%v", day2Row, err)
	}

	// Update one day and verify incremental single-day delta.
	if err := db.SaveOfficialBatch(t.Context(), state.WorkBatch{Product: ecKey, Days: []string{"2025-03-01"}}, []model.Granule{
		{ID: g1.ID, Start: day1, Assets: []model.Asset{{Name: "bc.h5", Size: 100}, {Name: "bc2.h5", Size: 150}}},
	}); err != nil {
		t.Fatal(err)
	}
	_, _ = readCalendarEvent(t, server.URL, scope+"&refresh=1", "", "", "")
	_, pDelta := readCalendarEvent(t, server.URL, scope, c1, "", "")
	if pDelta.Reset || len(pDelta.Panels) != 1 || len(pDelta.Panels[0].Days) != 1 || len(pDelta.Panels[0].Days["2025-03-01"]) == 0 {
		t.Fatalf("expected single-day earthcare delta, got %+v", pDelta)
	}

	// Scoping with only= keeps unscoped revision (even with pending MAAP inventory) and non-revision EarthCARE products overview-only.
	const otherKey = "earthcare:EarthCAREL2Products_MAAP:AC__TC__2B"
	const gportalKey = "earthcare:GPortal:AC__TC__2B"
	if err := db.UpsertProducts(t.Context(), "earthcare", []model.Product{
		{ProductKey: ecKey, SourceID: "earthcare", DataType: "AC__TC__2B"},
		{ProductKey: otherKey, SourceID: "earthcare", DataType: "AC__TC__2B"},
		{ProductKey: gportalKey, SourceID: "earthcare", DataType: "AC__TC__2B"},
	}); err != nil {
		t.Fatal(err)
	}
	gOther := model.Granule{ID: "earthcare:ECA_EXBA_AC__TC__2B_20250303T100000Z_00003A", Start: time.Date(2025, 3, 3, 10, 0, 0, 0, time.UTC), Assets: []model.Asset{{Name: "ba.h5", Size: 300}}}
	if err := db.SaveOfficialBatch(t.Context(), state.WorkBatch{Product: otherKey, Days: []string{"2025-03-03"}}, []model.Granule{gOther}); err != nil {
		t.Fatal(err)
	}
	gPortal := model.Granule{ID: "earthcare:gportal:AC__TC__2B_20250304T100000Z_vBa", Start: time.Date(2025, 3, 4, 10, 0, 0, 0, time.UTC), Assets: []model.Asset{{Name: "gp.h5", Size: 400}}}
	if err := db.SaveOfficialBatch(t.Context(), state.WorkBatch{Product: gportalKey, Days: []string{"2025-03-04"}}, []model.Granule{gPortal}); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordVerifiedArchiveFile(t.Context(), "/archive/EarthCARE/MAAP/L2B/AC__TC__2B/BA/2025/03/03/ba.h5", 300, 3, "cc", "earthcare", otherKey, gOther.ID, "ba.h5"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReplaceLocalFiles(t.Context(), []state.LocalFile{
		{Path: "/archive/EarthCARE/MAAP/L2B/AC__TC__2B/BC/2025/03/01/bc.h5", Filename: "bc.h5", Size: 100, MtimeNS: 1, State: "ok"},
		{Path: "/archive/EarthCARE/MAAP/L2B/AC__TC__2B/BD/2025/03/02/bd.h5", Filename: "bd.h5", Size: 200, MtimeNS: 2, State: "ok"},
		{Path: "/archive/EarthCARE/MAAP/L2B/AC__TC__2B/BA/2025/03/03/ba.h5", Filename: "ba.h5", Size: 300, MtimeNS: 3, State: "ok"},
		{Path: "/archive/EarthCARE/MAAP/L2B/AC__TC__2B/BA/2025/03/05/ECA_EXBA_AC__TC__2B_20250305T100000Z_00005A/ECA_EXBA_AC__TC__2B_20250305T100000Z_00005A.h5", Filename: "ECA_EXBA_AC__TC__2B_20250305T100000Z_00005A.h5", Size: 500, MtimeNS: 5, State: "unverified"},
	}, "ec-2"); err != nil {
		t.Fatal(err)
	}
	scoped := scope + "&only=" + url.QueryEscape(ecKey)
	_, pScoped := readCalendarEvent(t, server.URL, scoped, "", "", "")
	if !pScoped.Reset || len(pScoped.Panels) != 3 {
		t.Fatalf("expected 3 panels in scoped earthcare detail, got %+v", pScoped.Panels)
	}
	for _, panel := range pScoped.Panels {
		if panel.Product == ecKey && len(panel.Days) == 0 {
			t.Fatalf("expected detailed days for scoped product %s, got %+v", ecKey, panel)
		}
		if (panel.Product == otherKey || panel.Product == gportalKey) && (len(panel.Days) != 0 || panel.Pending != 0) {
			t.Fatalf("expected overview-only non-pending panel for unscoped product %s, got %+v", panel.Product, panel)
		}
	}
	// Without only=, non-revision G-Portal product returns detailed days.
	_, pAll := readCalendarEvent(t, server.URL, scope+"&refresh=1", "", "", "")
	foundGPortalDetailed := false
	for _, panel := range pAll.Panels {
		if panel.Product == gportalKey && len(panel.Days) > 0 {
			foundGPortalDetailed = true
		}
	}
	if !foundGPortalDetailed {
		t.Fatalf("expected detailed days for %s when only= is omitted, got %+v", gportalKey, pAll.Panels)
	}

	// Cursor resume returns immediately even when f.checked is stale.
	srv := &Server{registry: provider.NewRegistry(), store: db}
	feed := &calendarFeed{
		subscribers: 1,
		checked:     time.Now().Add(-time.Minute),
		reconciled:  time.Now(),
		stamps:      map[string]string{},
		history: []*calendarView{{
			id:     "snap-1",
			panels: map[string]*calendarPanel{ecKey: {Product: ecKey, detailed: true, Days: map[string]json.RawMessage{"2025-03-01": json.RawMessage(`{"day":"2025-03-01","status":"complete"}`)}}},
		}},
	}
	latest, old, _, recheckSoon, err := srv.calendarChanges(t.Context(), calendarQuery{sources: []string{"earthcare"}, year: 2025, detail: true}, feed, "snap-1", false, true, time.Second)
	if err != nil || latest.id != "snap-1" || old == nil || old.id != "snap-1" || !recheckSoon {
		t.Fatalf("expected instant cursor resume with recheckSoon=true, got latest=%+v old=%+v recheck=%v err=%v", latest, old, recheckSoon, err)
	}

	// Server-wide ecPanels cache is shared across all-products detail, baseline rev= switch, and single-product streams.
	stamps, err := db.CalendarOverviewRevisions(t.Context(), []string{"earthcare"}, 2025)
	if err != nil {
		t.Fatal(err)
	}
	allFeed := &calendarFeed{subscribers: 1}
	vAll, _, err := srv.readCalendar(t.Context(), calendarQuery{sources: []string{"earthcare"}, only: []string{ecKey}, year: 2025, detail: true}, allFeed, &calendarView{}, false)
	if err != nil || len(vAll.panels[ecKey].Days) != 2 {
		t.Fatalf("expected all-products ecKey populated in ecPanels, got err=%v panel=%+v", err, vAll.panels[ecKey])
	}
	if _, ok := srv.ecPanels.get(earthcarePanelKey{product: ecKey, year: 2025, rev: "BD,BC"}); !ok {
		t.Fatal("expected (ecKey, 2025, BD,BC) stored in server ecPanels cache")
	}
	// Switching to BC populates (ecKey, 2025, BC) and shares it with single-product stream.
	bcFeed := &calendarFeed{subscribers: 1}
	vBC, _, err := srv.readCalendar(t.Context(), calendarQuery{sources: []string{"earthcare"}, only: []string{ecKey}, revs: map[string]string{ecKey: "BC"}, year: 2025, detail: true}, bcFeed, &calendarView{}, false)
	if err != nil || len(vBC.panels[ecKey].Days) != 2 {
		t.Fatalf("expected BC baseline override days, got err=%v panel=%+v", err, vBC.panels[ecKey])
	}
	var bcDay2 state.YearDay
	if err := json.Unmarshal(vBC.panels[ecKey].Days["2025-03-02"], &bcDay2); err != nil || bcDay2.Status != "no_revision" {
		t.Fatalf("expected day2 no_revision for BC, got %+v err=%v", bcDay2, err)
	}
	if _, ok := srv.ecPanels.get(earthcarePanelKey{product: ecKey, year: 2025, rev: "BC"}); !ok {
		t.Fatal("expected (ecKey, 2025, BC) stored in server ecPanels cache")
	}
	singleFeed := &calendarFeed{subscribers: 1}
	vSingle, _, err := srv.readCalendar(t.Context(), calendarQuery{products: []string{ecKey}, baseline: "BC", year: 2025}, singleFeed, &calendarView{}, false)
	if err != nil || len(vSingle.panels[ecKey].Days) != 2 {
		t.Fatalf("expected single-product BC stream to hit ecPanels, got err=%v panel=%+v", err, vSingle.panels[ecKey])
	}

	// Placeholder is immediately promoted from server ecPanels for the exact same (key, year, rev) even if its stamp is slightly older.
	revsSlice := []string{"BD", "BC"}
	srv.ecPanels.put(earthcarePanelKey{product: ecKey, year: 2025, rev: "BC"}, "older-stamp", 1, map[string]json.RawMessage{
		"2025-03-01": json.RawMessage(`{"day":"2025-03-01","status":"complete"}`),
	})
	warmFeed := &calendarFeed{
		subscribers: 1,
		checked:     time.Now(),
		reconciled:  time.Now(),
		stamps:      stamps,
		warmActive:  true,
		pendingWarm: map[string]pendingWarmTarget{ecKey: {rev: "BC", gen: 999}},
	}
	prevPlaceholder := &calendarView{
		id:     "ph-1",
		panels: map[string]*calendarPanel{ecKey: {Product: ecKey, detailed: false, Pending: 1, Revisions: &revsSlice, Spans: [][3]int{{59, 60, 1}}}},
	}
	promoted, deferred, err := srv.readCalendar(t.Context(), calendarQuery{sources: []string{"earthcare"}, revs: map[string]string{ecKey: "BC"}, year: 2025, detail: true}, warmFeed, prevPlaceholder, false)
	if err != nil {
		t.Fatal(err)
	}
	gotEC := promoted.panels[ecKey]
	if gotEC == nil || !gotEC.detailed || gotEC.Pending != 0 || len(gotEC.Days) != 1 || !deferred {
		t.Fatalf("expected placeholder promoted immediately from older ecPanels entry while staying deferred, got panel=%+v deferred=%v", gotEC, deferred)
	}
}

func TestCalendarStreamBandsAndValidationAndAuth(t *testing.T) {
	db, err := state.Open(filepath.Join(t.TempDir(), "calendar.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	auth, err := authstore.Open(filepath.Join(t.TempDir(), "auth.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer auth.Close()
	user, err := auth.CreateUser(t.Context(), "bob", "strong-password-123", "user")
	if err != nil {
		t.Fatal(err)
	}
	_, apiKey, err := auth.CreateAPIKey(t.Context(), user.ID, "cli")
	if err != nil {
		t.Fatal(err)
	}

	const key = "goes18:ABI-L1b-RadC"
	if err := db.UpsertProducts(t.Context(), "goes18", []model.Product{{ProductKey: key, SourceID: "goes18", DataType: "ABI-L1b-RadC", Cadence: "5m"}}); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := db.SaveOfficialBatch(t.Context(), state.WorkBatch{Product: key, Days: []string{"2025-01-01"}}, []model.Granule{
		{ID: "g1", Start: day, Assets: []model.Asset{{Name: "OR_ABI-L1b-RadC-M6C02_G18_s20250010000000_e20250010002370_c20250010002400.nc", Size: 10}}},
	}); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(NewWithAuth(provider.NewRegistry(), db, nil, auth, time.Hour))
	defer server.Close()

	// Unauthenticated rejected with 401.
	res, err := http.Get(server.URL + "/api/calendar/stream?year=2025&sources=goes18")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", res.StatusCode)
	}

	// Validation rejections with valid CLI key.
	for _, bad := range []string{
		"year=2025&sources=goes18&product=" + url.QueryEscape(key),
		"year=2025&sources=earthcare&detail=1&rev=invalid",
		"year=2025&sources=earthcare&detail=1&rev=goes18:ABI-L1b-RadC=BC",
		"year=2025&sources=goes18&rev=earthcare:X=BC",
		"year=2025&sources=goes18&only=earthcare:X",
		"year=2025&sources=earthcare&detail=1&only=goes18:ABI-L1b-RadC",
		"year=2025&sources=earthcare&detail=1&only=earthcare:missing",
		"year=2025&product=earthcare:X&processing_baseline=BC&processing_version=vCb",
	} {
		req, _ := http.NewRequest("GET", server.URL+"/api/calendar/stream?"+bad, nil)
		req.Header.Set("Authorization", "Bearer "+apiKey)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d", bad, r.StatusCode)
		}
	}

	// Multi-band stream + resume.
	bandScope := "year=2025&product=" + url.QueryEscape(key) + "&bands=1"
	c1, p1 := readCalendarEvent(t, server.URL, bandScope, "", "", apiKey)
	if !p1.Reset || len(p1.Panels) != 1 || !p1.Panels[0].Coverage || len(p1.Panels[0].Bands) == 0 || len(p1.Panels[0].Days) != 1 {
		t.Fatalf("unexpected band snapshot: %+v", p1.Panels)
	}
	_, pUnchanged := readCalendarEvent(t, server.URL, bandScope, c1, "", apiKey)
	if pUnchanged.Reset || len(pUnchanged.Panels) != 0 {
		t.Fatalf("expected empty band delta, got %+v", pUnchanged)
	}
}

package httpapi

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/authstore"
	"github.com/nuist-fy-lab/satellite-data/internal/central"
	"github.com/nuist-fy-lab/satellite-data/internal/downloadcoord"
	"github.com/nuist-fy-lab/satellite-data/internal/downloader"
	"github.com/nuist-fy-lab/satellite-data/internal/downloadfilter"
	"github.com/nuist-fy-lab/satellite-data/internal/era5daily"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/producttime"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/earthcare"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
	webui "github.com/nuist-fy-lab/satellite-data/web"
)

const accessSessionCookie = "satellite_access_session"

var portalScriptSource = regexp.MustCompile(`"/app\.js\?v=[^"]+"`)

type Server struct {
	registry      *provider.Registry
	store         *state.Store
	downloader    *downloader.Client
	auth          *authstore.Store
	sessionTTL    time.Duration
	central       *central.Service
	portalAuth    bool
	availableGate chan struct{}
	yearCapacity  yearCapacityCache
	calendars     calendarCache
	ecMeta        earthcareArchiveMetaCache
	ecPanels      earthcarePanelCache
	inventory     reanalysisInventoryCache
}

func New(registry *provider.Registry, store *state.Store, clients ...*downloader.Client) http.Handler {
	var downloaderClient *downloader.Client
	if len(clients) > 0 {
		downloaderClient = clients[0]
	}
	return newHandler(nil, registry, store, downloaderClient, nil, 0, false)
}

func NewWithAuth(registry *provider.Registry, store *state.Store, downloaderClient *downloader.Client, auth *authstore.Store, sessionTTL time.Duration, services ...*central.Service) http.Handler {
	return newHandler(nil, registry, store, downloaderClient, auth, sessionTTL, true, services...)
}

func NewWithRuntime(ctx context.Context, registry *provider.Registry, store *state.Store, downloaderClient *downloader.Client, auth *authstore.Store, sessionTTL time.Duration, services ...*central.Service) http.Handler {
	return newHandler(ctx, registry, store, downloaderClient, auth, sessionTTL, true, services...)
}

func newHandler(runtime context.Context, registry *provider.Registry, store *state.Store, downloaderClient *downloader.Client, auth *authstore.Store, sessionTTL time.Duration, portalAuth bool, services ...*central.Service) http.Handler {
	s := &Server{registry: registry, store: store, downloader: downloaderClient, auth: auth, sessionTTL: sessionTTL, portalAuth: portalAuth, availableGate: make(chan struct{}, 2)}
	if len(services) > 0 {
		s.central = services[0]
	}
	if runtime != nil && store != nil {
		s.inventory.start(runtime, store)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("POST /login", s.accessLogin)
	mux.HandleFunc("POST /logout", s.accessLogout)
	mux.HandleFunc("POST /api/v1/auth/login", s.accessLogin)
	mux.HandleFunc("POST /api/v1/auth/logout", s.accessLogout)
	mux.HandleFunc("GET /api/v1/auth/session", s.portalSession)
	mux.HandleFunc("GET /api/v1/sources", s.sources)
	mux.HandleFunc("GET /api/v1/catalog", s.catalog)
	mux.HandleFunc("GET /api/v1/search", s.search)
	mux.HandleFunc("GET /api/v1/era5/schema", s.era5Schema)
	mux.HandleFunc("POST /api/v1/era5/requests", s.era5Submit)
	mux.HandleFunc("GET /api/v1/era5/requests/{id}", s.era5Job)
	mux.HandleFunc("GET /api/v1/era5/requests/{id}/result", s.era5Result)
	mux.HandleFunc("GET /api/v1/era5/inventory", s.era5Inventory)
	mux.HandleFunc("GET /api/v1/era5/daily", s.era5DailyInventory)
	mux.HandleFunc("GET /api/v1/era5/activity", s.era5Activity)
	mux.HandleFunc("GET /api/v1/era5/cds-limits", s.era5CDSLimits)
	mux.HandleFunc("PUT /api/v1/era5/cds-limits", s.era5CDSLimits)
	mux.HandleFunc("GET /api/v1/reanalysis/schema", s.reanalysisSchema)
	mux.HandleFunc("GET /api/v1/reanalysis/activity", s.reanalysisActivity)
	mux.HandleFunc("GET /api/v1/reanalysis/inventory", s.reanalysisInventory)
	mux.HandleFunc("POST /api/v1/downloads", s.createDownload)
	mux.HandleFunc("POST /api/v1/download-tasks", s.createDownloadTask)
	mux.HandleFunc("POST /api/v1/download-tasks/estimate", s.estimateDownloadTask)
	mux.HandleFunc("GET /api/v1/download-tasks", s.downloadTasks)
	mux.HandleFunc("GET /api/v1/download-tasks/stream", s.downloadTasksStream)
	mux.HandleFunc("POST /api/v1/downloads/batch", s.createDownloadGroup)
	mux.HandleFunc("GET /api/v1/downloads/batch", s.downloadGroups)
	mux.HandleFunc("GET /api/v1/downloads/batch/{id}", s.downloadGroup)
	mux.HandleFunc("GET /api/v1/downloads", s.downloads)
	mux.HandleFunc("GET /api/v1/downloads/updates", s.downloadUpdates)
	mux.HandleFunc("GET /api/v1/downloads/catalog", s.downloadCatalog)
	mux.HandleFunc("POST /api/v1/downloads/maap-baselines/preview", s.previewMAAP)
	mux.HandleFunc("GET /api/v1/downloads/maap-baselines", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, s.store.MAAPTimeline.Catalog())
	})
	mux.HandleFunc("GET /api/v1/downloads/available-times", s.availableTimes)
	mux.HandleFunc("GET /api/v1/downloads/{id}", s.download)
	mux.HandleFunc("GET /api/v1/downloader/providers", s.downloaderProviders)
	mux.HandleFunc("GET /api/v1/downloader/providers/stream", s.downloaderProviderStream)
	mux.HandleFunc("GET /api/v1/index/stream", s.indexStream)
	mux.HandleFunc("GET /api/v1/archive/index-status", s.archiveIndexStatus)
	mux.HandleFunc("GET /api/v1/monitor/downloads", s.downloadMonitor)
	mux.HandleFunc("GET /api/v1/monitor/downloads/stream", s.downloadMonitorStream)
	mux.HandleFunc("GET /api/v1/monitor/links", s.linkMonitor)
	mux.HandleFunc("GET /api/v1/monitor/links/stream", s.linkMonitorStream)
	mux.HandleFunc("GET /api/v1/me/api-keys", s.listAPIKeys)
	mux.HandleFunc("POST /api/v1/me/api-keys", s.createAPIKey)
	mux.HandleFunc("DELETE /api/v1/me/api-keys/{id}", s.revokeAPIKey)
	mux.HandleFunc("GET "+cliAccessPath, s.cliAccessList)
	mux.HandleFunc("POST "+cliAccessPath, s.cliAccessSave)
	mux.HandleFunc("DELETE "+cliAccessPath, s.cliAccessDelete)
	mux.HandleFunc("POST /api/v1/access/login", s.accessLogin)
	mux.HandleFunc("POST /api/v1/access/logout", s.accessLogout)
	mux.HandleFunc("GET /api/v1/access/session", s.accessSession)
	mux.HandleFunc("GET /api/v1/access/pools", s.accessPools)
	mux.HandleFunc("GET /api/v1/access/download-egress", s.accessDownloadEgress)
	mux.HandleFunc("GET /api/v1/access/download-egress/stream", s.accessDownloadEgressStream)
	mux.HandleFunc("POST /api/v1/access/credentials", s.accessCredential)
	mux.HandleFunc("POST /api/v1/access/credentials/{id}/check", s.checkGEECredential)
	mux.HandleFunc("DELETE /api/v1/access/credentials/{id}", s.deleteAccessCredential)
	mux.HandleFunc("POST /api/v1/access/proxies", s.accessProxy)
	mux.HandleFunc("DELETE /api/v1/access/proxies/{id}", s.deleteAccessProxy)
	mux.HandleFunc("POST /api/v1/access/accounts", s.accessAccount)
	mux.HandleFunc("DELETE /api/v1/access/accounts/{id}", s.deleteAccessAccount)
	mux.HandleFunc("POST /api/v1/access/profiles", s.centralProfile)
	mux.HandleFunc("POST /api/v1/access/central/credentials", s.centralCredential)
	mux.HandleFunc("POST /api/v1/access/central/proxies", s.centralProxy)
	mux.HandleFunc("POST /api/v1/access/central/accounts", s.centralAccount)
	mux.HandleFunc("DELETE /api/v1/access/central/{kind}/{id}", s.centralDelete)
	mux.HandleFunc("GET /api/products", s.products)
	mux.HandleFunc("GET /api/year", s.year)
	mux.HandleFunc("GET /api/year/capacity", s.calendarCapacity)
	mux.HandleFunc("GET /api/calendar/archive", s.archiveCalendar)
	mux.HandleFunc("GET /api/calendar/overview", s.calendarOverview)
	mux.HandleFunc("GET /api/calendar/stream", s.calendarStream)
	mux.HandleFunc("GET /api/day", s.day)
	mux.HandleFunc("GET /api/coverage/year", s.coverageYear)
	mux.HandleFunc("GET /api/coverage/month", s.coverageMonth)
	mux.HandleFunc("GET /api/coverage/day", s.coverageDay)
	mux.HandleFunc("GET /api/coverage/files", s.coverageFiles)
	mux.HandleFunc("POST /api/index", s.indexRange)

	static, err := fs.Sub(webui.Files, "static")
	if err != nil {
		panic(err)
	}
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		if _, err := s.webUser(r); err == nil {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		data, err := fs.ReadFile(static, "login.html")
		if err != nil {
			http.Error(w, "login page unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(data)
	})
	portalRoutes := map[string]string{
		"/calendar":  "calendar-view",
		"/downloads": "downloads-view",
		"/era5":      "era5-view",
		"/catalog":   "catalog-view",
		"/monitor":   "monitor-view",
		"/access":    "access-view",
	}
	basePortalHTML, basePortalErr := fs.ReadFile(static, "index.html")
	portalPages := make(map[string][]byte, len(portalRoutes)+1)
	if basePortalErr == nil {
		if script, err := fs.ReadFile(static, "app.js"); err == nil {
			digest := sha256.Sum256(script)
			basePortalHTML = portalScriptSource.ReplaceAll(basePortalHTML, []byte(fmt.Sprintf(`"/app.js?v=%x"`, digest[:12])))
		}
		portalPages["/"] = renderPortalViewHTML(basePortalHTML, "/calendar", "calendar-view")
		for path, viewID := range portalRoutes {
			portalPages[path] = renderPortalViewHTML(basePortalHTML, path, viewID)
		}
	}
	servePortalView := func(routePath string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			data, ok := portalPages[routePath]
			if !ok {
				http.Error(w, "portal unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(data)
		}
	}
	mux.HandleFunc("GET /{$}", servePortalView("/"))
	mux.HandleFunc("GET /index.html", servePortalView("/"))
	for path := range portalRoutes {
		mux.HandleFunc("GET "+path, servePortalView(path))
	}
	for path, target := range map[string]string{"/sources": "/catalog", "/sync": "/downloads", "/cli": "/access"} {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target, http.StatusPermanentRedirect)
		})
	}
	mux.Handle("GET /", http.FileServerFS(static))
	return withCompression(withHeaders(s.withPortalAuth(mux)))
}

func (s *Server) archiveIndexStatus(w http.ResponseWriter, r *http.Request) {
	if product := strings.TrimSpace(r.URL.Query().Get("product")); product != "" {
		year, err := strconv.Atoi(r.URL.Query().Get("year"))
		if err != nil || year < 1970 || year > 2100 {
			writeError(w, http.StatusBadRequest, errors.New("invalid year"))
			return
		}
		if _, _, err := s.store.ProductSource(r.Context(), product); err != nil {
			writeError(w, http.StatusNotFound, errors.New("unknown product"))
			return
		}
		status, err := s.store.ProductArchiveIndexStatus(r.Context(), product, year)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, status)
		return
	}
	status, err := s.store.ArchiveScanStatus(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

type monitorWindow struct {
	duration time.Duration
	bucket   time.Duration
}

var monitorWindows = map[string]monitorWindow{
	"1h":  {duration: time.Hour, bucket: 15 * time.Second},
	"3h":  {duration: 3 * time.Hour, bucket: 30 * time.Second},
	"6h":  {duration: 6 * time.Hour, bucket: time.Minute},
	"12h": {duration: 12 * time.Hour, bucket: 2 * time.Minute},
	"1d":  {duration: 24 * time.Hour, bucket: 5 * time.Minute},
	"2d":  {duration: 48 * time.Hour, bucket: 10 * time.Minute},
	"1w":  {duration: 7 * 24 * time.Hour, bucket: 30 * time.Minute},
}

func renderPortalViewHTML(raw []byte, routePath, viewID string) []byte {
	if viewID == "" || viewID == "calendar-view" {
		return append([]byte(nil), raw...)
	}
	html := string(raw)
	html = strings.Replace(html, `<html lang="zh-CN" data-view="calendar-view">`, `<html lang="zh-CN" data-view="`+viewID+`">`, 1)
	html = strings.Replace(html, `<main class="calendar-wide">`, `<main>`, 1)
	html = strings.Replace(html, `class="nav-item active" href="/calendar"`, `class="nav-item" href="/calendar"`, 1)
	html = strings.Replace(html, `class="nav-item" href="`+routePath+`"`, `class="nav-item active" href="`+routePath+`"`, 1)
	html = strings.Replace(html, `<section class="view active" id="calendar-view">`, `<section class="view" id="calendar-view">`, 1)
	html = strings.Replace(html, `<section class="view" id="`+viewID+`">`, `<section class="view active" id="`+viewID+`">`, 1)
	return []byte(html)
}

func (s *Server) downloadMonitor(w http.ResponseWriter, r *http.Request) {
	name, window, err := parseMonitorWindow(r.URL.Query().Get("window"), true)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	since, hasSince, err := parseMonitorSince(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	payload, _, _, err := s.buildDownloadMonitorPayload(r.Context(), name, window, since, hasSince, false)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) linkMonitor(w http.ResponseWriter, r *http.Request) {
	windowName, window, err := parseMonitorWindow(r.URL.Query().Get("window"), false)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	since, hasSince, err := parseMonitorSince(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	payload, _, _, err := s.buildLinkMonitorPayload(r.Context(), windowName, window, since, hasSince, false)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) accessLogin(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("access management authentication is not configured"))
		return
	}
	var request struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	isForm := strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded")
	if isForm {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		if err := r.ParseForm(); err != nil {
			writeError(w, http.StatusBadRequest, errors.New("invalid login form"))
			return
		}
		request.Username, request.Password = r.PostFormValue("username"), r.PostFormValue("password")
	} else {
		if err := decodeRequestJSON(w, r, &request); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
	}
	user, err := s.auth.VerifyPassword(r.Context(), request.Username, request.Password)
	if err != nil {
		writeError(w, http.StatusUnauthorized, errors.New("invalid portal credentials"))
		return
	}
	ttl := s.sessionTTL
	if ttl <= 0 {
		ttl = 12 * time.Hour
	}
	token, err := s.auth.CreateSession(r.Context(), user.ID, ttl)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("session unavailable"))
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: accessSessionCookie, Value: token, Path: "/", MaxAge: int(ttl.Seconds()),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
	if isForm {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": user})
}

func (s *Server) accessLogout(w http.ResponseWriter, r *http.Request) {
	if s.auth != nil {
		if cookie, err := r.Cookie(accessSessionCookie); err == nil {
			_ = s.auth.RevokeSession(r.Context(), cookie.Value)
		}
	}
	http.SetCookie(w, &http.Cookie{Name: accessSessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) accessSession(w http.ResponseWriter, r *http.Request) {
	user, err := s.adminUser(r)
	if err != nil {
		s.writeAdminError(w, r)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": user})
}

func (s *Server) accessPools(w http.ResponseWriter, r *http.Request) {
	if _, err := s.adminUser(r); err != nil {
		s.writeAdminError(w, r)
		return
	}
	if s.central == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("central access store unavailable"))
		return
	}
	pools, err := s.central.Store.Pools(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("central access store unavailable"))
		return
	}
	writeJSON(w, http.StatusOK, pools)
}

func (s *Server) accessDownloadEgress(w http.ResponseWriter, r *http.Request) {
	if _, err := s.adminUser(r); err != nil {
		s.writeAdminError(w, r)
		return
	}
	if s.central == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("central access unavailable"))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"routes": s.central.DownloadEgressStatus(),
		"proxy":  s.central.DownloadProxyEgressStatus(),
	})
}

func (s *Server) accessCredential(w http.ResponseWriter, r *http.Request) {
	s.centralCredential(w, r)
}

func (s *Server) deleteAccessCredential(w http.ResponseWriter, r *http.Request) {
	r.SetPathValue("kind", "credentials")
	s.centralDelete(w, r)
}

func (s *Server) accessProxy(w http.ResponseWriter, r *http.Request) {
	s.centralProxy(w, r)
}

func (s *Server) deleteAccessProxy(w http.ResponseWriter, r *http.Request) {
	r.SetPathValue("kind", "proxies")
	s.centralDelete(w, r)
}

func (s *Server) accessAccount(w http.ResponseWriter, r *http.Request) {
	s.centralAccount(w, r)
}

func (s *Server) deleteAccessAccount(w http.ResponseWriter, r *http.Request) {
	r.SetPathValue("kind", "accounts")
	s.centralDelete(w, r)
}

func (s *Server) authorizeAdminMutation(w http.ResponseWriter, r *http.Request) bool {
	if _, err := s.adminUser(r); err != nil {
		s.writeAdminError(w, r)
		return false
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		parsed, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(parsed.Host, r.Host) {
			writeError(w, http.StatusForbidden, errors.New("cross-origin access mutation rejected"))
			return false
		}
	}
	return true
}

func (s *Server) writeAdminError(w http.ResponseWriter, r *http.Request) {
	if _, err := s.webUser(r); err == nil {
		writeError(w, http.StatusForbidden, errors.New("administrator role required"))
		return
	}
	writeError(w, http.StatusUnauthorized, errors.New("portal session required"))
}

func (s *Server) adminUser(r *http.Request) (authstore.User, error) {
	user, err := s.webUser(r)
	if err != nil || user.Role != "admin" {
		return authstore.User{}, errors.New("admin session required")
	}
	return user, nil
}

func (s *Server) webUser(r *http.Request) (authstore.User, error) {
	if s.auth == nil {
		return authstore.User{}, errors.New("auth unavailable")
	}
	cookie, err := r.Cookie(accessSessionCookie)
	if err != nil {
		return authstore.User{}, err
	}
	return s.auth.VerifySession(r.Context(), cookie.Value)
}

func decodeRequestJSON(w http.ResponseWriter, r *http.Request, target any) error {
	defer r.Body.Close()
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return errors.New("invalid request JSON")
	}
	return nil
}

func (s *Server) createDownload(w http.ResponseWriter, r *http.Request) {
	user, ok := s.orderUser(w, r)
	if !ok {
		return
	}
	defer r.Body.Close()
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	var payload struct {
		Source              string                     `json:"source"`
		Collection          string                     `json:"collection"`
		Product             string                     `json:"product"`
		Start               string                     `json:"start"`
		End                 string                     `json:"end"`
		Band                int                        `json:"band"`
		Times               []string                   `json:"times"`
		Scenes              map[string][]string        `json:"scenes"`
		Inputs              map[string]json.RawMessage `json:"inputs"`
		RelatedCollections  bool                       `json:"related_collections"`
		BaselineMode        string                     `json:"baseline_mode"`
		ProcessingBaselines []string                   `json:"processing_baselines"`
		BaselineGapAction   string                     `json:"baseline_gap_action"`
		BaselineRevision    string                     `json:"baseline_revision"`
		ProcessingBaseline  string                     `json:"processing_baseline"`
		ProcessingVersion   string                     `json:"processing_version"`
	}
	if err := decoder.Decode(&payload); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("invalid download request JSON"))
		return
	}
	payload.Source = strings.TrimSpace(payload.Source)
	payload.Collection = strings.TrimSpace(payload.Collection)
	if payload.Product != "" {
		if payload.Collection != "" && payload.Collection != payload.Product {
			writeError(w, http.StatusBadRequest, errors.New("conflicting product and collection"))
			return
		}
		payload.Collection = strings.TrimSpace(payload.Product)
	}
	start, err := parseTime(payload.Start)
	if err != nil {
		writeError(w, http.StatusBadRequest, errors.New("invalid start time; use RFC3339 or YYYY-MM-DD"))
		return
	}
	end, err := parseTime(payload.End)
	if err != nil || !end.After(start) {
		writeError(w, http.StatusBadRequest, errors.New("invalid end time; it must be after start"))
		return
	}
	productSource, _, err := s.store.ProductSource(r.Context(), payload.Collection)
	if err != nil {
		writeError(w, http.StatusNotFound, errors.New("unknown collection"))
		return
	}
	if payload.Source == "" {
		payload.Source = productSource
	}
	if productSource != payload.Source {
		writeError(w, http.StatusBadRequest, errors.New("collection does not belong to source"))
		return
	}
	onDemand := copernicus.SupportsSource(payload.Source)
	if !onDemand && len(payload.Inputs) != 0 {
		writeError(w, http.StatusBadRequest, errors.New("inputs are only supported by on-demand products"))
		return
	}
	providerID, ok := downloadcoord.ProviderForSource(payload.Source)
	if !ok {
		writeError(w, http.StatusBadRequest, errors.New("source does not have a downloader pipeline"))
		return
	}
	if payload.RelatedCollections && earthcare.CollectionFamily(payload.Collection) == "" {
		writeError(w, http.StatusBadRequest, errors.New("related collections unavailable for product"))
		return
	}
	selection, err := s.store.DownloadSelection(payload.Source, payload.Collection, downloadfilter.Selection{
		Band: payload.Band, Times: payload.Times, Scenes: payload.Scenes,
		BaselineMode: payload.BaselineMode, ProcessingBaselines: payload.ProcessingBaselines, BaselineRevision: payload.BaselineRevision, BaselineGapAction: payload.BaselineGapAction,
		RelatedCollections: payload.RelatedCollections, ProcessingBaseline: payload.ProcessingBaseline, ProcessingVersion: payload.ProcessingVersion,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	for day := range selection.Scenes {
		at, _ := time.Parse(time.DateOnly, day) // Normalize has already validated each date.
		if at.Before(start) || !at.Before(end) {
			writeError(w, http.StatusBadRequest, errors.New("scene date lies outside the requested UTC interval"))
			return
		}
	}
	owner := user.ID
	if owner == "" && !s.portalAuth {
		owner = "local"
	}
	task, created, err := s.store.EnqueueDownloadGroup(r.Context(), owner, start, end, []state.GroupProduct{{
		Source: payload.Source, Provider: providerID, Collection: payload.Collection, Selection: selection, Inputs: payload.Inputs,
	}})
	if err != nil {
		if errors.Is(err, state.ErrBaselineChanged) || errors.Is(err, state.ErrBaselineChoice) {
			writeError(w, http.StatusConflict, err)
		} else if onDemand {
			writeReanalysisError(w, err)
		} else {
			writeError(w, http.StatusInternalServerError, err)
		}
		return
	}
	// Keep the official calendar/index pipeline moving in parallel with the
	// download discovery pipeline. This is deliberately not awaited: download
	// discovery has its own provider-isolated workers and must not depend on the
	// calendar indexer finishing first.
	if !onDemand {
		_ = s.store.EnqueueRange(r.Context(), payload.Collection, start, end, 200)
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"download": task.Downloads[0], "task_id": task.ID, "created": created})
}

func (s *Server) downloads(w http.ResponseWriter, r *http.Request) {
	user, ok := s.orderUser(w, r)
	if !ok {
		return
	}
	// The download history UI requests explicit bounded pages; clients using
	// the original unpaged endpoint retain their existing response format.
	if raw := r.URL.Query().Get("page"); raw != "" {
		page, err := strconv.Atoi(raw)
		if err != nil || page < 1 || page > 1000000 {
			writeError(w, http.StatusBadRequest, errors.New("invalid download page"))
			return
		}
		var items []state.DownloadRequest
		var total int
		if user.Role == "admin" {
			items, total, err = s.store.DownloadRequestsPage(r.Context(), page, 50)
		} else {
			items, total, err = s.store.DownloadRequestsOwnedPage(r.Context(), page, 50, user.ID)
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		summaries, _, _ := summarizeDownloads(items)
		writeJSON(w, http.StatusOK, map[string]any{
			"downloads": summaries, "page": page, "page_size": 50,
			"total": total, "pages": (total + 49) / 50,
		})
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	var items []state.DownloadRequest
	var err error
	if user.Role == "admin" {
		items, err = s.store.DownloadRequests(r.Context(), limit)
	} else {
		items, err = s.store.DownloadRequestsOwned(r.Context(), limit, user.ID)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"downloads": items})
}

// Catalog keeps selection metadata in the control plane; the downloader sees
// only concrete assets and never needs to know about satellites or bands.
func (s *Server) downloadCatalog(w http.ResponseWriter, r *http.Request) {
	source := strings.TrimSpace(r.URL.Query().Get("source"))
	if source != "" {
		if _, err := s.registry.Provider(source); err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
	}
	products, err := s.store.Products(r.Context(), source)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	type option struct {
		model.Product
		Bands                   []downloadfilter.Band `json:"bands"`
		OrderMode               string                `json:"order_mode"`
		TimeProfile             producttime.Profile   `json:"time_profile"`
		VersionAlternatives     []collectionVersion   `json:"version_alternatives,omitempty"`
		CollectionFamily        string                `json:"collection_family,omitempty"`
		SharedAssetFamily       string                `json:"shared_asset_family,omitempty"`
		ProcessingBaselines     []string              `json:"processing_baselines,omitempty"`
		ProcessingVersions      []string              `json:"processing_versions,omitempty"`
		AvailableGranules       bool                  `json:"available_granules"`
		AvailableGranulesWindow string                `json:"available_granules_window,omitempty"`
	}
	variants := catalogVersionAlternatives(products)
	families := make(map[string]int)
	for _, product := range products {
		families[earthcare.CollectionFamily(product.ProductKey)]++
	}
	items := make([]option, 0, len(products))
	for _, product := range products {
		product = provider.NormalizeProduct(product)
		item := option{Product: product, Bands: []downloadfilter.Band{}, OrderMode: "archive", TimeProfile: producttime.Resolve(product), VersionAlternatives: variants[product.ProductKey], AvailableGranules: availableGranuleProduct(product.SourceID, product.ProductKey)}
		if product.SourceID == "earthcare" {
			item.ProcessingBaselines = s.store.MAAPDownloadBaselines(product.ProductKey)
			item.ProcessingVersions = s.store.EarthCAREProcessingVersions(product.ProductKey)
		}
		if family := earthcare.CollectionFamily(product.ProductKey); family != "" && families[family] > 1 {
			item.CollectionFamily = family
			// ESA MAAP index and catalogue comparisons matched AC__TC__2B
			// H5 object paths across access collections. Keep it scoped to
			// the verified product; a collection family alone is not proof.
			if family == "EarthCAREL2:AC__TC__2B" {
				item.SharedAssetFamily = family
			}
		}
		if regionalGranuleProduct(product.SourceID, product.ProductKey) {
			item.AvailableGranulesWindow = "10m"
		}
		if copernicus.SupportsSource(product.SourceID) {
			item.OrderMode = "on-demand"
		}
		if profile := downloadfilter.ForProduct(product.SourceID, product.ProductKey); profile != nil {
			item.Bands = profile.Bands
		}
		items = append(items, item)
	}
	if r.URL.Query().Get("stream") == "1" {
		writeNDJSONChunks(w, items, 24)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"products": items})
}

func (s *Server) download(w http.ResponseWriter, r *http.Request) {
	user, ok := s.orderUser(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, errors.New("invalid download id"))
		return
	}
	var item state.DownloadRequest
	if user.Role == "admin" {
		item, err = s.store.DownloadRequest(r.Context(), id)
	} else {
		item, err = s.store.DownloadRequestOwned(r.Context(), id, user.ID)
	}
	if err != nil {
		writeError(w, http.StatusNotFound, errors.New("download request not found"))
		return
	}
	payload := map[string]any{"download": item}
	if copernicus.SupportsSource(item.SourceID) && r.URL.Query().Get("details") == "1" {
		inputs, err := s.store.OnDemandInputs(r.Context(), item.ID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusServiceUnavailable, errors.New("无法读取再分析订单参数"))
			return
		}
		payload["inputs"] = inputs
		if era5daily.Enabled(inputs) {
			summary, err := s.store.ERA5BatchSummary(r.Context(), item)
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, errors.New("无法读取 ERA5 批次汇总"))
				return
			}
			payload["batch_summary"] = summary
			timings, err := s.store.ERA5CDSTimings(r.Context(), item)
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, errors.New("无法读取 ERA5 CDS 批次时间"))
				return
			}
			payload["cds_timings"] = timings
			batches, err := s.store.ERA5OrderBatches(r.Context(), item)
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, errors.New("无法读取 ERA5 批次"))
				return
			}
			parts := make([]map[string]any, 0, len(batches))
			for _, batch := range batches {
				parts = append(parts, map[string]any{
					"batch_id": batch.ID, "start": batch.Start, "end": batch.End, "stage": batch.Stage, "job_id": batch.JobID,
					"variable": batch.Submission.Inputs["variable"], "last_error": batch.LastError,
					"time": batch.Submission.Inputs["time"], "pressure_level": batch.Submission.Inputs["pressure_level"],
				})
			}
			payload["parts"] = parts
		}

		part, err := s.store.OnDemandOrderPart(r.Context(), item)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusServiceUnavailable, errors.New("无法读取再分析当前批次"))
			return
		}
		if err == nil {
			payload["part"] = map[string]any{
				"start": part.Start, "end": part.End, "stage": part.Stage, "job_id": part.JobID,
				"variable": part.Submission.Inputs["variable"],
			}
		}
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) downloaderProviders(w http.ResponseWriter, r *http.Request) {
	if s.downloader == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("satellite downloader is not configured"))
		return
	}
	items, err := s.downloader.Providers(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err)
		return
	}
	for i := range items {
		items[i].AuthRef = ""
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": items})
}

func (s *Server) products(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	sourceID := strings.TrimSpace(query.Get("source"))
	sourceList := strings.TrimSpace(query.Get("sources"))
	if query.Get("bootstrap") == "1" && query.Get("stream") == "1" {
		if sourceID != "" || sourceList != "" {
			writeError(w, http.StatusBadRequest, errors.New("bootstrap uses a family instead of sources"))
			return
		}
		s.calendarCatalog(w, r, query.Get("family"))
		return
	}
	if sourceID != "" && sourceList != "" {
		writeError(w, http.StatusBadRequest, errors.New("source and sources are mutually exclusive"))
		return
	}
	var products []model.Product
	if sourceList == "" {
		items, err := s.store.Products(r.Context(), sourceID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		products = items
	} else {
		sources, err := calendarSourceIDs(sourceList)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		items, err := s.store.ProductsBySources(r.Context(), sources)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		bySource := make(map[string][]model.Product, len(sources))
		for _, item := range items {
			bySource[item.SourceID] = append(bySource[item.SourceID], item)
		}
		for _, source := range sources {
			products = append(products, bySource[source]...)
		}
	}
	for i := range products {
		products[i] = provider.NormalizeProduct(products[i])
	}
	if query.Get("stream") == "1" {
		writeNDJSONChunks(w, products, 24)
		return
	}
	writeJSON(w, http.StatusOK, products)
}

func (s *Server) year(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	product := strings.TrimSpace(r.URL.Query().Get("product"))
	baseline := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("baseline")))
	if baseline == "" {
		baseline = strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("processing_baseline")))
	}
	version := strings.TrimSpace(r.URL.Query().Get("processing_version"))
	year, err := strconv.Atoi(r.URL.Query().Get("year"))
	if err != nil || year < 1970 || year > 2100 {
		writeError(w, http.StatusBadRequest, errors.New("invalid year"))
		return
	}
	source, _, err := s.store.ProductSource(r.Context(), product)
	if err != nil {
		writeError(w, http.StatusNotFound, errors.New("unknown product"))
		return
	}
	var payload state.YearResponse
	if (baseline != "" || version != "") && source == "earthcare" {
		payload, err = s.store.YearForRevision(r.Context(), product, baseline, version, year)
	} else {
		payload, err = s.store.Year(r.Context(), product, year)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if r.URL.Query().Get("enqueue") != "0" {
		s.queueCalendarYear(product, year, len(payload.Days))
	}
	w.Header().Set("Server-Timing", fmt.Sprintf("calendar;dur=%.1f", float64(time.Since(started))/float64(time.Millisecond)))
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) queueCalendarYear(product string, year, represented int) {
	// Calendar reads must not wait for the single SQLite writer. Already
	// represented years do not need enqueue work at all.
	start := time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(1, 0, 0)
	if ceiling := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 1); end.After(ceiling) {
		end = ceiling
	}
	if start.Before(end) && represented < int(end.Sub(start)/(24*time.Hour)) {
		s.store.QueueMissingCalendarYear(product, year)
	}
}

func (s *Server) day(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	product := strings.TrimSpace(r.URL.Query().Get("product"))
	baseline := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("baseline")))
	if baseline == "" {
		baseline = strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("processing_baseline")))
	}
	version := strings.TrimSpace(r.URL.Query().Get("processing_version"))
	day := strings.TrimSpace(r.URL.Query().Get("day"))
	_, err := time.Parse(time.DateOnly, day)
	if err != nil {
		writeError(w, http.StatusBadRequest, errors.New("invalid day"))
		return
	}
	_, selected, err := s.store.ProductSource(r.Context(), product)
	if err != nil {
		writeError(w, http.StatusNotFound, errors.New("unknown product"))
		return
	}
	if selected.Metadata["availability_mode"] == "on-demand" {
		writeError(w, http.StatusConflict, provider.ErrOnDemand)
		return
	}
	var payload state.DayResponse
	if (baseline != "" || version != "") && selected.SourceID == "earthcare" {
		payload, err = s.store.DayForRevision(r.Context(), product, day, baseline, version)
	} else {
		payload, err = s.store.Day(r.Context(), product, day)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Server-Timing", fmt.Sprintf("calendar;dur=%.1f", float64(time.Since(started))/float64(time.Millisecond)))
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) indexRange(w http.ResponseWriter, r *http.Request) {
	values := r.URL.Query()
	product := strings.TrimSpace(values.Get("product"))
	start, err := time.Parse(time.DateOnly, strings.TrimSpace(values.Get("start")))
	if err != nil {
		writeError(w, http.StatusBadRequest, errors.New("invalid start day"))
		return
	}
	end, err := time.Parse(time.DateOnly, strings.TrimSpace(values.Get("end")))
	if err != nil || !end.After(start) || start.Year() < 1940 || end.Sub(start) > 366*24*time.Hour {
		writeError(w, http.StatusBadRequest, errors.New("invalid or excessive date range (max 366 days)"))
		return
	}
	if _, selected, err := s.store.ProductSource(r.Context(), product); err != nil {
		writeError(w, http.StatusNotFound, errors.New("unknown product"))
		return
	} else if selected.Metadata["availability_mode"] == "on-demand" {
		writeError(w, http.StatusConflict, provider.ErrOnDemand)
		return
	}
	todayEnd := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 1)
	if end.After(todayEnd) {
		end = todayEnd
	}
	if start.Before(end) {
		if err := s.store.EnqueueRange(r.Context(), product, start, end, 100); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "queued", "product": product, "start": start.Format(time.DateOnly), "end": end.Format(time.DateOnly)})
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"time":   time.Now().UTC(),
	})
}

func (s *Server) sources(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"sources": s.registry.Sources()})
}

func (s *Server) catalog(w http.ResponseWriter, r *http.Request) {
	sourceID := strings.TrimSpace(r.URL.Query().Get("source"))
	p, err := s.registry.Provider(sourceID)
	if err != nil {
		writeError(w, http.StatusNotFound, err)
		return
	}
	collections, err := p.Collections(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"source":      p.Source(),
		"collections": collections,
	})
}

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	values := r.URL.Query()
	sourceID := strings.TrimSpace(values.Get("source"))
	collectionID := strings.TrimSpace(values.Get("collection"))
	if key := strings.TrimSpace(values.Get("product")); key != "" {
		if collectionID != "" && collectionID != key {
			writeError(w, http.StatusBadRequest, errors.New("conflicting product and collection"))
			return
		}
		collectionID = key
	}
	if prefix, suffix, ok := strings.Cut(collectionID, ":"); ok {
		if sourceID != "" && sourceID != prefix {
			writeError(w, http.StatusBadRequest, errors.New("collection does not belong to source"))
			return
		}
		if suffix == "" {
			writeError(w, http.StatusBadRequest, errors.New("collection is required"))
			return
		}
		sourceID = prefix
	} else if sourceID != "" && collectionID != "" {
		collectionID = sourceID + ":" + collectionID
	}
	start, err := parseTime(values.Get("start"))
	if err != nil {
		writeError(w, http.StatusBadRequest, errors.New("invalid start time; use RFC3339 or YYYY-MM-DD"))
		return
	}
	end, err := parseTime(values.Get("end"))
	if err != nil {
		writeError(w, http.StatusBadRequest, errors.New("invalid end time; use RFC3339 or YYYY-MM-DD"))
		return
	}
	p, err := s.registry.Provider(sourceID)
	if err != nil {
		writeError(w, http.StatusNotFound, err)
		return
	}
	band := 0
	if value := values.Get("band"); value != "" {
		band, err = strconv.Atoi(value)
		if err != nil {
			writeError(w, http.StatusBadRequest, errors.New("invalid band"))
			return
		}
	}
	selection, err := (downloadfilter.Selection{Band: band}).Normalize(sourceID, collectionID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	granules, err := searchGranules(r.Context(), p, model.Query{
		CollectionID: collectionID,
		Start:        start,
		End:          end,
	}, selection)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, provider.ErrOnDemand) {
			status = http.StatusConflict
		} else if errors.Is(err, provider.ErrUnsupportedCollection) || strings.Contains(err.Error(), "required") || strings.Contains(err.Error(), "window") || strings.Contains(err.Error(), "after start") {
			status = http.StatusBadRequest
		}
		writeError(w, status, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"source":     p.Source(),
		"collection": collectionID,
		"start":      start,
		"end":        end,
		"count":      len(granules),
		"granules":   granules,
	})
}

func parseTime(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	// Go's parser normalizes offsets such as +24:00 and +08:60, although
	// RFC3339 does not permit them. Reject rather than shift a user's order.
	if len(value) > 10 && !strings.HasSuffix(value, "Z") {
		if len(value) < 6 {
			return time.Time{}, errors.New("invalid time offset")
		}
		offset := value[len(value)-6:]
		if (offset[0] != '+' && offset[0] != '-') || offset[3] != ':' ||
			offset[1] < '0' || offset[1] > '9' || offset[2] < '0' || offset[2] > '9' ||
			offset[4] < '0' || offset[4] > '9' || offset[5] < '0' || offset[5] > '9' ||
			(offset[1]-'0')*10+offset[2]-'0' > 23 || (offset[4]-'0')*10+offset[5]-'0' > 59 {
			return time.Time{}, errors.New("invalid RFC3339 time offset")
		}
	}
	if value == "" {
		return time.Time{}, errors.New("missing time")
	}
	if t, err := time.Parse(time.RFC3339, value); err == nil {
		return t.UTC(), nil
	}
	return time.ParseInLocation(time.DateOnly, value, time.UTC)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]any{"error": err.Error()})
}

func withHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if isVersionedStaticAsset(r) {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func isVersionedStaticAsset(r *http.Request) bool {
	if strings.TrimSpace(r.URL.Query().Get("v")) == "" {
		return false
	}
	path := strings.ToLower(r.URL.Path)
	return strings.HasSuffix(path, ".js") || strings.HasSuffix(path, ".css") || strings.HasSuffix(path, ".svg") || strings.HasSuffix(path, ".png") || strings.HasSuffix(path, ".webp")
}

package central

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptrace"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/archivepublish"
	dataplanemodel "github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
	"golang.org/x/net/publicsuffix"
)

const (
	laadsArchiveHost   = sourceaccess.LAADSArchiveHost
	laadsCloudHost     = sourceaccess.LAADSCloudHost
	earthdataLoginHost = "urs.earthdata.nasa.gov"
)

func allowedHost(source, host string) bool {
	return sourceaccess.AllowsHost(source, host)
}

func allowedEarthdataLogin(location *url.URL, assetHost string) bool {
	if location.Hostname() != earthdataLoginHost || location.Path != "/oauth/authorize" {
		return false
	}
	callback, err := url.Parse(location.Query().Get("redirect_uri"))
	return err == nil && callback.Scheme == "https" && callback.User == nil &&
		callback.Hostname() == assetHost && (callback.Port() == "" || callback.Port() == "443")
}

// Session cookies are local to a single fetch and stay with the host that issued them.
type earthdataSessionCookies struct {
	*cookiejar.Jar
	assetHost string
}

func (j earthdataSessionCookies) SetCookies(u *url.URL, cookies []*http.Cookie) {
	host := u.Hostname()
	if host != j.assetHost && host != earthdataLoginHost {
		return
	}
	for _, cookie := range cookies {
		if cookie.Domain != "" && !strings.EqualFold(strings.TrimPrefix(cookie.Domain, "."), host) {
			continue
		}
		hostOnly := *cookie
		hostOnly.Domain = ""
		j.Jar.SetCookies(u, []*http.Cookie{&hostOnly})
	}
}

var jobDownloadPath = regexp.MustCompile(`^/api/retrieve/v1/jobs/([A-Za-z0-9][A-Za-z0-9_-]{0,127})/download$`)

func allowedRedirectHost(source, host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == sourceaccess.JAXASFTPHost {
		return false
	}
	if allowedHost(source, host) || host == "storage.googleapis.com" {
		return true
	}
	if strings.HasSuffix(host, ".s3.amazonaws.com") || (strings.Contains(host, ".s3.") && strings.HasSuffix(host, ".amazonaws.com")) ||
		(strings.HasPrefix(host, "s3.") && strings.HasSuffix(host, ".amazonaws.com")) {
		return true
	}
	return strings.HasSuffix(host, ".earthdatacloud.nasa.gov") || strings.HasSuffix(host, ".eosdis.nasa.gov")
}

func (s *Service) Gateway() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/egress/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if s.egress == nil {
			_ = json.NewEncoder(w).Encode(map[string]any{"enabled": false})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"enabled": true, "routes": s.DownloadEgressStatus()})
	})
	mux.HandleFunc("POST /v1/egress/reload", func(w http.ResponseWriter, r *http.Request) {
		if err := s.ReloadDownloadEgress(os.Getenv("SATELLITE_DOWNLOAD_EGRESS_FILE")); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"reloaded": true, "routes": s.DownloadEgressStatus()})
	})
	mux.HandleFunc("GET /v1/access/status", func(w http.ResponseWriter, r *http.Request) {
		sources := sourceaccess.IDs()
		status := make(map[string]bool, len(sources))
		for _, source := range sources {
			if source == "earthcare" {
				maap, maapErr := s.resolveRoute(r.Context(), source, nil, true, nil, sourceaccess.MAAPCatalogHost)
				if maapErr == nil {
					maap.client.CloseIdleConnections()
				}
				_, jaxaErr := s.resolveRoute(r.Context(), source, nil, true, nil, sourceaccess.JAXASFTPHost)
				status[sourceaccess.MAAPAccessKey] = maapErr == nil
				status[sourceaccess.JAXAAccessKey] = jaxaErr == nil
				status[source] = maapErr == nil || jaxaErr == nil
				continue
			}
			route, err := s.probeRoute(r.Context(), source)
			status[source] = err == nil
			if err == nil {
				if route.release != nil {
					route.release()
				} else if !route.keepIdleConnections {
					route.client.CloseIdleConnections()
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{"providers": status})
	})
	mux.HandleFunc("POST /v1/fetch", s.fetch)
	mux.HandleFunc("POST /v1/earthcare/archive-proof", s.earthCAREArchiveProof)
	return mux
}

func (s *Service) earthCAREArchiveProof(w http.ResponseWriter, r *http.Request) {
	if s.ArchiveSHA256 == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	defer r.Body.Close()
	var query dataplanemodel.ArchiveProofQuery
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&query); err != nil ||
		query.Path == "" || query.Size <= 0 || query.GranuleID == "" || query.URL == "" ||
		!strings.HasPrefix(query.CollectionID, "earthcare:") {
		http.Error(w, "invalid EarthCARE archive proof query", http.StatusBadRequest)
		return
	}
	digest, err := s.ArchiveSHA256(r.Context(), query)
	if err != nil {
		http.Error(w, "archive proof query unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"sha256": digest, "local_proof": archivepublish.LocalProof(query.Path)})
}

func (s *Service) fetch(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	var request struct {
		SourceID string `json:"source_id"`
		URL      string `json:"url"`
		Range    string `json:"range,omitempty"`
		IfRange  string `json:"if_range,omitempty"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil {
		http.Error(w, "invalid centre fetch request", http.StatusBadRequest)
		return
	}
	u, err := url.Parse(request.URL)
	jaxaAsset := request.SourceID == "earthcare" && sourceaccess.IsJAXAAssetURL(u)
	if err != nil || (!jaxaAsset && (u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") ||
		u.Hostname() == sourceaccess.JAXASFTPHost || !allowedHost(request.SourceID, u.Hostname()))) {
		http.Error(w, "asset URL is not allowed for provider", http.StatusBadRequest)
		return
	}
	if request.SourceID == "sentinel" && !sourceaccess.IsCDSEProductURL(u) {
		http.Error(w, "invalid Copernicus Data Space product download URL", http.StatusBadRequest)
		return
	}
	var binding *Binding
	var jobID string
	if copernicus.SupportsSource(request.SourceID) {
		match := jobDownloadPath.FindStringSubmatch(u.Path)
		if len(match) != 2 || u.RawQuery != "" || u.Fragment != "" {
			http.Error(w, "invalid Copernicus job download reference", http.StatusBadRequest)
			return
		}
		jobID = match[1]
		original, err := s.Store.Binding(r.Context(), request.SourceID, jobID)
		if err != nil {
			http.Error(w, "Copernicus centre job route not found", http.StatusNotFound)
			return
		}
		binding = &original
	}
	if jobID != "" {
		resultCtx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		asset, err := s.boundResult(resultCtx, request.SourceID, jobID, binding)
		cancel()
		if err != nil {
			http.Error(w, "Copernicus result is unavailable", http.StatusBadGateway)
			return
		}
		u, err = url.Parse(asset.URL)
		if err != nil || !copernicus.IsObjectStoreURL(u) {
			http.Error(w, "Copernicus result host is not allowed", http.StatusBadGateway)
			return
		}
	}
	var transferEgressID string
	var backupEgress bool
	var override *url.URL
	pool := s.fetchEgress(request.SourceID)
	if pool != nil {
		selected, release, acquireErr := pool.Acquire(r.Context(), request.SourceID)
		if acquireErr != nil {
			http.Error(w, "no available satellite download egress", http.StatusServiceUnavailable)
			return
		}
		defer release()
		transferEgressID = selected.ID
		backupEgress = selected.Backup
		override, err = url.Parse(selected.Proxy)
		if err != nil {
			http.Error(w, "invalid satellite download egress", http.StatusServiceUnavailable)
			return
		}
	}
	assetHost := u.Hostname()
	route, err := s.resolveFetch(r.Context(), request.SourceID, binding, override, assetHost)
	if err != nil {
		if jaxaAsset && errors.Is(err, ErrNoRoute) {
			http.Error(w, "JAXA G-Portal SSH credential is not configured", http.StatusUnauthorized)
			return
		}
		http.Error(w, "centre access route is unavailable", http.StatusServiceUnavailable)
		return
	}
	s.Store.markUsed(r.Context(), route)
	if jaxaAsset {
		recordBytes := func(n int) {
			if pool != nil {
				pool.RecordSourceBytes(request.SourceID, transferEgressID, n)
			}
		}
		markFailure := func() {
			if pool != nil {
				pool.MarkSourceFailure(request.SourceID, transferEgressID, http.StatusBadGateway)
			}
		}
		s.fetchJAXA(w, r, u, route, recordBytes, markFailure)
		return
	}
	if route.release != nil {
		defer route.release()
	}
	if !route.keepIdleConnections {
		defer route.client.CloseIdleConnections()
	}
	earthdataSession := (request.SourceID == "modis" || request.SourceID == "viirs" || request.SourceID == "gpm") && route.credentialKind == "earthdata"
	// A DAAC-specific authorization failure does not invalidate a shared token.
	recordAuthFailure := !earthdataSession && assetHost != laadsCloudHost
	if earthdataSession {
		jar, err := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
		if err != nil {
			http.Error(w, "Earthdata login session could not be initialized", http.StatusInternalServerError)
			return
		}
		route.client.Jar = earthdataSessionCookies{Jar: jar, assetHost: assetHost}
	}
	upstream, err := http.NewRequestWithContext(r.Context(), http.MethodGet, u.String(), nil)
	if err != nil {
		http.Error(w, "invalid asset request", http.StatusBadRequest)
		return
	}
	diagnostics := newTransferDiagnostics(request.SourceID, u.Hostname(), path.Base(u.Path), request.Range)
	upstream = upstream.WithContext(httptrace.WithClientTrace(upstream.Context(), diagnostics.trace()))
	stopDiagnostics := diagnostics.start(upstream.Context())
	defer stopDiagnostics()
	upstream.Header.Set("Accept-Encoding", "identity")
	if request.Range != "" {
		upstream.Header.Set("Range", request.Range)
	}
	if request.IfRange != "" {
		upstream.Header.Set("If-Range", request.IfRange)
	}
	if route.authorizer != nil && jobID == "" {
		if err := route.authorizer.Authorize(r.Context(), upstream); err != nil {
			if request.SourceID == "sentinel" && !IsCredentialError(err) {
				http.Error(w, "Copernicus Data Space authentication is temporarily unavailable", http.StatusBadGateway)
				return
			}
			if request.SourceID == "earthcare" && !IsCredentialError(err) {
				http.Error(w, "ESA MAAP authentication is temporarily unavailable", http.StatusBadGateway)
				return
			}
			if recordAuthFailure {
				s.Store.markResult(context.WithoutCancel(r.Context()), route, false)
			}
			if request.SourceID == "earthcare" {
				http.Error(w, "ESA MAAP rejected the offline token", http.StatusUnauthorized)
				return
			}
			http.Error(w, "centre provider credential was rejected", http.StatusUnauthorized)
			return
		}
	}
	route.client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many asset redirects")
		}
		if next.URL.Scheme != "https" || next.URL.User != nil || (next.URL.Port() != "" && next.URL.Port() != "443") {
			return errors.New("unsafe asset redirect")
		}
		if request.SourceID == "sentinel" {
			if !sourceaccess.IsCDSEProductURL(next.URL) || next.URL.Path != u.Path {
				return errors.New("Copernicus Data Space asset redirect is not allowed")
			}
			next.Header.Del("Cookie")
			return route.authorizer.Authorize(next.Context(), next)
		}
		host := next.URL.Hostname()
		if jobID != "" && !copernicus.IsObjectStoreURL(next.URL) {
			return errors.New("Copernicus asset redirect host is not allowed")
		}
		if jobID == "" && !allowedRedirectHost(request.SourceID, host) &&
			!(earthdataSession && allowedEarthdataLogin(next.URL, assetHost)) {
			return errors.New("asset redirect host is not allowed")
		}
		if host != u.Hostname() {
			next.Header.Del("Authorization")
			next.Header.Del("PRIVATE-TOKEN")
			next.Header.Del("Cookie")
		} else if earthdataSession && via[len(via)-1].URL.Hostname() != host {
			return route.authorizer.Authorize(next.Context(), next)
		}
		return nil
	}
	response, err := route.client.Do(upstream)
	if err != nil {
		if pool != nil {
			// The downloader cancels this request when a segment watchdog
			// retires a slow connection. Cool the source route so the next
			// segment is acquired from a different egress.
			pool.MarkSourceNetworkFailure(request.SourceID, transferEgressID)
		} else {
			s.Store.markProxyFailure(r.Context(), route)
		}
		http.Error(w, "centre upstream request failed", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	if pool != nil {
		switch response.StatusCode {
		case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			// A transient upstream or gateway failure identifies the current
			// egress path as unhealthy for this source. Cool it before the next
			// ranged request so a slow path is replaced by another route.
			pool.MarkSourceFailure(request.SourceID, transferEgressID, response.StatusCode)
			if backupEgress {
				http.Error(w, "backup download egress rejected by upstream", http.StatusBadGateway)
				return
			}
		}
	}
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		if request.SourceID == "earthcare" {
			if response.StatusCode == http.StatusUnauthorized {
				if token, ok := route.authorizer.(*earthcareToken); ok {
					token.invalidateAccess(upstream.Header.Get("Authorization"))
				}
				http.Error(w, "ESA MAAP rejected the access token, retry will refresh it", http.StatusBadGateway)
			} else {
				http.Error(w, "ESA MAAP denied access to this asset", http.StatusForbidden)
			}
			return
		}
		if jobID != "" && request.SourceID == copernicus.ERA5 {
			// Signed object URLs can expire independently of the CDS credential.
			http.Error(w, "CDS result URL rejected", http.StatusBadGateway)
			return
		}
		if recordAuthFailure {
			s.Store.markResult(context.WithoutCancel(r.Context()), route, false)
		}
		http.Error(w, "centre provider credential was rejected", response.StatusCode)
		return
	}
	if earthdataSession && response.StatusCode/100 == 2 &&
		(strings.HasPrefix(response.Header.Get("Content-Type"), "text/html") ||
			(response.Request != nil && response.Request.URL.Hostname() == earthdataLoginHost)) {
		http.Error(w, "Earthdata Login requires account authorization for this download", http.StatusUnauthorized)
		return
	}
	for _, key := range []string{"Content-Type", "Content-Length", "Content-Encoding", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified", "Retry-After"} {
		if value := response.Header.Get(key); value != "" {
			w.Header().Set(key, value)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(response.StatusCode)
	var recordBytes func(int)
	if transferEgressID != "" && response.StatusCode/100 == 2 {
		recordBytes = func(n int) { pool.RecordSourceBytes(request.SourceID, transferEgressID, n) }
	}
	_, copyErr := io.CopyBuffer(diagnostics.writer(w, recordBytes), response.Body, make([]byte, 128<<10))
	if copyErr != nil {
		if pool != nil && transferEgressID != "" {
			pool.MarkSourceNetworkFailure(request.SourceID, transferEgressID)
		}
		// A normal handler return would terminate a chunked response
		// successfully even though the upstream body was truncated.
		panic(http.ErrAbortHandler)
	}
	if response.StatusCode/100 == 2 {
		s.Store.markResult(context.WithoutCancel(r.Context()), route, true)
	}
}

func (s *Store) markResult(ctx context.Context, route route, success bool) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	state, detail := "ready", ""
	if !success {
		state, detail = "auth_required", "provider credential was rejected"
	}
	for _, item := range []struct {
		table   string
		id      int64
		version string
	}{{"accounts", route.accountID, route.accountVersion}, {"credentials", route.credentialID, route.credentialVersion}} {
		if item.id <= 0 {
			continue
		}
		_, _ = s.db.ExecContext(ctx, "UPDATE "+item.table+" SET metadata=json_set(metadata,'$.state',?,'$.last_error',?,'$.last_success_at',CASE WHEN ? THEN ? ELSE COALESCE(json_extract(metadata,'$.last_success_at'),'') END) WHERE id=? AND json_extract(metadata,'$.updated_at')=?", state, detail, success, stamp(), item.id, item.version)
	}
	if success && route.proxyID > 0 {
		_, _ = s.db.ExecContext(ctx, `UPDATE proxies SET metadata=json_set(metadata,'$.state','ready','$.last_error','','$.last_success_at',?) WHERE id=? AND json_extract(metadata,'$.updated_at')=?`, stamp(), route.proxyID, route.proxyVersion)
	}
}
func (s *Store) markUsed(ctx context.Context, route route) {
	for _, item := range []struct {
		table string
		id    int64
	}{{"accounts", route.accountID}, {"credentials", route.credentialID}, {"proxies", route.proxyID}} {
		if item.id > 0 {
			_, _ = s.db.ExecContext(ctx, "UPDATE "+item.table+" SET metadata=json_set(metadata,'$.last_used_at',?) WHERE id=?", stamp(), item.id)
		}
	}
}
func (s *Store) markProxyFailure(ctx context.Context, route route) {
	if route.proxyID > 0 {
		_, _ = s.db.ExecContext(ctx, `UPDATE proxies SET metadata=json_set(metadata,'$.state','degraded','$.last_error','upstream network request failed') WHERE id=? AND json_extract(metadata,'$.updated_at')=?`, route.proxyID, route.proxyVersion)
	}
}

func RunGateway(ctx context.Context, filename string, service *Service) error {
	if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
		return err
	}
	if info, err := os.Lstat(filename); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return errors.New("centre IPC path is not a socket")
		}
		conn, err := net.DialTimeout("unix", filename, 300*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return errors.New("another centre IPC process is active")
		}
		if err := os.Remove(filename); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	listener, err := net.Listen("unix", filename)
	if err != nil {
		return err
	}
	defer listener.Close()
	defer os.Remove(filename)
	if err := os.Chmod(filename, 0600); err != nil {
		return err
	}
	monitorCtx, cancelMonitor := context.WithCancel(ctx)
	defer cancelMonitor()
	go service.egress.MonitorTraffic(monitorCtx)
	go service.cdsEgress.MonitorTraffic(monitorCtx)
	service.geeOnce.Do(service.configureGEE)
	go service.geeEgress.MonitorTraffic(monitorCtx)
	server := &http.Server{Handler: service.Gateway(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	err = server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

package access

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/archivepublish"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/auth"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/transfer"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
)

var ErrNoRoute = errors.New("no usable central access route")
var ErrCentralUnavailable = errors.New("central access service unavailable")

const earthCAREIdleTimeout = 45 * time.Second

type Route struct {
	AccountID             int64
	CredentialID, ProxyID *int64
	Authorizer            auth.Authorizer
	Transfer              *transfer.HTTP
}

type Manager struct {
	client    *http.Client
	mu        sync.Mutex
	providers map[string]bool
	statusErr error
	checked   time.Time
}

func NewManager(socket string) (*Manager, error) {
	if socket == "" {
		return nil, errors.New("central socket is required")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	return &Manager{client: &http.Client{Transport: transport}}, nil
}

func (m *Manager) ProviderConfigured(ctx context.Context, source string) (bool, error) {
	providers, err := m.providerStatus(ctx)
	return providers[source], err
}

func (m *Manager) providerStatus(ctx context.Context) (map[string]bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ttl := 5 * time.Second
	if m.statusErr != nil {
		// Share a failed probe across workers while the socket is restarting.
		ttl = time.Second
	}
	if time.Since(m.checked) < ttl {
		return m.providers, m.statusErr
	}
	providers, err := m.fetchProviderStatus(ctx)
	if ctx.Err() == nil {
		m.providers, m.statusErr, m.checked = providers, err, time.Now()
	}
	return providers, err
}

func (m *Manager) fetchProviderStatus(ctx context.Context) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://central/v1/access/status", nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCentralUnavailable, err)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCentralUnavailable, err)
	}
	defer resp.Body.Close()
	var status struct {
		Providers map[string]bool `json:"providers"`
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: status %s", ErrCentralUnavailable, resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		return nil, fmt.Errorf("%w: invalid status response: %v", ErrCentralUnavailable, err)
	}
	if status.Providers == nil {
		return nil, fmt.Errorf("%w: missing provider status", ErrCentralUnavailable)
	}
	return status.Providers, nil
}

func (m *Manager) CollectionConfigured(ctx context.Context, source, collection string) (bool, error) {
	if source != "earthcare" {
		return m.ProviderConfigured(ctx, source)
	}
	providers, err := m.providerStatus(ctx)
	key := sourceaccess.EarthCAREAccessKey(collection)
	if status, ok := providers[key]; ok {
		return status, err
	}
	return key == sourceaccess.MAAPAccessKey && providers[source], err
}

func (m *Manager) Resolve(ctx context.Context, source, collection string, timeout time.Duration) (Route, error) {
	configured, err := m.CollectionConfigured(ctx, source, collection)
	if err != nil {
		return Route{}, err
	}
	if !configured {
		return Route{}, ErrNoRoute
	}
	client := &http.Client{Transport: &centralTransport{manager: m, source: source}}
	idleTimeout := timeout
	if source == "earthcare" && (idleTimeout <= 0 || idleTimeout > earthCAREIdleTimeout) {
		idleTimeout = earthCAREIdleTimeout
	}
	return Route{Transfer: transfer.NewHTTP(client, idleTimeout)}, nil
}

func (m *Manager) EarthCAREArchiveSHA256(ctx context.Context, query model.ArchiveProofQuery) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	payload, err := json.Marshal(query)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://central/v1/earthcare/archive-proof", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: archive proof lookup", ErrCentralUnavailable)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", nil // Compatibility with a centre predating the proof endpoint.
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("archive proof lookup: HTTP %d", resp.StatusCode)
	}
	var proof struct {
		Local  *archivepublish.DigestProof `json:"local_proof"`
		SHA256 string                      `json:"sha256"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1024)).Decode(&proof); err != nil {
		return "", errors.New("invalid archive proof response")
	}
	// The local read never upgrades a file to an official checksum.
	if p := proof.Local; p != nil && p.Version.Size == query.Size && p.Version.MtimeNS == query.MtimeNS && p.Version.Matches(query.Path) {
		p.Version.Remember(p.SHA256)
	}
	if proof.SHA256 == "" {
		return "", nil
	}
	digest, err := hex.DecodeString(proof.SHA256)
	if err != nil || len(digest) != sha256.Size {
		return "", errors.New("invalid archive proof SHA-256")
	}
	return hex.EncodeToString(digest), nil
}

func (m *Manager) Configured(ctx context.Context, source, _ string) bool {
	configured, _ := m.ProviderConfigured(ctx, source)
	return configured
}

// ConfiguredProviders returns a read-only view of the latest route readiness.
func (m *Manager) ConfiguredProviders(ctx context.Context) map[string]bool {
	configured, _ := m.providerStatus(ctx)
	return configured
}
func (m *Manager) MarkSuccess(context.Context, Route)              {}
func (m *Manager) MarkAuthFailure(context.Context, Route, string)  { m.invalidate() }
func (m *Manager) MarkProxyFailure(context.Context, Route, string) { m.invalidate() }
func (m *Manager) invalidate()                                     { m.mu.Lock(); m.checked = time.Time{}; m.mu.Unlock() }

type centralTransport struct {
	manager *Manager
	source  string
}

func (t *centralTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet {
		return nil, errors.New("central transfer requires GET")
	}
	data, err := json.Marshal(struct {
		SourceID string `json:"source_id"`
		URL      string `json:"url"`
		Range    string `json:"range,omitempty"`
		IfRange  string `json:"if_range,omitempty"`
	}{t.source, req.URL.String(), req.Header.Get("Range"), req.Header.Get("If-Range")})
	if err != nil {
		return nil, err
	}
	forward, err := http.NewRequestWithContext(req.Context(), http.MethodPost, "http://central/v1/fetch", bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	forward.Header.Set("Content-Type", "application/json")
	resp, err := t.manager.client.Do(forward)
	if err != nil {
		if req.Context().Err() == nil {
			t.manager.invalidate()
		}
		return nil, fmt.Errorf("%w: fetch: %v", ErrCentralUnavailable, err)
	}
	resp.Request = req
	return resp, nil
}

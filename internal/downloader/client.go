package downloader

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	dataplanemodel "github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
)

type Client struct {
	socket string
	http   *http.Client
}

type TaskSpec = dataplanemodel.TaskSpec
type TaskStatus = dataplanemodel.TaskStatus

type Task struct {
	DownloadStartedAt  time.Time `json:"download_started_at,omitzero"`
	DownloadFinishedAt time.Time `json:"download_finished_at,omitzero"`
	ID                 int64     `json:"id"`
	Key                string    `json:"key"`
	SourceID           string    `json:"source_id"`
	CollectionID       string    `json:"collection_id"`
	GranuleID          string    `json:"granule_id"`
	AssetID            string    `json:"asset_id"`
	Name               string    `json:"name"`
	State              string    `json:"state"`
	LastError          string    `json:"last_error,omitempty"`
	ArchivePath        string    `json:"archive_path,omitempty"`
}

type ProviderStatus = dataplanemodel.ProviderStatus

type Credential struct {
	Storage         string `json:"storage,omitempty"`
	ID              int64  `json:"id"`
	Alias           string `json:"alias"`
	Kind            string `json:"kind"`
	ProjectID       string `json:"project_id,omitempty"`
	ExpiresAt       string `json:"expires_at,omitempty"`
	ExpiryStatus    string `json:"expiry_status"`
	ExpirySource    string `json:"expiry_source,omitempty"`
	ExpiryCheckedAt string `json:"expiry_checked_at,omitempty"`
	Enabled         bool   `json:"enabled"`
	Priority        int    `json:"priority"`
	SecretHint      string `json:"secret_hint"`
	State           string `json:"state"`
	LastError       string `json:"last_error,omitempty"`
	LastUsedAt      string `json:"last_used_at,omitempty"`
	LastSuccessAt   string `json:"last_success_at,omitempty"`
	UpdatedAt       string `json:"updated_at"`
}

type Proxy struct {
	Storage       string   `json:"storage,omitempty"`
	ID            int64    `json:"id"`
	Alias         string   `json:"alias"`
	Scheme        string   `json:"scheme"`
	EndpointHint  string   `json:"endpoint_hint"`
	Providers     []string `json:"providers"`
	Enabled       bool     `json:"enabled"`
	Priority      int      `json:"priority"`
	State         string   `json:"state"`
	LastError     string   `json:"last_error,omitempty"`
	LastUsedAt    string   `json:"last_used_at,omitempty"`
	LastSuccessAt string   `json:"last_success_at,omitempty"`
	UpdatedAt     string   `json:"updated_at"`
}

type Account struct {
	Storage         string `json:"storage,omitempty"`
	ID              int64  `json:"id"`
	Alias           string `json:"alias"`
	SourceID        string `json:"source_id"`
	CredentialID    *int64 `json:"credential_id,omitempty"`
	CredentialAlias string `json:"credential_alias,omitempty"`
	ProxyMode       string `json:"proxy_mode"`
	ProxyID         *int64 `json:"proxy_id,omitempty"`
	ProxyAlias      string `json:"proxy_alias,omitempty"`
	Enabled         bool   `json:"enabled"`
	Priority        int    `json:"priority"`
	State           string `json:"state"`
	LastError       string `json:"last_error,omitempty"`
	LastUsedAt      string `json:"last_used_at,omitempty"`
	LastSuccessAt   string `json:"last_success_at,omitempty"`
	UpdatedAt       string `json:"updated_at"`
}

type AccessPools struct {
	Credentials []Credential `json:"credentials"`
	Proxies     []Proxy      `json:"proxies"`
	Accounts    []Account    `json:"accounts"`
}

func New(socket string) *Client {
	socket = strings.TrimSpace(socket)
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", socket)
		},
	}
	return &Client{
		socket: socket,
		http:   &http.Client{Transport: transport, Timeout: 30 * time.Second},
	}
}

func (c *Client) Enqueue(ctx context.Context, spec TaskSpec) (Task, bool, error) {
	var payload struct {
		Created bool `json:"created"`
		Task    Task `json:"task"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/v1/tasks", spec, &payload); err != nil {
		return Task{}, false, err
	}
	return payload.Task, payload.Created, nil
}

// AdoptVerified is a fast local Unix-socket request; the downloader itself
// hashes the file and refuses an incorrect, stale, or wrong-path candidate.
func (c *Client) AdoptVerified(ctx context.Context, spec TaskSpec, path, digest string) (Task, bool, error) {
	var response struct {
		Task    Task `json:"task"`
		Created bool `json:"created"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/v1/tasks/adopt-verified",
		map[string]any{"task": spec, "archive_path": path, "sha256": digest}, &response); err != nil {
		return Task{}, false, err
	}
	return response.Task, response.Created, nil
}

func (c *Client) TaskStatuses(ctx context.Context, ids []int64) ([]TaskStatus, error) {
	var payload struct {
		Tasks []TaskStatus `json:"tasks"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/v1/tasks/status?fields=state", map[string]any{"ids": ids}, &payload); err != nil {
		return nil, err
	}
	return payload.Tasks, nil
}

func (c *Client) Task(ctx context.Context, id int64) (Task, error) {
	var response struct{ Task Task }
	err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/v1/tasks/%d", id), nil, &response)
	return response.Task, err
}

func (c *Client) Providers(ctx context.Context) ([]ProviderStatus, error) {
	var payload struct {
		Providers []ProviderStatus `json:"providers"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/providers", nil, &payload); err != nil {
		return nil, err
	}
	return payload.Providers, nil
}

func (c *Client) ReservedCapacity(ctx context.Context, product string, year int) (dataplanemodel.ReservedCapacity, error) {
	var capacity dataplanemodel.ReservedCapacity
	query := url.Values{"product": {product}, "year": {strconv.Itoa(year)}}
	err := c.doJSON(ctx, http.MethodGet, "/v1/tasks/reserved-capacity?"+query.Encode(), nil, &capacity)
	return capacity, err
}

func (c *Client) Retry(ctx context.Context, id int64) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/tasks/"+strconv.FormatInt(id, 10)+"/retry", nil, nil)
}

func (c *Client) Health(ctx context.Context) error {
	return c.doJSON(ctx, http.MethodGet, "/healthz", nil, nil)
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any, target any) error {
	if c == nil || c.socket == "" {
		return errors.New("satellite downloader socket is not configured")
	}
	var requestBody *bytes.Reader
	if body == nil {
		requestBody = bytes.NewReader(nil)
	} else {
		payload, err := json.Marshal(body)
		if err != nil {
			return err
		}
		requestBody = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://unix"+path, requestBody)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("downloader unavailable on %s: %w", c.socket, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		var problem struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&problem)
		if problem.Error == "" {
			problem.Error = resp.Status
		}
		return errors.New(problem.Error)
	}
	if target == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(target)
}

package central

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
)

type Authorizer interface {
	Authorize(context.Context, *http.Request) error
}

type Secret struct {
	Token              string `json:"token,omitempty"`
	Username           string `json:"username,omitempty"`
	Password           string `json:"password,omitempty"`
	ConsumerKey        string `json:"consumer_key,omitempty"`
	ConsumerSecret     string `json:"consumer_secret,omitempty"`
	ServiceAccountJSON string `json:"service_account_json,omitempty"`
	SSHPrivateKey      string `json:"ssh_private_key,omitempty"`
}

func Build(kind string, secret Secret, client *http.Client) (Authorizer, error) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "laads":
		return bearer(secret.Token, "LAADS download token"), nil
	case "cds":
		return &copernicusAuthorizer{token: strings.TrimSpace(secret.Token), host: sourceaccess.CDSHost}, nil
	case "ads":
		return &copernicusAuthorizer{token: strings.TrimSpace(secret.Token), host: sourceaccess.ADSHost}, nil
	case "earthdata":
		return bearer(secret.Token, "NASA Earthdata bearer token"), nil
	case "cloudsat":
		return &basic{username: strings.TrimSpace(secret.Username), password: secret.Password}, nil
	case "eumetsat":
		return &eumetsatToken{client: client, key: strings.TrimSpace(secret.ConsumerKey), secret: secret.ConsumerSecret}, nil
	case "cdse":
		return newCDSEToken(client, secret), nil
	default:
		return nil, errors.New("unsupported credential kind")
	}
}

type CredentialError struct {
	Detail string
}

func (e *CredentialError) Error() string { return e.Detail }

func IsCredentialError(err error) bool {
	var target *CredentialError
	return errors.As(err, &target)
}

const (
	earthcareTokenEndpoint = "https://iam.maap.eo.esa.int/realms/esa-maap/protocol/openid-connect/token"
	earthcareClientID      = "offline-token"
	earthcareClientSecret  = "p1eL7uonXs6MDxtGbgKdPVRAmnGxHpVE"
)

type earthcareToken struct {
	client            *http.Client
	store             *Store
	credentialID      int64
	credentialVersion string

	mu        sync.Mutex
	access    string
	expiresAt time.Time
}

func earthCAREIdentityClient(client *http.Client) *http.Client {
	identity := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	if client != nil {
		identity.Transport = client.Transport
	}
	return identity
}

func (e *earthcareToken) Authorize(ctx context.Context, req *http.Request) error {
	token, err := e.token(ctx)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return nil
}

func (e *earthcareToken) invalidateAccess(authorization string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if authorization == "Bearer "+e.access {
		e.access = ""
	}
}

func (e *earthcareToken) token(ctx context.Context) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.access != "" && time.Until(e.expiresAt) > time.Minute {
		return e.access, nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	response, err := e.store.refreshEarthCAREToken(ctx, e.credentialID, e.credentialVersion, e.client)
	if err != nil {
		return "", err
	}
	e.access = response.AccessToken
	e.expiresAt = time.Now().Add(time.Duration(response.ExpiresIn) * time.Second)
	return e.access, nil
}

type earthCARETokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

func exchangeEarthCAREToken(ctx context.Context, client *http.Client, offline string) (earthCARETokenResponse, error) {
	var payload earthCARETokenResponse
	if offline == "" {
		return payload, &CredentialError{Detail: "ESA MAAP offline token is not configured"}
	}
	secret := strings.TrimSpace(os.Getenv("SATELLITE_EARTHCARE_CLIENT_SECRET"))
	if secret == "" {
		secret = earthcareClientSecret
	}
	form := url.Values{
		"client_id":     {earthcareClientID},
		"client_secret": {secret},
		"grant_type":    {"refresh_token"},
		"refresh_token": {offline},
		"scope":         {"offline_access openid"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, earthcareTokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return payload, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return payload, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		var failure struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&failure)
		if failure.Error == "invalid_grant" && resp.StatusCode < 500 {
			return payload, &CredentialError{Detail: "ESA MAAP offline token was rejected (invalid_grant)"}
		}
		return payload, fmt.Errorf("ESA MAAP token exchange returned HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 128<<10)).Decode(&payload); err != nil {
		return earthCARETokenResponse{}, errors.New("invalid ESA MAAP token response")
	}
	if payload.AccessToken == "" || payload.ExpiresIn <= 0 {
		return earthCARETokenResponse{}, errors.New("ESA MAAP token exchange response is incomplete")
	}
	return payload, nil
}

type bearerAuth struct {
	token string
	name  string
}

func bearer(token, name string) *bearerAuth {
	return &bearerAuth{token: strings.TrimSpace(token), name: name}
}

func (b *bearerAuth) Authorize(_ context.Context, req *http.Request) error {
	if b == nil || b.token == "" {
		name := "bearer token"
		if b != nil && b.name != "" {
			name = b.name
		}
		return &CredentialError{Detail: name + " is not configured"}
	}
	req.Header.Set("Authorization", "Bearer "+b.token)
	if b.name == "LAADS download token" {
		req.Header.Set("X-Requested-With", "XMLHttpRequest")
	}
	return nil
}

type basic struct {
	username string
	password string
}

func (b *basic) Authorize(_ context.Context, req *http.Request) error {
	if b == nil || b.username == "" || b.password == "" {
		return &CredentialError{Detail: "CloudSat THREDDS credentials are not configured"}
	}
	req.SetBasicAuth(b.username, b.password)
	return nil
}

type eumetsatToken struct {
	client *http.Client
	key    string
	secret string

	mu        sync.Mutex
	access    string
	expiresAt time.Time
}

func (e *eumetsatToken) Authorize(ctx context.Context, req *http.Request) error {
	token, err := e.token(ctx)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return nil
}

func (e *eumetsatToken) token(ctx context.Context) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.key == "" || e.secret == "" {
		return "", &CredentialError{Detail: "EUMETSAT Consumer Key/Secret are not configured"}
	}
	if e.access != "" && time.Until(e.expiresAt) > time.Minute {
		return e.access, nil
	}
	form := url.Values{
		"grant_type":      {"client_credentials"},
		"validity_period": {"86400"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.eumetsat.int/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(e.key, e.secret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	client := e.client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return "", &CredentialError{Detail: "EUMETSAT credentials were rejected"}
		}
		return "", errors.New("EUMETSAT token request failed: " + resp.Status)
	}
	var payload struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", err
	}
	if payload.AccessToken == "" || payload.ExpiresIn <= 0 {
		return "", errors.New("EUMETSAT token response is incomplete")
	}
	e.access = payload.AccessToken
	e.expiresAt = time.Now().Add(time.Duration(payload.ExpiresIn) * time.Second)
	return e.access, nil
}

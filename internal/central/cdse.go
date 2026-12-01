package central

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const cdseTokenEndpoint = "https://identity.dataspace.copernicus.eu/auth/realms/CDSE/protocol/openid-connect/token"

type cdseToken struct {
	client             *http.Client
	username, password string

	mu        sync.Mutex
	access    string
	refresh   string
	expiresAt time.Time
}

func newCDSEToken(client *http.Client, secret Secret) *cdseToken {
	identity := &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if client != nil {
		identity.Transport = client.Transport
	}
	return &cdseToken{client: identity, username: strings.TrimSpace(secret.Username), password: secret.Password}
}

func (t *cdseToken) Authorize(ctx context.Context, req *http.Request) error {
	token, err := t.token(ctx)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return nil
}

func (t *cdseToken) token(ctx context.Context) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.access != "" && time.Until(t.expiresAt) > 30*time.Second {
		return t.access, nil
	}
	if t.username == "" || t.password == "" {
		return "", &CredentialError{Detail: "Copernicus Data Space username and password are required"}
	}
	if t.refresh != "" {
		err := t.exchange(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {t.refresh}})
		if err == nil || !IsCredentialError(err) {
			return t.access, err
		}
	}
	err := t.exchange(ctx, url.Values{"grant_type": {"password"}, "username": {t.username}, "password": {t.password}})
	return t.access, err
}

func (t *cdseToken) exchange(ctx context.Context, form url.Values) error {
	form.Set("client_id", "cdse-public")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cdseTokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := t.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
		return &CredentialError{Detail: "Copernicus Data Space rejected the credential"}
	default:
		return fmt.Errorf("Copernicus Data Space token request returned HTTP %d", resp.StatusCode)
	}
	var data struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&data); err != nil {
		return fmt.Errorf("decode Copernicus Data Space token response: %w", err)
	}
	if data.AccessToken == "" || data.ExpiresIn <= 0 {
		return fmt.Errorf("Copernicus Data Space token response is incomplete")
	}
	t.access = data.AccessToken
	t.refresh = data.RefreshToken
	t.expiresAt = time.Now().Add(time.Duration(data.ExpiresIn) * time.Second)
	return nil
}

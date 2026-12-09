package central

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/jwt"

	"github.com/nuist-fy-lab/satellite-data/internal/downloader"
)

const (
	geeCredentialKind = "gee"
	geeKeyMaxBytes    = 64 << 10
	googleTokenURL    = "https://oauth2.googleapis.com/token"
	earthEngineURL    = "https://earthengine.googleapis.com"
	geeReadOnlyScope  = "https://www.googleapis.com/auth/earthengine.readonly"
)

var geeProjectID = regexp.MustCompile(`^(?:[a-z][a-z0-9-]{4,28}[a-z0-9]|[0-9]{1,20})$`)

type geeServiceAccount struct {
	Type         string `json:"type"`
	ProjectID    string `json:"project_id"`
	ClientEmail  string `json:"client_email"`
	PrivateKeyID string `json:"private_key_id"`
	PrivateKey   string `json:"private_key"`
}

func parseGEEServiceAccount(raw string) (geeServiceAccount, error) {
	var account geeServiceAccount
	if len(raw) > geeKeyMaxBytes || json.Unmarshal([]byte(raw), &account) != nil || account.Type != "service_account" {
		return account, errors.New("upload a Google service account JSON key (up to 64 KiB)")
	}
	address, err := mail.ParseAddress(account.ClientEmail)
	if err != nil || address.Address != account.ClientEmail || !strings.HasSuffix(address.Address, ".gserviceaccount.com") {
		return account, errors.New("invalid Google service account email")
	}
	if !geeProjectID.MatchString(account.ProjectID) {
		return account, errors.New("the service account JSON needs a valid project_id")
	}
	block, rest := pem.Decode([]byte(account.PrivateKey))
	invalidKey := errors.New("invalid RSA private key in the service account JSON")
	if block == nil || len(strings.TrimSpace(string(rest))) != 0 {
		return account, invalidKey
	}
	if block.Type == "RSA PRIVATE KEY" {
		if _, err := x509.ParsePKCS1PrivateKey(block.Bytes); err != nil {
			return account, invalidKey
		}
	} else {
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if _, rsaKey := key.(*rsa.PrivateKey); err != nil || !rsaKey {
			return account, invalidKey
		}
	}
	return account, nil
}

// ImportGEECredential provisions a key supplied on the local control-plane
// console. Repeating an import of the same key leaves the saved entry intact.
func (s *Store) ImportGEECredential(ctx context.Context, alias string, input io.Reader) (downloader.Credential, error) {
	data, err := io.ReadAll(io.LimitReader(input, geeKeyMaxBytes+1))
	if err != nil {
		return downloader.Credential{}, errors.New("could not read the GEE service account key")
	}
	if len(data) > geeKeyMaxBytes {
		return downloader.Credential{}, errors.New("GEE service account key exceeds 64 KiB")
	}
	key := strings.TrimSpace(string(data))
	alias = strings.TrimSpace(alias)
	var id int64
	err = s.db.QueryRowContext(ctx, "SELECT id FROM credentials WHERE alias=?", alias).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return s.UpsertCredential(ctx, CredentialSpec{
			Alias: alias, Kind: geeCredentialKind, Enabled: true, Secret: Secret{ServiceAccountJSON: key},
		})
	}
	if err != nil {
		return downloader.Credential{}, err
	}
	var saved downloader.Credential
	if err := s.readMetadata(ctx, "credentials", id, &saved); err != nil {
		return saved, err
	}
	saved.ID = id
	if saved.Kind == geeCredentialKind {
		raw, err := s.readSecret(ctx, "credentials", id)
		if err != nil {
			return saved, errors.New("existing GEE credential could not be opened")
		}
		var secret Secret
		if json.Unmarshal(raw, &secret) == nil && strings.TrimSpace(secret.ServiceAccountJSON) == key {
			return saved, nil
		}
	}
	return saved, errors.New("credential alias is already in use by a different key")
}

func geeProxyURL(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, nil
	}
	proxy, err := url.Parse(raw)
	invalid := errors.New("SATELLITE_GEE_PROXY must be a loopback SOCKS5 URL without credentials")
	if err != nil || (proxy.Scheme != "socks5" && proxy.Scheme != "socks5h") ||
		proxy.User != nil || proxy.Path != "" || proxy.RawQuery != "" || proxy.Fragment != "" {
		return nil, invalid
	}
	port, err := strconv.ParseUint(proxy.Port(), 10, 16)
	if ip := net.ParseIP(proxy.Hostname()); ip == nil || !ip.IsLoopback() || err != nil || port == 0 {
		return nil, invalid
	}
	return proxy, nil
}

func (s *Service) geeHTTPClient() (*http.Client, error) {
	proxy, err := geeProxyURL(strings.TrimSpace(os.Getenv("SATELLITE_GEE_PROXY")))
	if err != nil {
		return nil, err
	}
	client := &http.Client{}
	if s.clientFactory == nil {
		client.Transport = newRouteTransport(proxy)
	} else {
		client = s.clientFactory(proxy)
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client, nil
}

func (s *Service) geeAccount(ctx context.Context, id int64) (geeServiceAccount, string, error) {
	var account geeServiceAccount
	var metadata, encrypted []byte
	if err := s.Store.db.QueryRowContext(ctx, "SELECT metadata,encrypted_secret FROM credentials WHERE id=?", id).Scan(&metadata, &encrypted); err != nil {
		return account, "", err
	}
	var credential downloader.Credential
	if json.Unmarshal(metadata, &credential) != nil {
		return account, "", errors.New("GEE credential metadata could not be read")
	}
	if credential.Kind != geeCredentialKind || !credential.Enabled {
		return account, "", errors.New("select an enabled GEE credential")
	}
	encoded, err := s.Store.vault.Open(encrypted)
	var secret Secret
	if err != nil || json.Unmarshal(encoded, &secret) != nil {
		return account, "", errors.New("GEE credential could not be opened")
	}
	account, err = parseGEEServiceAccount(secret.ServiceAccountJSON)
	if err != nil {
		return account, "", err
	}
	project := credential.ProjectID
	if project == "" {
		project = account.ProjectID
	}
	if !geeProjectID.MatchString(project) {
		return account, "", errors.New("invalid Google Cloud project ID or number")
	}
	return account, project, nil
}

func geeAccessToken(ctx context.Context, account geeServiceAccount, client *http.Client) (*oauth2.Token, error) {
	config := jwt.Config{
		Email: account.ClientEmail, PrivateKey: []byte(account.PrivateKey), PrivateKeyID: account.PrivateKeyID,
		Scopes: []string{geeReadOnlyScope}, TokenURL: googleTokenURL,
	}
	token, err := config.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, client)).Token()
	if err != nil {
		var response *oauth2.RetrieveError
		if errors.As(err, &response) && response.Response != nil {
			switch response.Response.StatusCode {
			case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
				return nil, errors.New("Google rejected the service account key")
			}
		}
		return nil, errors.New("Google OAuth token exchange failed")
	}
	if !token.Valid() {
		return nil, errors.New("Google returned an invalid access token")
	}
	return token, nil
}

// CheckGEECredential tests project access with a constant expression. The
// service account and short-lived OAuth token stay inside the centre.
func (s *Service) CheckGEECredential(ctx context.Context, id int64) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	account, project, err := s.geeAccount(ctx, id)
	if err != nil {
		return "", err
	}
	client, err := s.geeHTTPClient()
	if err != nil {
		return "", err
	}
	defer client.CloseIdleConnections()
	token, err := geeAccessToken(ctx, account, client)
	if err != nil {
		return "", err
	}

	const expression = `{"expression":{"result":"0","values":{"0":{"constantValue":1}}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		earthEngineURL+"/v1/projects/"+project+"/value:compute", strings.NewReader(expression))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	token.SetAuthHeader(req)
	resp, err := client.Do(req)
	if err != nil {
		return "", errors.New("GEE connection check failed")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return "", errors.New("GEE rejected project access; check project registration, API enablement and service account permissions")
	case http.StatusOK:
		var reply struct {
			Result int `json:"result"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&reply) == nil && reply.Result == 1 {
			return project, nil
		}
	}
	return "", errors.New("GEE connection check returned an unexpected response")
}

package central

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestGEECredentialIsSealedAndChecksTheConfiguredProject(t *testing.T) {
	const email = "fixture@example-project.iam.gserviceaccount.com"
	ctx := t.Context()
	store := testStore(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyBytes, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyBytes})
	document, err := json.Marshal(map[string]string{
		"type": "service_account", "project_id": "example-project", "client_email": email,
		"private_key": string(keyPEM), "token_uri": "https://example.invalid/ignored",
	})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := store.ImportGEECredential(ctx, "GEE", bytes.NewReader(document))
	if err != nil {
		t.Fatal(err)
	}
	again, err := store.ImportGEECredential(ctx, "gee", bytes.NewReader(document))
	if err != nil || again.ID != saved.ID || again.UpdatedAt != saved.UpdatedAt {
		t.Fatalf("rerunning the import changed the existing credential: %+v, %v", again, err)
	}
	if _, err := store.ImportGEECredential(ctx, "GEE", strings.NewReader(`{"type":"service_account"}`)); err == nil {
		t.Fatal("the import must reject a different key using an existing alias")
	}
	var sealed []byte
	if err := store.db.QueryRowContext(ctx, "SELECT encrypted_secret FROM credentials WHERE id=?", saved.ID).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte(email)) || bytes.Contains(sealed, []byte("PRIVATE KEY")) {
		t.Fatal("a service account key was stored in plaintext")
	}
	pools, err := store.Pools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	serialized, err := json.Marshal(pools)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(serialized, []byte(email)) || bytes.Contains(serialized, []byte("PRIVATE KEY")) {
		t.Fatal("credential list contains service account data")
	}

	project := "example-project"
	checkResponse := http.StatusOK
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost {
			t.Errorf("expected a POST, got %s", req.Method)
		}
		status, body := http.StatusOK, ""
		switch req.URL.String() {
		case googleTokenURL:
			if err := req.ParseForm(); err != nil {
				return nil, err
			}
			assertion := strings.Split(req.Form.Get("assertion"), ".")
			if len(assertion) != 3 {
				return nil, fmt.Errorf("invalid JWT shape")
			}
			jwtBody, err := base64.RawURLEncoding.DecodeString(assertion[1])
			if err != nil {
				return nil, err
			}
			var claims map[string]any
			if err := json.Unmarshal(jwtBody, &claims); err != nil {
				return nil, err
			}
			if claims["iss"] != email || claims["aud"] != googleTokenURL || claims["scope"] != geeReadOnlyScope {
				t.Error("incorrect OAuth issuer, audience or scope")
			}
			body = `{"access_token":"fixture-google-oauth","token_type":"Bearer","expires_in":3600}`
		case "https://earthengine.googleapis.com/v1/projects/" + project + "/value:compute":
			if req.Header.Get("Authorization") != "Bearer fixture-google-oauth" {
				t.Error("missing OAuth access token on project check")
			}
			status, body = checkResponse, `{"result":1}`
			if status == http.StatusForbidden {
				body = `{"error":{"message":"fixture-internal-provider-detail"}}`
			}
		default:
			return nil, fmt.Errorf("unexpected GEE upstream host or path")
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	service := NewService(store, client)
	const proxy = "socks5://127.0.0.1:17980"
	t.Setenv("SATELLITE_GEE_PROXY", proxy)
	service.clientFactory = func(configured *url.URL) *http.Client {
		if configured == nil || configured.String() != proxy {
			t.Fatal("GEE check ignored its dedicated proxy")
		}
		copy := *client
		return &copy
	}
	if actual, err := service.CheckGEECredential(ctx, saved.ID); actual != project || err != nil {
		t.Fatalf("default GEE project: %q, %v", actual, err)
	}

	project = "earth-engine-fixture"
	spec := CredentialSpec{ID: saved.ID, Alias: "GEE", Kind: geeCredentialKind, Enabled: true, ProjectID: &project}
	if item, err := store.UpsertCredential(ctx, spec); err != nil || item.ProjectID != project {
		t.Fatalf("could not update project while keeping the key: %+v, %v", item, err)
	}
	if actual, err := service.CheckGEECredential(ctx, saved.ID); actual != project || err != nil {
		t.Fatalf("explicit GEE project: %q, %v", actual, err)
	}
	checkResponse = http.StatusForbidden
	if _, err := service.CheckGEECredential(ctx, saved.ID); err == nil || strings.Contains(err.Error(), "fixture-internal-provider-detail") {
		t.Fatalf("GEE denial must return a sanitized error: %v", err)
	}
}

func TestGEECredentialsRejectNonServiceAccountDocumentsAndInvalidKeys(t *testing.T) {
	for _, raw := range []string{
		`{"type":"authorized_user","refresh_token":"test-only"}`,
		`{"type":"service_account","project_id":"example-project","client_email":"fixture@example-project.iam.gserviceaccount.com","private_key":"invalid"}`,
	} {
		if err := ValidateSecret(geeCredentialKind, Secret{ServiceAccountJSON: raw}); err == nil {
			t.Fatal("accepted an invalid GEE credential")
		}
	}
	store := testStore(t)
	project := "example-project/other"
	_, err := store.UpsertCredential(t.Context(), CredentialSpec{Alias: "GEE", Kind: geeCredentialKind, Enabled: true, ProjectID: &project})
	if err == nil || err.Error() != "invalid Google Cloud project ID or number" {
		t.Fatalf("invalid project path was not rejected: %v", err)
	}
}

func TestGoogleServiceMonitorValidatesUnauthenticatedResponses(t *testing.T) {
	service := NewService(nil)
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "" {
			t.Error("reachability probe sent credentials")
		}
		status, body := http.StatusUnauthorized, `{"error":{"status":"UNAUTHENTICATED"}}`
		if req.URL.String() == googleTokenURL {
			if err := req.ParseForm(); err != nil {
				return nil, err
			}
			if req.Method != http.MethodPost || req.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || req.Form.Has("assertion") {
				t.Error("unexpected OAuth reachability probe")
			}
			status, body = http.StatusBadRequest, `{"error":"invalid_request"}`
		} else if req.URL.Host != "earthengine.googleapis.com" || req.Method != http.MethodGet {
			t.Error("unexpected Earth Engine reachability probe")
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	service.collectGoogleServices(t.Context(), client)
	samples := service.GoogleServiceSamples()
	if len(samples) != 2 || samples[0].ServiceID != "google-oauth" || samples[1].ServiceID != "earth-engine" {
		t.Fatalf("unexpected samples: %+v", samples)
	}
	for _, sample := range samples {
		if sample.State != "ok" || sample.CheckedAt.IsZero() {
			t.Fatalf("did not accept the expected access response: %+v", sample)
		}
	}
	client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == googleTokenURL {
			return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`{"error":"blocked"}`))}, nil
		}
		return nil, context.DeadlineExceeded
	})
	service.collectGoogleServices(t.Context(), client)
	samples = service.GoogleServiceSamples()
	if samples[0].State != "unexpected_response" || samples[0].HTTPStatus != http.StatusBadRequest || samples[1].State != "timeout" {
		t.Fatalf("probes did not report separate failures: %+v", samples)
	}
}

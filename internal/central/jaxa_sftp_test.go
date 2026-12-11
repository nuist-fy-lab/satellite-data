package central

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

func TestJAXASFTPDownloadThroughProxy(t *testing.T) {
	const content = "sample EarthCARE content"
	filename := filepath.Join(t.TempDir(), "sample.h5")
	if err := os.WriteFile(filename, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	hostSigner, _ := testSSHKey(t)
	userSigner, userKey := testSSHKey(t)
	sshServer := &ssh.ServerConfig{PublicKeyCallback: func(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if meta.User() == "gportal-user" && bytes.Equal(key.Marshal(), userSigner.PublicKey().Marshal()) {
			return nil, nil
		}
		return nil, errors.New("invalid test identity")
	}}
	sshServer.AddHostKey(hostSigner)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != jaxaSFTPAddress {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		conn, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack test proxy: %v", err)
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := buffered.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			t.Errorf("write test proxy response: %v", err)
			return
		}
		if err := buffered.Flush(); err != nil {
			t.Errorf("flush test proxy response: %v", err)
			return
		}
		connection, channels, requests, err := ssh.NewServerConn(conn, sshServer)
		if err != nil {
			t.Errorf("start test SSH service: %v", err)
			return
		}
		defer connection.Close()
		go ssh.DiscardRequests(requests)
		channel, ok := <-channels
		if !ok || channel.ChannelType() != "session" {
			t.Error("test SSH session not opened")
			return
		}
		session, requests, err := channel.Accept()
		if err != nil {
			t.Errorf("accept test SSH session: %v", err)
			return
		}
		request := <-requests
		if request == nil || request.Type != "subsystem" {
			t.Error("test SFTP subsystem not requested")
			return
		}
		_ = request.Reply(true, nil)
		files, err := sftp.NewServer(session, sftp.ReadOnly())
		if err != nil {
			t.Errorf("start test SFTP service: %v", err)
			return
		}
		defer files.Close()
		if err := files.Serve(); err != nil && !errors.Is(err, io.EOF) {
			t.Errorf("test SFTP service: %v", err)
		}
	}))
	defer server.Close()
	proxyURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	secret := Secret{Username: "gportal-user", SSHPrivateKey: userKey}
	config, err := jaxaSSHConfig(secret)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.HostKeyCallback(jaxaSFTPAddress, nil, hostSigner.PublicKey()); err == nil {
		t.Fatal("unrecognized production host key was accepted")
	}
	config.HostKeyCallback = ssh.FixedHostKey(hostSigner.PublicKey())
	service := NewService(testStore(t))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/v1/fetch", nil)
	var transferred int
	service.fetchJAXA(w, r, &url.URL{Host: sourceaccess.JAXASFTPHost, Path: filename},
		route{jaxa: &jaxaRoute{config: config, proxy: proxyURL}}, func(n int) { transferred += n },
		func() { t.Error("unexpected JAXA egress error") })
	if w.Code != http.StatusOK || w.Body.String() != content || transferred != len(content) || w.Header().Get("ETag") != "" {
		t.Fatalf("unexpected SFTP download: status=%d body=%q bytes=%d", w.Code, w.Body.String(), transferred)
	}
}

func TestEarthCAREGatewaySeparatesDistributorCredentials(t *testing.T) {
	store := testStore(t)
	addAccount(t, store, "earthcare", "earthcare", Secret{Token: "sample-maap-token"})
	service := NewService(store)
	handler := service.Gateway()
	status := func(maap, jaxa bool) {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/access/status", nil))
		var result struct {
			Providers map[string]bool `json:"providers"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if !result.Providers["earthcare"] || result.Providers[sourceaccess.MAAPAccessKey] != maap || result.Providers[sourceaccess.JAXAAccessKey] != jaxa {
			t.Fatalf("unexpected distributor readiness: %+v", result.Providers)
		}
	}
	status(true, false)

	const target = "/product/Standard/EarthCARE/MSI/1B.MSI_NOM/vC/2026/11/30/ECA_E_MSI_NOM_1BS_20261130T0006_20261130T0017_14238C_vCa.h5"
	for _, tc := range []struct {
		locator string
		status  int
	}{
		{"sftp://" + sourceaccess.JAXASFTPHost + target, http.StatusUnauthorized},
		{"https://" + sourceaccess.JAXASFTPHost + target, http.StatusBadRequest},
		{"sftp://" + sourceaccess.JAXASFTPHost + "/private/other.h5", http.StatusBadRequest},
	} {
		payload, err := json.Marshal(map[string]string{"source_id": "earthcare", "url": tc.locator})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/fetch", bytes.NewReader(payload)))
		if w.Code != tc.status {
			t.Fatalf("unexpected status %d for %s: %s", w.Code, tc.locator, strings.TrimSpace(w.Body.String()))
		}
	}

	_, userKey := testSSHKey(t)
	credential, err := store.UpsertCredential(t.Context(), CredentialSpec{
		Alias: "G-Portal", Kind: "jaxa", Enabled: true, Secret: Secret{Username: "gportal-user", SSHPrivateKey: userKey},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.UpsertAccount(t.Context(), AccountSpec{Alias: "G-Portal", SourceID: "earthcare", CredentialID: &credential.ID, ProxyMode: "direct", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	status(true, true)
	maap, err := service.resolveFetch(t.Context(), "earthcare", nil, nil, "catalog.maap.eo.esa.int")
	if err != nil || maap.credentialKind != "earthcare" {
		t.Fatalf("expected MAAP credential, got kind %s: %v", maap.credentialKind, err)
	}
}

func testSSHKey(t *testing.T) (ssh.Signer, string) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(key, "test")
	if err != nil {
		t.Fatal(err)
	}
	return signer, string(pem.EncodeToMemory(block))
}

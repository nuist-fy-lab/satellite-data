package central

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/net/proxy"
)

const jaxaSFTPAddress = sourceaccess.JAXASFTPHost + ":22"

var jaxaUsername = regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,128}$`)

type jaxaRoute struct {
	config *ssh.ClientConfig
	proxy  *url.URL
}

func jaxaSSHConfig(secret Secret) (*ssh.ClientConfig, error) {
	username := strings.TrimSpace(secret.Username)
	key := strings.TrimSpace(secret.SSHPrivateKey)
	if !jaxaUsername.MatchString(username) || len(key) == 0 || len(key) > 65536 ||
		secret != (Secret{Username: secret.Username, SSHPrivateKey: secret.SSHPrivateKey}) {
		return nil, errors.New("JAXA G-Portal requires the username and SSH private key")
	}
	signer, err := ssh.ParsePrivateKey([]byte(key + "\n"))
	if err != nil {
		return nil, errors.New("JAXA G-Portal requires a valid SSH private key without a passphrase")
	}
	return &ssh.ClientConfig{User: username, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: jaxaHostKey}, nil
}

func jaxaHostKey(_ string, _ net.Addr, key ssh.PublicKey) error {
	// Host fingerprints published in G-Portal notice 1514.
	switch ssh.FingerprintSHA256(key) {
	case "SHA256:R4U9CMPo2RaB0ODvAxxUoyzVB7Fc0O3cPJIUclSp+rw",
		"SHA256:pYLmuMNFi9tQYRAZLXERRuyOszorS0qJQEE/u4Co+xM":
		return nil
	default:
		return errors.New("JAXA SFTP host key does not match published fingerprints")
	}
}

func dialJAXA(ctx context.Context, proxyURL *url.URL) (net.Conn, error) {
	dialer := &net.Dialer{KeepAlive: 30 * time.Second}
	if proxyURL == nil || proxyURL.Scheme == "" {
		return dialer.DialContext(ctx, "tcp", jaxaSFTPAddress)
	}
	switch proxyURL.Scheme {
	case "socks5", "socks5h":
		dial, err := proxy.FromURL(proxyURL, dialer)
		if err != nil {
			return nil, err
		}
		return dial.(proxy.ContextDialer).DialContext(ctx, "tcp", jaxaSFTPAddress)
	case "http", "https":
		return connectJAXAProxy(ctx, proxyURL, dialer)
	default:
		return nil, errors.New("unsupported JAXA SFTP proxy scheme")
	}
}

type bufferedSSHConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c bufferedSSHConn) Read(buffer []byte) (int, error) { return c.reader.Read(buffer) }

func connectJAXAProxy(ctx context.Context, u *url.URL, dialer *net.Dialer) (net.Conn, error) {
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(u.Hostname(), port))
	if err != nil {
		return nil, err
	}
	raw := conn
	ok := false
	defer func() {
		if !ok {
			raw.Close()
		}
	}()
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer stop()
	if u.Scheme == "https" {
		client := tls.Client(raw, &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12})
		if err := client.HandshakeContext(ctx); err != nil {
			return nil, err
		}
		conn = client
	}
	req := &http.Request{Method: http.MethodConnect, Host: jaxaSFTPAddress, URL: &url.URL{Opaque: jaxaSFTPAddress},
		Header: make(http.Header)}
	if u.User != nil {
		password, _ := u.User.Password()
		req.SetBasicAuth(u.User.Username(), password)
		req.Header.Set("Proxy-Authorization", req.Header.Get("Authorization"))
		req.Header.Del("Authorization")
	}
	if err := req.Write(conn); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, req)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, errors.New("proxy rejected connection to JAXA SFTP")
	}
	ok = true
	return bufferedSSHConn{Conn: conn, reader: reader}, nil
}

func (s *Service) fetchJAXA(w http.ResponseWriter, r *http.Request, u *url.URL, route route, recordBytes func(int), markEgressFailure func()) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	upstreamFailed := func() {
		if r.Context().Err() == nil {
			markEgressFailure()
			s.Store.markProxyFailure(context.WithoutCancel(r.Context()), route)
		}
		http.Error(w, "JAXA G-Portal SFTP connection failed", http.StatusBadGateway)
	}
	conn, err := dialJAXA(ctx, route.jaxa.proxy)
	if err != nil {
		upstreamFailed()
		return
	}
	defer conn.Close()
	stop := context.AfterFunc(r.Context(), func() { conn.Close() })
	defer stop()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	sshConn, channels, requests, err := ssh.NewClientConn(conn, jaxaSFTPAddress, route.jaxa.config)
	if err != nil {
		if strings.Contains(err.Error(), "ssh: unable to authenticate,") {
			s.Store.markResult(context.WithoutCancel(r.Context()), route, false)
			http.Error(w, "JAXA G-Portal rejected the SSH key", http.StatusUnauthorized)
			return
		}
		upstreamFailed()
		return
	}
	sshClient := ssh.NewClient(sshConn, channels, requests)
	defer sshClient.Close()
	files, err := sftp.NewClient(sshClient, sftp.UseFstat(true))
	if err != nil {
		upstreamFailed()
		return
	}
	defer files.Close()
	file, err := files.Open(u.Path)
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			http.Error(w, "JAXA G-Portal file not found", http.StatusNotFound)
		case errors.Is(err, fs.ErrPermission):
			http.Error(w, "JAXA G-Portal denied access to this file", http.StatusForbidden)
		default:
			upstreamFailed()
		}
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		upstreamFailed()
		return
	}
	_ = conn.SetDeadline(time.Time{})
	diagnostics := newTransferDiagnostics("earthcare", u.Hostname(), path.Base(u.Path), "")
	diagnostics.trace().GotConn(httptrace.GotConnInfo{Conn: conn})
	defer diagnostics.start(r.Context())()
	// SFTP exposes byte count and mtime, but neither is a strong validator
	// for resuming a partially downloaded file after reconnecting.
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.Header().Set("Last-Modified", info.ModTime().UTC().Format(http.TimeFormat))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	count, err := file.WriteTo(diagnostics.writer(w, recordBytes))
	if err != nil || count != info.Size() {
		if r.Context().Err() == nil {
			markEgressFailure()
		}
		panic(http.ErrAbortHandler)
	}
	s.Store.markResult(context.WithoutCancel(r.Context()), route, true)
}

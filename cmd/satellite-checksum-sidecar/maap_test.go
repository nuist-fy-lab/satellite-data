package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/transfer"
	"github.com/nuist-fy-lab/satellite-data/internal/earthcarearchive"
)

func TestMAAPCheckpointSurvivesUnavailableControl(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "EarthCARE", "MAAP")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	contents := make([]byte, 64)
	copy(contents, "\x89HDF\r\n\x1a\n\x02\x08\x08\x00")
	binary.LittleEndian.PutUint64(contents[28:36], 64)
	sum := sha256.Sum256(contents)
	file := func(name string, data []byte) earthcarearchive.AuditFile {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		stat, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return earthcarearchive.AuditFile{Path: path, Size: stat.Size(), MtimeNS: stat.ModTime().UnixNano(), Asset: "opaque"}
	}
	bad := file("bad.h5", make([]byte, 64))
	other := file("also-good.h5", contents)
	good := file("good.h5", contents)
	var posts, gets atomic.Int32
	socket, err := os.MkdirTemp("/tmp", "sat-maap-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(socket)
	name := filepath.Join(socket, "event.sock")
	listener, err := net.Listen("unix", name)
	if err != nil {
		t.Fatal(err)
	}
	server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/maap-audit" {
			t.Errorf("path %s", r.URL.Path)
		}
		if r.Method == http.MethodGet {
			page := earthcarearchive.AuditPage{Root: root}
			after := r.URL.Query().Get("after")
			switch gets.Add(1) {
			case 1:
				page.Files = []earthcarearchive.AuditFile{other, good}
				page.Next = good.Path
			case 2:
				if after != good.Path {
					t.Errorf("lost cursor: %q", after)
				}
			case 3:
				if after != "" {
					t.Error("failed file was skipped on wraparound")
				}
				page.Files = []earthcarearchive.AuditFile{bad}
				page.Next = bad.Path
			}
			_ = json.NewEncoder(w).Encode(page)
			return
		}
		var f earthcarearchive.AuditFile
		if err := json.NewDecoder(r.Body).Decode(&f); err != nil || f.SHA256 != hex.EncodeToString(sum[:]) || (f.Path != good.Path && f.Path != other.Path) || f.Proof == nil || f.Proof.SHA256 != f.SHA256 || f.Asset != good.Asset {
			t.Errorf("invalid receipt %+v %v", f, err)
		}
		if posts.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	open := func() *sidecar {
		db, err := sql.Open("sqlite", filepath.Join(root, "audit.db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(schema); err != nil {
			t.Fatal(err)
		}
		return &sidecar{state: db, archive: unixClient(name), workers: 2, pacer: transfer.NewArchivePacer(8 << 20)}
	}
	s := open()
	if err := s.auditMAAP(t.Context(), time.Now().Add(time.Second)); err == nil {
		t.Fatal("missing delivery error")
	}
	s.state.Close()
	s.archive.CloseIdleConnections()
	if err := os.Remove(other.Path); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(good.Path); err != nil {
		t.Fatal(err)
	}
	s = open()
	defer s.state.Close()
	defer s.archive.CloseIdleConnections()
	for range 2 {
		if err := s.auditMAAP(t.Context(), time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if posts.Load() != 3 || gets.Load() != 4 {
		t.Fatalf("posts=%d gets=%d", posts.Load(), gets.Load())
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.auditMAAP(ctx, time.Now().Add(time.Second)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
}

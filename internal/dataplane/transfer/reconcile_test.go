package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/auth"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
)

func TestArchiveCheckRequiresMatchingBytesAndStableFile(t *testing.T) {
	archive := t.TempDir()
	task := model.Task{TaskSpec: model.TaskSpec{Name: "granule.h5", RelativeDir: "ACM_CAP_2B/20261210"}}
	file := filepath.Join(archive, task.RelativeDir, task.Name)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	local := []byte("example archive bytes")
	task.Size = int64(len(local))
	for _, test := range []struct {
		name    string
		body    []byte
		replace bool
		accept  bool
	}{
		{name: "match", body: local, accept: true},
		{name: "different with the same size", body: bytes.Repeat([]byte{'!'}, len(local))},
		{name: "short response", body: local[:len(local)-1]},
		{name: "archive replaced", body: local, replace: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := os.WriteFile(file, local, 0600); err != nil {
				t.Fatal(err)
			}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.Header.Get("Range") != "" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if test.replace {
					if err := os.Rename(file, file+".previous"); err != nil {
						t.Error(err)
					}
					if err := os.WriteFile(file, local, 0600); err != nil {
						t.Error(err)
					}
				}
				_, _ = w.Write(test.body)
			}))
			defer server.Close()
			task.URL = server.URL
			var received int64
			result, err := ReconcileArchive(t.Context(), task, archive, ArchiveCheck{
				Resolve:    func(context.Context) (*HTTP, auth.Authorizer, error) { return NewHTTP(server.Client()), nil, nil },
				OnProgress: func(n int64) { received += n },
			})
			if test.accept {
				if err != nil || result.Path != file || result.Size != task.Size || result.SHA256 != fmt.Sprintf("%x", sha256.Sum256(local)) || received != task.Size {
					t.Fatalf("archive result=%+v err=%v upstream bytes=%d", result, err, received)
				}
			} else {
				var integrity *IntegrityError
				if !errors.As(err, &integrity) || result.Path != "" {
					t.Fatalf("unverified archive accepted: %+v err=%v", result, err)
				}
			}
			actual, err := os.ReadFile(file)
			if err != nil || !bytes.Equal(actual, local) {
				t.Fatalf("archive modified: %q err=%v", actual, err)
			}
		})
	}
}

func TestArchiveCheckReusesProofOnlyAfterHashingLocalFile(t *testing.T) {
	archive := t.TempDir()
	const relative = "ACM_CAP_2B/20261210"
	path := filepath.Join(archive, relative, "asset.h5")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	contents := []byte("observed data")
	if err := os.WriteFile(path, contents, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	task := model.Task{TaskSpec: model.TaskSpec{Name: "asset.h5", RelativeDir: relative, Size: info.Size(), URL: "https://example.test/asset.h5"}}
	digest := fmt.Sprintf("%x", sha256.Sum256(contents))
	check := ArchiveCheck{
		LookupSHA256: func(_ context.Context, file string, mtimeNS int64) (string, error) {
			if file != path || mtimeNS != info.ModTime().UnixNano() {
				t.Fatalf("proof lookup for %q with mtime %d", file, mtimeNS)
			}
			return digest, nil
		},
		Resolve: func(context.Context) (*HTTP, auth.Authorizer, error) {
			t.Fatal("resolved an upstream route despite recorded proof")
			return nil, nil, nil
		},
		OnProgress: func(int64) { t.Fatal("counted local hashing as network traffic") },
	}
	if result, err := ReconcileArchive(t.Context(), task, archive, check); err != nil || result.SHA256 != digest {
		t.Fatalf("local proof: %+v err=%v", result, err)
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte{'!'}, len(contents)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	var integrity *IntegrityError
	if result, err := ReconcileArchive(t.Context(), task, archive, check); !errors.As(err, &integrity) || result.Path != "" {
		t.Fatalf("stale proof approved changed bytes: %+v err=%v", result, err)
	}
}

func TestArchiveCheckStopsReadingAtFirstMismatch(t *testing.T) {
	archive := t.TempDir()
	const relative = "ACM_CAP_2B/20261210"
	file := "asset.h5"
	const size = 1 << 20
	path := filepath.Join(archive, relative, file)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(size))
		_, _ = w.Write([]byte("first mismatch"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	task := model.Task{TaskSpec: model.TaskSpec{Name: file, RelativeDir: relative, Size: size, URL: server.URL}}
	var received int64
	result, err := ReconcileArchive(ctx, task, archive, ArchiveCheck{
		Resolve:    func(context.Context) (*HTTP, auth.Authorizer, error) { return NewHTTP(server.Client()), nil, nil },
		OnProgress: func(n int64) { received += n },
	})
	var integrity *IntegrityError
	if !errors.As(err, &integrity) || result.Path != "" || received != int64(len("first mismatch")) {
		t.Fatalf("result=%+v err=%v upstream bytes=%d", result, err, received)
	}
}

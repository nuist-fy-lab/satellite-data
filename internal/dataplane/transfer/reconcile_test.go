package transfer

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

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
			result, err := NewHTTP(server.Client()).ReconcileArchive(t.Context(), task, archive, nil)
			if test.accept {
				if err != nil || result.Path != file || result.Size != task.Size || result.SHA256 != fmt.Sprintf("%x", sha256.Sum256(local)) {
					t.Fatalf("archive result=%+v err=%v", result, err)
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

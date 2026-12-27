package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/archivepublish"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
)

func TestSafeRelativeDir(t *testing.T) {
	for _, value := range []string{"goes/2026/09/24", "modis/Terra"} {
		if _, err := safeRelativeDir(value); err != nil {
			t.Fatalf("safe path %q rejected: %v", value, err)
		}
	}
	for _, value := range []string{"", ".", "..", "../escape", "/absolute"} {
		if _, err := safeRelativeDir(value); err == nil {
			t.Fatalf("unsafe path %q accepted", value)
		}
	}
}

func TestParseContentRange(t *testing.T) {
	start, end, total, ok := parseContentRange("bytes 100-199/1000")
	if !ok || start != 100 || end != 199 || total != 1000 {
		t.Fatalf("unexpected range %d-%d/%d ok=%v", start, end, total, ok)
	}
}

func TestCopyVerifiedFileRejectsChangedSource(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "staging")
	if err := os.WriteFile(source, []byte("verified"), 0o600); err != nil {
		t.Fatal(err)
	}
	digest, err := fileSHA256(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("modified"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = copyVerifiedFile(source, filepath.Join(root, "archive.tmp"), digest, false)
	if err == nil || err.Error() != "archive copy SHA-256 mismatch" {
		t.Fatalf("same-size changed input accepted: %v", err)
	}
}

func TestAllProvidersIgnoreCatalogByteCountAsIntegrityEvidence(t *testing.T) {
	const body = "downloaded MODIS cloud granule"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"modis-object"`)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()

	for _, source := range []string{"modis", "viirs", "goes", "earthcare", "era5", "himawari"} {
		t.Run(source, func(t *testing.T) {
			root := t.TempDir()
			task := model.Task{ID: 1, TaskSpec: model.TaskSpec{
				SourceID: source, Name: "cloud.hdf", URL: server.URL,
				RelativeDir: "Aqua/MODIS/L2/2023/01/01", Size: int64(len(body) + 1024),
			}}
			result, err := NewHTTP(server.Client()).Download(context.Background(), task, root, nil)
			if err != nil || result.Size != int64(len(body)) {
				t.Fatalf("transfer result=%+v err=%v", result, err)
			}
			if source == "earthcare" && archivepublish.LocalProof(result.Path) == nil {
				t.Fatal("lost streamed checksum")
			}
			task.StagingPath = result.Path
			archive := filepath.Join(root, "archive")
			if err := os.MkdirAll(archive, 0o750); err != nil {
				t.Fatal(err)
			}
			promoted, err := Promote(task, archive)
			if err != nil || promoted.Size != int64(len(body)) {
				t.Fatalf("archive result=%+v err=%v", promoted, err)
			}
			if source == "earthcare" {
				if proof := archivepublish.LocalProof(promoted.Path); proof == nil || proof.SHA256 != promoted.SHA256 {
					t.Fatal("lost published checksum")
				}
				checks := []OfficialChecksum{{Algorithm: "SHA-256", Value: promoted.SHA256}}
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				if _, err := VerifyArchivedFileWithPacer(ctx, promoted.Path, checks, NewArchivePacer(1)); err != nil {
					t.Fatalf("cached SHA required another read: %v", err)
				}
				checks[0].Value = "wrong"
				if _, err := VerifyArchivedFile(promoted.Path, checks, 0); err == nil {
					t.Fatal("ignored official SHA mismatch")
				}
			}
		})
	}
}

func TestRecoveredDownloadIsVerifiedBeforeArchiving(t *testing.T) {
	requests := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("ETag", `"stable-object"`)
		_, _ = w.Write([]byte("valid content"))
	}))
	defer server.Close()
	task := model.Task{ID: 2, TaskSpec: model.TaskSpec{
		SourceID: "goes", Name: "file.nc", URL: server.URL, RelativeDir: "goes/2026/09/24", Size: 900,
	}}
	root := t.TempDir()
	archive := t.TempDir()
	client := NewHTTP(server.Client())
	first, err := client.Download(context.Background(), task, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if recovered, err := client.Download(context.Background(), task, root, nil); err != nil || recovered != first || requests != 1 {
		t.Fatalf("completed staging should be reused: result=%+v requests=%d err=%v", recovered, requests, err)
	}
	if err := os.WriteFile(first.Path, []byte("other content"), 0o600); err != nil {
		t.Fatal(err)
	}
	recovered, err := client.Download(context.Background(), task, root, nil)
	if err != nil || recovered != first || requests != 1 {
		t.Fatalf("expected recovery to leave the checksum to promotion: result=%+v requests=%d err=%v", recovered, requests, err)
	}
	task.StagingPath = recovered.Path
	var integrity *IntegrityError
	if _, err := Promote(task, archive); !errors.As(err, &integrity) {
		t.Fatalf("same-size corruption must fail before publication: %v", err)
	}
	if _, err := os.Stat(filepath.Join(archive, task.RelativeDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("validation failure modified the archive: %v", err)
	}
	if err := RemoveStaging(task.ID, task.StagingPath); err != nil {
		t.Fatal(err)
	}
	second, err := client.Download(context.Background(), task, root, nil)
	if err != nil || requests != 2 {
		t.Fatalf("discarded staging must be redownloaded: requests=%d err=%v", requests, err)
	}
	task.StagingPath = second.Path
	promoted, err := Promote(task, archive)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(promoted.Path)
	if err != nil || string(data) != "valid content" {
		t.Fatalf("archived content=%q err=%v", data, err)
	}
}

func TestTransferRejectsTruncatedHTTPResponseRegardlessOfCatalogMetadata(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "900")
		_, _ = w.Write([]byte("content"))
	}))
	defer server.Close()
	task := model.Task{ID: 2, TaskSpec: model.TaskSpec{
		SourceID: "goes", Name: "file.nc", URL: server.URL, Size: 7,
	}}
	_, err := NewHTTP(server.Client()).Download(context.Background(), task, t.TempDir(), nil)
	if err == nil {
		t.Fatal("truncated HTTP response was accepted")
	}
}

func TestPromoteDoesNotReplaceDifferentArchiveContent(t *testing.T) {
	root := t.TempDir()
	staging := filepath.Join(root, "staging")
	if err := os.WriteFile(staging, []byte("new content"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(root, "archive")
	target := filepath.Join(archive, "AUX_JSG_1D", "20260924", "file.h5")
	if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("old content"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := model.Task{ID: 1, TaskSpec: model.TaskSpec{Name: "file.h5", RelativeDir: "AUX_JSG_1D/20260924"}, StagingPath: staging}
	_, err := Promote(task, archive)
	var collision *CollisionError
	if !errors.As(err, &collision) {
		t.Fatalf("expected archive collision, got %v", err)
	}
	content, err := os.ReadFile(target)
	if err != nil || string(content) != "old content" {
		t.Fatalf("existing archive changed: %q (%v)", content, err)
	}
	if _, err := os.Stat(staging); err != nil {
		t.Fatalf("staging file lost on collision: %v", err)
	}
}

func TestPromoteReusesMatchingArchiveContent(t *testing.T) {
	root := t.TempDir()
	staging := filepath.Join(root, "staging")
	if err := os.WriteFile(staging, []byte("same content"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(root, "archive")
	target := filepath.Join(archive, "CDS", "dataset", "job-1", "file.nc")
	if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("same content"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := model.Task{ID: 2, TaskSpec: model.TaskSpec{Name: "file.nc", RelativeDir: "CDS/dataset/job-1"}, StagingPath: staging}
	result, err := Promote(task, archive)
	if err != nil || result.Path != target {
		t.Fatalf("matching archive not reused: %+v (%v)", result, err)
	}
	if _, err := os.Stat(staging); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging file not removed: %v", err)
	}
}

func TestPromoteRejectsArchiveDirectorySymlink(t *testing.T) {
	root := t.TempDir()
	archive := filepath.Join(root, "archive")
	outside := filepath.Join(root, "outside")
	for _, dir := range []string{archive, outside} {
		if err := os.Mkdir(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(archive, "AUX_JSG_1D")); err != nil {
		t.Fatal(err)
	}
	staging := filepath.Join(root, "staging")
	if err := os.WriteFile(staging, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := model.Task{ID: 3, TaskSpec: model.TaskSpec{Name: "file.h5", RelativeDir: "AUX_JSG_1D/20260924"}, StagingPath: staging}
	if _, err := Promote(task, archive); err == nil {
		t.Fatal("archive path traversed directory symlink")
	}
	if _, err := os.Stat(filepath.Join(outside, "20260924")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wrote outside archive root: %v", err)
	}
}

func TestPromoteSharedArchiveCreatesGroupWritableFiles(t *testing.T) {
	root := t.TempDir()
	archive := filepath.Join(root, "archive")
	if err := os.Mkdir(archive, 0o770); err != nil {
		t.Fatal(err)
	}
	staging := filepath.Join(root, "staging")
	if err := os.WriteFile(staging, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := model.Task{ID: 4, TaskSpec: model.TaskSpec{Name: "file.nc", RelativeDir: "CDS/dataset/2026/09/28/job-1"}, StagingPath: staging}
	result, err := Promote(task, archive, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"CDS", "CDS/dataset", "CDS/dataset/2026/09/28/job-1"} {
		info, err := os.Stat(filepath.Join(archive, part))
		if err != nil || info.Mode().Perm() != 0o775 || info.Mode()&os.ModeSetgid == 0 {
			t.Fatalf("shared directory %s mode: %v (%v)", part, info, err)
		}
	}
	info, err := os.Stat(result.Path)
	if err != nil || info.Mode().Perm() != 0o664 {
		t.Fatalf("shared file mode: %v (%v)", info, err)
	}
}

func TestDownloadResumesOnlyMatchingObject(t *testing.T) {
	requests := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("ETag", `"original"`)
		w.Header().Set("Content-Length", "10")
		if requests == 1 {
			_, _ = w.Write([]byte("12345"))
			return
		}
		if r.Header.Get("Range") != "bytes=5-" || r.Header.Get("If-Range") != `"original"` {
			t.Errorf("unexpected resume headers: %v", r.Header)
		}
		w.Header().Set("Content-Range", "bytes 5-9/10")
		w.Header().Set("Content-Length", "5")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("67890"))
	}))
	defer server.Close()
	task := model.Task{ID: 42, TaskSpec: model.TaskSpec{
		SourceID: "goes", Name: "file.nc", URL: server.URL, RelativeDir: "goes/2026/09/24", Size: 10,
	}}
	root := t.TempDir()
	client := NewHTTP(server.Client())
	if _, err := client.Download(context.Background(), task, root, nil); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected interrupted first download, got %v", err)
	}
	result, err := client.Download(context.Background(), task, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(result.Path)
	if err != nil || string(data) != "1234567890" || requests != 2 {
		t.Fatalf("resumed content=%q requests=%d err=%v", data, requests, err)
	}
	task.StagingPath = result.Path
	if _, err := Promote(task, t.TempDir()); err != nil {
		t.Fatalf("digest must cover both the resumed prefix and new bytes: %v", err)
	}
}

func TestDownloadIdleTimeoutTracksProgressNotTotalDuration(t *testing.T) {
	const gap = 25 * time.Millisecond
	const idle = 200 * time.Millisecond
	body := bytes.Repeat([]byte{'x'}, 16)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			return
		}
		w.Header().Set("ETag", `"slow"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		for _, b := range body {
			_, _ = w.Write([]byte{b})
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			time.Sleep(gap)
		}
	}))
	defer server.Close()

	// This test measures idle time between body chunks. Establish the TLS
	// connection before starting the download's short idle watchdog.
	client := server.Client()
	warmup, err := client.Head(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	warmup.Body.Close()

	task := model.Task{ID: 43, TaskSpec: model.TaskSpec{SourceID: "goes", Name: "slow.nc", URL: server.URL, Size: int64(len(body))}}
	started := time.Now()
	result, err := NewHTTP(client, idle).Download(context.Background(), task, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Size != task.Size || time.Since(started) <= idle {
		t.Fatalf("downloaded size=%d want %d with total duration above %s", result.Size, task.Size, idle)
	}
}

func TestDownloadIdleTimeoutStopsStalledBody(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"stalled"`)
		w.Header().Set("Content-Length", "2")
		_, _ = w.Write([]byte("1"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		time.Sleep(80 * time.Millisecond)
		_, _ = w.Write([]byte("2"))
	}))
	defer server.Close()

	task := model.Task{ID: 44, TaskSpec: model.TaskSpec{SourceID: "goes", Name: "stalled.nc", URL: server.URL, Size: 2}}
	_, err := NewHTTP(server.Client(), 25*time.Millisecond).Download(context.Background(), task, t.TempDir(), nil)
	var idle *IdleTimeoutError
	if !errors.As(err, &idle) {
		t.Fatalf("error=%v want IdleTimeoutError", err)
	}
}

func TestDownloadLowThroughputRecyclesAndResumesPart(t *testing.T) {
	const total = 8 << 10
	payload := make([]byte, total)
	for i := range payload {
		payload[i] = byte(i)
	}
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt := requests.Add(1)
		w.Header().Set("ETag", `"slow-flow"`)
		w.Header().Set("Accept-Ranges", "bytes")
		start := 0
		if attempt == 1 {
			w.Header().Set("Content-Length", fmt.Sprint(total))
		} else {
			if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &start); err != nil || start <= 0 || start >= total {
				t.Errorf("invalid resume range %q", r.Header.Get("Range"))
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if r.Header.Get("If-Range") != `"slow-flow"` {
				t.Errorf("unexpected If-Range %q", r.Header.Get("If-Range"))
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, total-1, total))
			w.Header().Set("Content-Length", fmt.Sprint(total-start))
			w.WriteHeader(http.StatusPartialContent)
		}
		for offset := start; offset < total; offset += 512 {
			end := min(offset+512, total)
			if _, err := w.Write(payload[offset:end]); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}))
	defer server.Close()

	task := model.Task{ID: 45, Attempts: 1, TaskSpec: model.TaskSpec{
		SourceID: "goes",
		Name:     "slow-flow.nc",
		URL:      server.URL,
		Size:     total,
	}}
	root := t.TempDir()
	base := NewHTTP(server.Client())
	guarded := base.WithLowThroughput(LowThroughputPolicy{
		StartupGrace: 40 * time.Millisecond,
		Window:       40 * time.Millisecond,
		Sustain:      40 * time.Millisecond,
		Threshold:    func() int64 { return 128 << 10 },
	})
	_, err := guarded.Download(context.Background(), task, root, nil)
	var slow *LowThroughputError
	if !errors.As(err, &slow) {
		t.Fatalf("error=%v want LowThroughputError", err)
	}
	partPath := filepath.Join(root, "staging", "goes", "45", "slow-flow.nc.part")
	info, err := os.Stat(partPath)
	if err != nil || info.Size() <= 0 || info.Size() >= total {
		t.Fatalf("partial download size=%v err=%v", info, err)
	}

	task.Attempts++
	result, err := guarded.Download(context.Background(), task, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(result.Path)
	if err != nil || len(data) != total || requests.Load() != 2 {
		t.Fatalf("resumed bytes=%d requests=%d err=%v", len(data), requests.Load(), err)
	}
	for i := range data {
		if data[i] != payload[i] {
			t.Fatalf("resumed content differs at byte %d", i)
		}
	}
}

func TestDownloadRejectsUnidentifiedPart(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			t.Error("unidentified part must not be resumed")
		}
		w.Header().Set("ETag", `"current"`)
		_, _ = w.Write([]byte("new content"))
	}))
	defer server.Close()
	root := t.TempDir()
	dir := filepath.Join(root, "staging", "goes", "7")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file.nc.part"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := model.Task{ID: 7, TaskSpec: model.TaskSpec{SourceID: "goes", Name: "file.nc", URL: server.URL}}
	result, err := NewHTTP(server.Client()).Download(context.Background(), task, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(result.Path)
	if err != nil || string(data) != "new content" {
		t.Fatalf("fresh content=%q err=%v", data, err)
	}
}

func TestDownloadRejectsShortPartialRange(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-4/10")
		w.Header().Set("ETag", `"current"`)
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("12345"))
	}))
	defer server.Close()
	task := model.Task{ID: 3, TaskSpec: model.TaskSpec{SourceID: "goes", Name: "file.nc", URL: server.URL, Size: 10}}
	root := t.TempDir()
	_, err := NewHTTP(server.Client()).Download(context.Background(), task, root, nil)
	var integrity *IntegrityError
	if !errors.As(err, &integrity) {
		t.Fatalf("expected integrity error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "staging", "goes", "3", "file.nc.downloaded")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial file unexpectedly ready: %v", err)
	}
}

func TestPromoteRecoversRenamedArchiveBeforeDatabaseCommit(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("NFS archive rename is enabled on Linux")
	}
	root := t.TempDir()
	t.Setenv("SATELLITE_ARCHIVE_RENAME_LOCK_DIR", root)
	stage := filepath.Join(root, "stage.hdf")
	if err := os.WriteFile(stage, []byte("verified payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	original, err := os.Stat(stage)
	if err != nil {
		t.Fatal(err)
	}
	task := model.Task{ID: 1, TaskSpec: model.TaskSpec{Name: "scene.hdf", RelativeDir: "scenes"}, StagingPath: stage}
	first, err := Promote(task, root)
	if err != nil || !first.Renamed {
		t.Fatalf("first promotion: %+v: %v", first, err)
	}
	second, err := Promote(task, root)
	if err != nil || second != first {
		t.Fatalf("checkpoint recovery: %+v, want %+v: %v", second, first, err)
	}
	published, err := os.Stat(first.Path)
	if err != nil || !os.SameFile(original, published) {
		t.Fatalf("archive did not retain the verified inode: %v", err)
	}
}

func TestEarthCAREJPEGResponseAndStaging(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		if r.Header.Get("Range") != "" {
			w.WriteHeader(http.StatusPartialContent)
		}
		_, _ = w.Write([]byte{0xff, 0xd8, 0xff, 0xd9})
	}))
	defer server.Close()
	task := model.Task{ID: 1, TaskSpec: model.TaskSpec{SourceID: "earthcare", Name: "scene.h5", URL: server.URL, RelativeDir: "EarthCARE/MAAP"}}
	for _, size := range []int64{0, 128 << 20} {
		task.Size = size
		if _, err := NewHTTP(server.Client()).Download(t.Context(), task, t.TempDir(), nil); !errors.Is(err, sourceaccess.ErrEarthCAREExcluded) {
			t.Fatalf("size %d: %v", size, err)
		}
	}
	root := t.TempDir()
	task.StagingPath = filepath.Join(root, "staging")
	if err := os.WriteFile(task.StagingPath, []byte{0xff, 0xd8, 0xff, 0xd9}, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Promote(task, root); !errors.Is(err, sourceaccess.ErrEarthCAREExcluded) {
		t.Fatalf("mislabelled JPEG: %v", err)
	}
}

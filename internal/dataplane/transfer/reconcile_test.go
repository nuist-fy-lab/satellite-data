package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
)

func TestArchiveCheckAdoptsExistingFileWithoutAnOfficialStream(t *testing.T) {
	archive := t.TempDir()
	const relative = "ACM_CAP_2B/20261210"
	name := "asset.h5"
	path := filepath.Join(archive, relative, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	contents := make([]byte, 64)
	copy(contents, "\x89HDF\r\n\x1a\n\x02\x08\x08\x00")
	binary.LittleEndian.PutUint64(contents[28:36], uint64(len(contents)))
	task := model.Task{TaskSpec: model.TaskSpec{Name: name, RelativeDir: relative, Size: int64(len(contents)), URL: "https://example.test/asset.h5"}}
	for _, scenario := range []struct {
		name    string
		bytes   []byte
		replace bool
		valid   bool
	}{
		{name: "existing HDF5", bytes: contents, valid: true},
		{name: "same size wrong format", bytes: bytes.Repeat([]byte{'!'}, len(contents))},
		{name: "HDF5 truncated and padded to expected size", bytes: append(bytes.Clone(contents[:28]), make([]byte, len(contents)-28)...)},
		{name: "archive replaced", bytes: contents, replace: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			if err := os.WriteFile(path, scenario.bytes, 0600); err != nil {
				t.Fatal(err)
			}
			var observed int64
			result, err := ReconcileArchive(t.Context(), task, archive, ArchiveCheck{
				OnProgress: func(n int64) {
					observed += n
					if scenario.replace {
						if err := os.Rename(path, path+".previous"); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(path, scenario.bytes, 0600); err != nil {
							t.Fatal(err)
						}
					}
				},
			})
			if scenario.valid {
				if err != nil || result.Path != path || result.Size != task.Size || result.OfficialStatus != model.ArchiveAdoptedLocal ||
					result.OfficialValue != "" || result.SHA256 != fmt.Sprintf("%x", sha256.Sum256(contents)) || observed != task.Size {
					t.Fatalf("archive result=%+v err=%v local bytes=%d", result, err, observed)
				}
			} else {
				var integrity *IntegrityError
				if !errors.As(err, &integrity) || result.Path != "" {
					t.Fatalf("invalid archive accepted: %+v err=%v", result, err)
				}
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
	}
	if result, err := ReconcileArchive(t.Context(), task, archive, check); err != nil ||
		result.SHA256 != digest || result.OfficialStatus != "verified" || result.OfficialValue != digest {
		t.Fatalf("local proof: %+v err=%v", result, err)
	}
	check.OnProgress = func(int64) { t.Fatal("unchanged file hashed twice") }
	if result, err := ReconcileArchive(t.Context(), task, archive, check); err != nil || result.SHA256 != digest {
		t.Fatalf("reused proof: %+v %v", result, err)
	}
	check.OnProgress = nil
	time.Sleep(2 * time.Millisecond)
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

func TestMAAPReadRejectsStaleInventoryAndHonorsCancellation(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "EarthCARE", "MAAP")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sample.HDR")
	if err := os.WriteFile(path, []byte("<header/>"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	mtime := info.ModTime().UnixNano()
	for _, p := range []string{path, filepath.Join(root, "outside.HDR")} {
		if _, err := AuditEarthCARE(t.Context(), root, p, info.Size(), mtime+1, 8<<20); err == nil {
			t.Fatal("stale inventory accepted")
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := AuditEarthCARE(ctx, root, path, info.Size(), mtime, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("limited read ignored cancellation: %v", err)
	}
}

func TestArchivePacerBackoffAndSharedBudget(t *testing.T) {
	p := NewArchivePacer(16 << 20)
	if p.Rate() != 8<<20 {
		t.Fatal(p.Rate())
	}
	now := p.adjust
	p.observe(now, time.Millisecond)
	if p.Rate() != 9<<20 {
		t.Fatal(p.Rate())
	}
	p.observe(now, 100*time.Millisecond)
	p.observe(now.Add(59*time.Second), time.Millisecond)
	if p.Rate() != 9<<19 {
		t.Fatal(p.Rate())
	}
	p.observe(now.Add(time.Minute), time.Millisecond)
	if p.Rate() != 11<<19 {
		t.Fatal(p.Rate())
	}
	for i := range 20 {
		p.observe(now.Add(time.Duration(i+2)*time.Minute), time.Millisecond)
	}
	if p.Rate() != 16<<20 {
		t.Fatal(p.Rate())
	}
	if err := p.wait(t.Context(), 16<<20); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if err := p.wait(ctx, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second worker bypassed shared budget: %v", err)
	}
}

func TestConcurrentEarthCAREChecksReadOnce(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "EarthCARE", "JAXA")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte("<header/>")
	if err := os.WriteFile(filepath.Join(dir, "file.HDR"), data, 0600); err != nil {
		t.Fatal(err)
	}
	task := model.Task{TaskSpec: model.TaskSpec{Name: "file.HDR", RelativeDir: "EarthCARE/JAXA", Size: int64(len(data)), URL: "https://example.test/file.HDR"}}
	var total atomic.Int64
	start := make(chan struct{})
	results := make(chan error, 8)
	for range cap(results) {
		go func() {
			<-start
			_, err := ReconcileArchive(t.Context(), task, root, ArchiveCheck{OnProgress: func(n int64) { total.Add(n) }})
			results <- err
		}()
	}
	close(start)
	for range cap(results) {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if total.Load() != task.Size {
		t.Fatalf("read %d bytes, want %d", total.Load(), task.Size)
	}
}

func TestNeverPromoteEarthCAREJPEG(t *testing.T) {
	root := t.TempDir()
	task := model.Task{TaskSpec: model.TaskSpec{SourceID: "earthcare", Name: "quicklook.BID.jpeg", URL: "https://example.invalid/preview", RelativeDir: "EarthCARE/MAAP"}, StagingPath: filepath.Join(root, "stage")}
	if err := os.WriteFile(task.StagingPath, []byte("preview"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := taskURL(task); err == nil {
		t.Fatal("accepted download")
	}
	if _, err := Promote(task, root); err == nil {
		t.Fatal("promoted JPEG")
	}
	if _, err := os.Stat(filepath.Join(root, task.RelativeDir, task.Name)); !os.IsNotExist(err) {
		t.Fatal("archive created")
	}
}

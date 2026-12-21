package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
)

func TestCDSSegments(t *testing.T) {
	for _, mode := range []string{"suffix", "parallel", "fallback", "ignore-after-probe", "wrong-etag", "retry", "resume", "legacy", "slow", "corrupt", "bad-range", "rate-limit"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("SATDOWN_DATA1_DOWNLOAD_ROOT", "")
			root := t.TempDir()
			data := []byte("abcdefghijklmnopqrstuvwxyz0123456789!")
			const tag = `"same"`
			var active, peak, hits atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				span := r.Header.Get("Range")
				w.Header().Set("ETag", tag)
				if span == "" || mode == "fallback" {
					w.Write(data)
					return
				}
				var start, end int
				if _, err := fmt.Sscanf(span, "bytes=%d-%d", &start, &end); err != nil {
					t.Error(span)
					http.Error(w, "", 400)
					return
				}
				if span != "bytes=0-0" {
					if r.Header.Get("If-Range") != tag {
						t.Error("missing validator")
					}
					if mode == "ignore-after-probe" {
						w.Write(data)
						return
					}
					if mode == "resume" && start == 0 || mode == "legacy" && start < 3 {
						t.Error("retrieved completed prefix")
					}
					n := active.Add(1)
					defer active.Add(-1)
					for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
					}
					if mode == "parallel" {
						time.Sleep(25 * time.Millisecond)
					}
					if start == 0 && hits.Add(1) == 1 {
						switch mode {
						case "suffix":
							w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-3/%d", len(data)))
							w.Header().Set("Content-Length", "4")
							w.WriteHeader(206)
							w.Write(data[:2])
							return
						case "wrong-etag":
							w.Header().Set("ETag", `"changed"`)
						case "bad-range":
							start++
						case "retry":
							w.WriteHeader(502)
							return
						case "rate-limit":
							w.Header().Set("Retry-After", "15")
							w.WriteHeader(429)
							return
						case "slow":
							w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
							w.WriteHeader(206)
							w.(http.Flusher).Flush()
							select {
							case <-r.Context().Done():
							case <-time.After(3 * time.Second):
								t.Error("slow connection retained")
							}
							return
						}
					}
				}
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
				w.WriteHeader(206)
				w.Write(data[start : end+1])
			}))
			defer server.Close()
			task := model.Task{ID: 1, TaskSpec: model.TaskSpec{URL: server.URL, SourceID: "era5", Size: int64(len(data)), RelativeDir: "era5", Name: "result.grib"}}
			client := NewHTTP(server.Client(), 5*time.Second)
			if client.segmentSize != 256<<20 {
				t.Fatal(client.segmentSize)
			}
			client.segmentSize = 4
			if mode == "slow" {
				client = client.WithLowThroughput(LowThroughputPolicy{StartupGrace: 20 * time.Millisecond, Window: 20 * time.Millisecond, Sustain: 20 * time.Millisecond, Threshold: func() int64 { return 1 << 20 }})
			}
			if mode == "legacy" || mode == "resume" || mode == "corrupt" {
				dir := filepath.Join(root, "staging", "era5", "1")
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(dir, "result.grib.part")
				id := partIdentity{URLHash: urlHash(task.URL), ETag: tag, Size: task.Size}
				prefix := data[:3]
				meta, _ := json.Marshal(id)
				if mode != "legacy" {
					prefix = data[:4]
					hash := sha256.Sum256(prefix)
					if mode == "corrupt" {
						prefix = []byte("xxxx")
					}
					meta, _ = json.Marshal(segmentPlan{Object: id, Chunk: 4, Done: map[int64]string{0: hex.EncodeToString(hash[:])}})
				}
				if err := os.WriteFile(path, prefix, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path+".json", meta, 0600); err != nil {
					t.Fatal(err)
				}
			}
			var progress int64
			result, err := client.Download(t.Context(), task, root, nil, func(n int64) { progress += n })
			if mode == "bad-range" || mode == "wrong-etag" || mode == "corrupt" {
				var integrity *IntegrityError
				if !errors.As(err, &integrity) || result.Path != "" {
					t.Fatal(result, err)
				}
				if mode != "corrupt" {
					return
				}
				result, err = client.Download(t.Context(), task, root, nil)
			}
			if mode == "rate-limit" {
				var status *HTTPError
				if !errors.As(err, &status) || status.RetryAfter != 15*time.Second || hits.Load() != 1 {
					t.Fatal(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(result.Path)
			if err != nil || !bytes.Equal(got, data) {
				t.Fatal(got, err)
			}
			receipt, err := readReadyIdentity(result.Path)
			digest := sha256.Sum256(data)
			if err != nil || receipt.SHA256 != hex.EncodeToString(digest[:]) {
				t.Fatal(receipt, err)
			}
			task.StagingPath = result.Path
			calls := 0
			promoted, err := promoteVerified(task, t.TempDir(), nil, func(path string, checks []OfficialChecksum) (string, error) {
				calls++
				return sha256AndVerifyOfficial(path, checks)
			})
			if err != nil || promoted.SHA256 != receipt.SHA256 {
				t.Fatal(promoted, err)
			}
			want := 0
			if mode == "fallback" || mode == "ignore-after-probe" {
				want = 1
			}
			if calls != want {
				t.Fatalf("extra full-file verification passes: got %d, want %d", calls, want)
			}
			if mode == "suffix" && (hits.Load() != 1 || progress != task.Size) {
				t.Fatal(hits.Load(), progress)
			}
			if mode == "parallel" && (peak.Load() < 4 || peak.Load() > 8 || progress != task.Size) {
				t.Fatal(peak.Load(), progress)
			}
			if (mode == "slow" || mode == "retry") && hits.Load() != 2 {
				t.Fatal(hits.Load())
			}
		})
	}
}

func TestSatelliteSegmentSize(t *testing.T) {
	client := NewHTTP(nil)
	for _, tc := range []struct {
		source string
		want   int64
	}{
		{"era5", 256 << 20},
		{"modis", 64 << 20},
		{"viirs", 64 << 20},
		{"earthcare", 0},
		{"goes", 64 << 20}, {"cams", 0},
	} {
		t.Run(tc.source, func(t *testing.T) {
			got := client.segmentSizeFor(model.Task{TaskSpec: model.TaskSpec{SourceID: tc.source}})
			if got != tc.want {
				t.Fatalf("segment size=%d, want %d", got, tc.want)
			}
		})
	}
}

func TestEarthCAREAdaptiveSegmentSize(t *testing.T) {
	client := NewHTTP(nil)
	for _, tc := range []struct {
		size int64
		want int64
	}{
		{15 << 20, 0},
		{16 << 20, 0},
		{63 << 20, 0},
		{64 << 20, 32 << 20},
		{255 << 20, 32 << 20},
		{256 << 20, 32 << 20},
	} {
		got := client.segmentSizeFor(model.Task{TaskSpec: model.TaskSpec{SourceID: "earthcare", Size: tc.size}})
		if got != tc.want {
			t.Fatalf("size=%d segment size=%d, want %d", tc.size, got, tc.want)
		}
	}
}

func TestSegmentSizeOverrideIsSharedAcrossSources(t *testing.T) {
	client := NewHTTP(nil).WithSegmentSize(32 << 20)
	for _, source := range []string{"goes", "modis", "viirs", "earthcare", "era5"} {
		got := client.segmentSizeFor(model.Task{TaskSpec: model.TaskSpec{SourceID: source, Size: 256 << 20}})
		if got != 32<<20 {
			t.Fatalf("source %s segment size=%d, want %d", source, got, 32<<20)
		}
	}
	if got := client.segmentSizeFor(model.Task{TaskSpec: model.TaskSpec{SourceID: "earthcare", URL: "sftp://example/file", Size: 256 << 20}}); got != 0 {
		t.Fatalf("SFTP must remain unsegmented, got %d", got)
	}
}

func TestEarthCARERangeProbeTimeoutFallsBack(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "bytes=0-0" {
			<-r.Context().Done()
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := NewHTTP(server.Client())
	task := model.Task{TaskSpec: model.TaskSpec{SourceID: "earthcare", URL: server.URL}}
	ctx := t.Context()
	_, err := client.probeRange(ctx, task, nil, 10*time.Millisecond)
	if !errors.Is(err, errNoRanges) {
		t.Fatalf("probe error = %v, want errNoRanges", err)
	}
}

func TestRangeValidatorUsesLastModifiedWhenETagIsAbsent(t *testing.T) {
	header := make(http.Header)
	header.Set("Last-Modified", "Tue, 30 Dec 2025 17:33:46 GMT")
	tag, ok := rangeValidator(header)
	if !ok || tag != "last-modified:Tue, 30 Dec 2025 17:33:46 GMT" {
		t.Fatalf("validator=%q ok=%v", tag, ok)
	}
	if value, ok := rangeValidatorValue(tag); !ok || value != "Tue, 30 Dec 2025 17:33:46 GMT" {
		t.Fatalf("if-range=%q ok=%v", value, ok)
	}
	if !matchesRangeValidator(header, tag) {
		t.Fatal("last-modified validator did not match")
	}
}

func TestSegmentsAcceptLastModifiedValidator(t *testing.T) {
	data := []byte("abcdefghijklmnopqrstuvwxyz0123456789")
	modified := "Tue, 30 Dec 2025 17:33:46 GMT"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Last-Modified", modified)
		span := r.Header.Get("Range")
		if span == "" {
			_, _ = w.Write(data)
			return
		}
		var start, end int
		if _, err := fmt.Sscanf(span, "bytes=%d-%d", &start, &end); err != nil || span != "bytes=0-0" && r.Header.Get("If-Range") != modified {
			http.Error(w, "invalid range", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		w.Header().Set("Content-Length", fmt.Sprintf("%d", end-start+1))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(data[start : end+1])
	}))
	defer server.Close()
	client := NewHTTP(server.Client())
	client.segmentSize = 4
	task := model.Task{ID: 9, TaskSpec: model.TaskSpec{SourceID: "era5", Name: "last-modified.grib", URL: server.URL, Size: int64(len(data))}}
	result, err := client.Download(t.Context(), task, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(result.Path)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("got=%q err=%v", got, err)
	}
}

func TestCDSSegmentCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := segmentPlan{Object: partIdentity{Size: 100}, Chunk: 4, Done: map[int64]string{}}
	err := p.run(ctx, func(ctx context.Context, offset, length int64) (string, error) {
		if offset == 0 {
			return "hash", nil
		}
		<-ctx.Done()
		return "", ctx.Err()
	}, func(offset int64, hash string) error { p.Done[offset] = hash; cancel(); return nil })
	if !errors.Is(err, context.Canceled) || len(p.Done) != 1 {
		t.Fatal(err, p.Done)
	}
}

func TestReadbackInvalidation(t *testing.T) {
	for _, mode := range []string{"replace", "rewrite", "official", "restart", "other-task"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "result.grib.downloaded")
			data := []byte("original")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			task := model.Task{ID: 1, StagingPath: path, TaskSpec: model.TaskSpec{SourceID: "era5", RelativeDir: "era5", Name: "result.grib", Size: int64(len(data))}}
			digest := fmt.Sprintf("%x", sha256.Sum256(data))
			meta, _ := json.Marshal(readyIdentity{SHA256: digest})
			if err := os.WriteFile(path+".json", meta, 0600); err != nil {
				t.Fatal(err)
			}
			before, ok := readyVersion(path)
			if !ok {
				t.Fatal("no version")
			}
			if mode != "restart" {
				rememberReadback(path, task.ID, before, digest)
			}
			var checks []OfficialChecksum
			switch mode {
			case "replace", "rewrite":
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if mode == "replace" {
					if err := os.Rename(path, path+".old"); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(path, []byte("modified"), 0600); err != nil {
					t.Fatal(err)
				}
				if mode == "replace" {
					if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
						t.Fatal(err)
					}
				}
			case "official":
				checks = []OfficialChecksum{{Algorithm: "SHA256", Value: "bad"}}
			case "other-task":
				task.ID++
			}
			calls := 0
			_, err := promoteVerified(task, t.TempDir(), checks, func(path string, c []OfficialChecksum) (string, error) {
				calls++
				return sha256AndVerifyOfficial(path, c)
			})
			if calls != 1 {
				t.Fatal("missing fallback verification")
			}
			if mode == "restart" || mode == "other-task" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil {
				t.Fatal("accepted invalid payload")
			}
		})
	}
}

func TestCDSKeepHealthyRanges(t *testing.T) {
	p := segmentPlan{Object: partIdentity{Size: 16}, Chunk: 4, Done: map[int64]string{}}
	err := p.run(t.Context(), func(ctx context.Context, off, length int64) (string, error) {
		if off == 0 {
			return "", io.ErrUnexpectedEOF
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(25 * time.Millisecond):
			return "hash", nil
		}
	}, func(off int64, h string) error { p.Done[off] = h; return nil })
	if !errors.Is(err, io.ErrUnexpectedEOF) || len(p.Done) != 3 {
		t.Fatal(err, p.Done)
	}
}

func TestSatelliteRangesWithRoundedCatalogSize(t *testing.T) {
	t.Setenv("SATDOWN_DATA1_DOWNLOAD_ROOT", "")
	const total = 64<<20 + 37
	const tag = `"stable"`
	var spans atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var start, end int64
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		switch {
		case start == 0 && end == 0:
			spans.Or(1)
		case start == 0 && end == satelliteSegmentSize-1:
			spans.Or(2)
		case start == satelliteSegmentSize && end == total-1:
			spans.Or(4)
		default:
			t.Errorf("unexpected range %d-%d", start, end)
			w.WriteHeader(416)
			return
		}
		if end != 0 && r.Header.Get("If-Range") != tag {
			t.Error("missing validator")
		}
		w.Header().Set("ETag", tag)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w.WriteHeader(206)
		buf := make([]byte, 64<<10)
		for remaining := end - start + 1; remaining > 0; {
			n, err := w.Write(buf[:min(remaining, int64(len(buf)))])
			if err != nil {
				return
			}
			remaining -= int64(n)
		}
	}))
	defer server.Close()
	task := model.Task{ID: 1, TaskSpec: model.TaskSpec{SourceID: "viirs", Name: "test.nc", Size: total - 1, URL: server.URL}}
	result, err := NewHTTP(server.Client()).Download(t.Context(), task, t.TempDir(), nil)
	if err != nil || result.Size != total || spans.Load() != 7 {
		t.Fatal(err, result.Size, spans.Load())
	}
}

func TestSegmentRecyclingBounded(t *testing.T) {
	base := NewHTTP(nil)
	client := base.WithSegmentRecycling()
	if base.segmentPolicy(0).enabled() || client.lowThroughput.enabled() {
		t.Fatal("changed shared or single-stream policy")
	}
	for i := 0; i < 12; i++ {
		p := client.segmentPolicy(i)
		if p.enabled() != (i < 3) || p.enabled() && p.Threshold() != 64<<10 {
			t.Fatal(i, p)
		}
	}
}

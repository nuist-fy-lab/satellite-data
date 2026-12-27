package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/archivepublish"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/auth"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/spoolbudget"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
)

var contentRangePattern = regexp.MustCompile(`(?i)^bytes\s+(\d+)-(\d+)/(\d+|\*)$`)

const (
	transferBufferSize   = 128 << 10
	satelliteSegmentSize = 64 << 20
)

type HTTPError struct {
	Status     int
	RetryAfter time.Duration
}

func (e *HTTPError) Error() string { return fmt.Sprintf("download returned HTTP %d", e.Status) }

func parseRetryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds > 0 {
		return min(time.Duration(seconds)*time.Second, time.Hour)
	}
	if at, err := http.ParseTime(value); err == nil {
		if delay := time.Until(at); delay > 0 {
			return min(delay, time.Hour)
		}
	}
	return 0
}

type IntegrityError struct {
	Detail string
}

func (e *IntegrityError) Error() string { return e.Detail }

type CollisionError struct {
	Path string
}

func (e *CollisionError) Error() string {
	return "archive target already exists with different content: " + e.Path
}

type DownloadResult struct {
	Path string
	Size int64
}

type PromoteResult struct {
	Path              string
	Size              int64
	SHA256            string
	OfficialAlgorithm string
	OfficialValue     string
	OfficialStatus    string
	Renamed           bool
}

type HTTP struct {
	client             *http.Client
	idleTimeout        time.Duration
	lowThroughput      LowThroughputPolicy
	recycleSegments    bool
	segmentSize        int64
	segmentOverride    int64
	hasSegmentOverride bool
}

func NewHTTP(timeoutClient *http.Client, idleTimeout ...time.Duration) *HTTP {
	if timeoutClient == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.MaxIdleConns = 256
		transport.MaxIdleConnsPerHost = 32
		transport.IdleConnTimeout = 90 * time.Second
		timeoutClient = &http.Client{Transport: transport}
	}
	var idle time.Duration
	if len(idleTimeout) > 0 {
		idle = idleTimeout[0]
	}
	return &HTTP{client: timeoutClient, idleTimeout: idle, segmentSize: 256 << 20}
}

type LowThroughputPolicy struct {
	StartupGrace time.Duration
	Window       time.Duration
	Sustain      time.Duration
	Threshold    func() int64
}

func (p LowThroughputPolicy) enabled() bool {
	return p.StartupGrace > 0 && p.Window > 0 && p.Sustain > 0 && p.Threshold != nil
}

func (h *HTTP) WithLowThroughput(policy LowThroughputPolicy) *HTTP {
	clone := *h
	clone.lowThroughput = policy
	return &clone
}

func (h *HTTP) WithSegmentSize(size int64) *HTTP {
	clone := *h
	clone.segmentOverride = max(0, size)
	clone.hasSegmentOverride = true
	return &clone
}

type IdleTimeoutError struct {
	Duration time.Duration
}

func (e *IdleTimeoutError) Error() string {
	return fmt.Sprintf("download made no progress for %s", e.Duration)
}

func (e *IdleTimeoutError) Timeout() bool   { return true }
func (e *IdleTimeoutError) Temporary() bool { return true }

type LowThroughputError struct {
	BytesPerSecond int64
	Threshold      int64
	Window         time.Duration
	Sustained      time.Duration
}

func (e *LowThroughputError) Error() string {
	return fmt.Sprintf(
		"download remained below throughput threshold for %s: %d B/s over %s (threshold %d B/s)",
		e.Sustained, e.BytesPerSecond, e.Window, e.Threshold,
	)
}

func (e *LowThroughputError) Temporary() bool { return true }

type idleWatchdog struct {
	pulse chan struct{}
	stop  chan struct{}
	done  chan struct{}
}

func newIdleWatchdog(timeout time.Duration, cancel context.CancelCauseFunc) *idleWatchdog {
	if timeout <= 0 {
		return nil
	}
	w := &idleWatchdog{
		pulse: make(chan struct{}, 1),
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	go func() {
		defer close(w.done)
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		for {
			select {
			case <-w.pulse:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(timeout)
			case <-timer.C:
				cancel(&IdleTimeoutError{Duration: timeout})
				return
			case <-w.stop:
				return
			}
		}
	}()
	return w
}

func (w *idleWatchdog) Pulse() {
	if w == nil {
		return
	}
	select {
	case w.pulse <- struct{}{}:
	default:
	}
}

func (w *idleWatchdog) Stop() {
	if w == nil {
		return
	}
	close(w.stop)
	<-w.done
}

type throughputSample struct {
	at    time.Time
	bytes int64
}

type throughputWatchdog struct {
	bytes atomic.Int64
	stop  chan struct{}
	done  chan struct{}
}

func newThroughputWatchdog(policy LowThroughputPolicy, cancel context.CancelCauseFunc) *throughputWatchdog {
	if !policy.enabled() {
		return nil
	}
	w := &throughputWatchdog{
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	go func() {
		defer close(w.done)
		started := time.Now()
		samples := []throughputSample{{at: started}}
		var belowSince time.Time
		interval := policy.Window / 6
		if interval > 5*time.Second {
			interval = 5 * time.Second
		}
		if interval < 10*time.Millisecond {
			interval = 10 * time.Millisecond
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case now := <-ticker.C:
				total := w.bytes.Load()
				samples = append(samples, throughputSample{at: now, bytes: total})
				cutoff := now.Add(-policy.Window)
				for len(samples) > 2 && samples[1].at.Before(cutoff) {
					samples = samples[1:]
				}
				if now.Sub(started) < policy.StartupGrace || now.Sub(started) < policy.Window {
					continue
				}
				oldest := samples[0]
				elapsed := now.Sub(oldest.at)
				if elapsed <= 0 {
					continue
				}
				rate := int64(float64(total-oldest.bytes) / elapsed.Seconds())
				threshold := policy.Threshold()
				if threshold <= 0 || rate >= threshold {
					belowSince = time.Time{}
					continue
				}
				if belowSince.IsZero() {
					belowSince = now
					continue
				}
				if now.Sub(belowSince) >= policy.Sustain {
					cancel(&LowThroughputError{
						BytesPerSecond: rate,
						Threshold:      threshold,
						Window:         elapsed,
						Sustained:      now.Sub(belowSince),
					})
					return
				}
			case <-w.stop:
				return
			}
		}
	}()
	return w
}

func (w *throughputWatchdog) Add(n int64) {
	if w != nil && n > 0 {
		w.bytes.Add(n)
	}
}

func (w *throughputWatchdog) Stop() {
	if w == nil {
		return
	}
	close(w.stop)
	<-w.done
}

type partIdentity struct {
	URLHash string `json:"url_hash"`
	ETag    string `json:"etag"`
	Size    int64  `json:"size"`
}

// The transfer records the expected digest without reopening the completed
// payload. Promotion checks it against the bytes read from disk.
type readyIdentity struct {
	URLHash string `json:"url_hash"`
	ETag    string `json:"etag"`
	SHA256  string `json:"sha256"`
}

func readReadyIdentity(path string) (readyIdentity, error) {
	var identity readyIdentity
	data, err := os.ReadFile(path + ".json")
	if err != nil {
		return identity, err
	}
	if err := json.Unmarshal(data, &identity); err != nil || len(identity.SHA256) != sha256.Size*2 {
		return identity, &IntegrityError{Detail: "invalid completed download identity"}
	}
	return identity, nil
}

func strongETag(value string) bool {
	return strings.HasPrefix(value, `"`) && strings.HasSuffix(value, `"`) && len(value) >= 2
}

func urlHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func (h *HTTP) segmentSizeFor(task model.Task) int64 {
	if strings.HasPrefix(task.URL, "sftp:") {
		return 0
	}
	if h.hasSegmentOverride {
		return h.segmentOverride
	}
	switch task.SourceID {
	case "era5":
		return h.segmentSize
	case "earthcare":
		// Keep the two task-level CRM slots while filling the four-channel
		// East-HPC tunnel with several stable Range requests per asset.
		// 32 MiB gives the current EarthCARE assets enough parallelism without
		// the request churn of smaller chunks.
		if task.Size >= 64<<20 {
			return 32 << 20
		}
		return 0
	case "cams", "gee":
		return 0
	}
	return satelliteSegmentSize
}

func excludedResponse(task model.Task, resp *http.Response) bool {
	if task.SourceID != "earthcare" || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false
	}
	var target string
	if resp.Request != nil && resp.Request.URL != nil {
		target = resp.Request.URL.Path
	}
	return sourceaccess.ExcludedEarthCAREAsset(target, "", resp.Header.Get("Content-Type"))
}

func (h *HTTP) Download(ctx context.Context, task model.Task, downloadRoot string, authorizer auth.Authorizer, onProgress ...func(int64)) (DownloadResult, error) {
	requestCtx := ctx
	var cancel context.CancelCauseFunc
	var watchdog *idleWatchdog
	// Recycle at most once. A retry that is still progressing can finish;
	// the idle watchdog remains responsible for genuinely stalled retries.
	recycleSlowTransfer := task.Attempts <= 1 && h.lowThroughput.enabled()
	if h.idleTimeout > 0 || recycleSlowTransfer {
		requestCtx, cancel = context.WithCancelCause(ctx)
		if h.idleTimeout > 0 {
			watchdog = newIdleWatchdog(h.idleTimeout, cancel)
		}
		defer func() {
			watchdog.Stop()
			cancel(nil)
		}()
	}
	name, err := safeName(task.Name)
	if err != nil {
		return DownloadResult{}, err
	}
	if err := taskURL(task); err != nil {
		return DownloadResult{}, err
	}
	relative := filepath.Join("staging", task.SourceID, strconv.FormatInt(task.ID, 10))
	dir, err := archivepublish.StagingDir(downloadRoot, os.Getenv("SATDOWN_DATA1_DOWNLOAD_ROOT"), relative, name, ".part", ".downloaded")
	if err != nil {
		return DownloadResult{}, err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return DownloadResult{}, err
	}
	partPath := filepath.Join(dir, name+".part")
	metaPath := partPath + ".json"
	readyPath := filepath.Join(dir, name+".downloaded")
	readyMetaPath := readyPath + ".json"

	if info, err := os.Stat(readyPath); err == nil {
		receipt, metaErr := readReadyIdentity(readyPath)
		if metaErr == nil && info.Mode().IsRegular() && receipt.URLHash == urlHash(task.URL) &&
			(!strongETag(task.ETag) || receipt.ETag == task.ETag) {
			return DownloadResult{Path: readyPath, Size: info.Size()}, nil
		}
		if err := os.Remove(readyPath); err != nil {
			return DownloadResult{}, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return DownloadResult{}, err
	}
	_ = os.Remove(readyMetaPath)

	resumeFrom := int64(0)
	if info, err := os.Stat(partPath); err == nil {
		resumeFrom = info.Size()
	} else if !errors.Is(err, os.ErrNotExist) {
		return DownloadResult{}, err
	}
	var identity partIdentity
	segmentSize := h.segmentSizeFor(task)
	if segmentSize > 0 && task.Size > segmentSize {
		result, err := h.downloadSegments(requestCtx, task, partPath, readyPath, resumeFrom, segmentSize, authorizer, watchdog, onProgress...)
		if !errors.Is(err, errNoRanges) {
			if cause := context.Cause(requestCtx); err != nil && cause != nil {
				return DownloadResult{}, cause
			}
			return result, err
		}
		// A failed range negotiation may have truncated a sparse checkpoint.
		if info, e := os.Stat(partPath); e == nil {
			resumeFrom = info.Size()
		} else if errors.Is(e, os.ErrNotExist) {
			resumeFrom = 0
		} else {
			return DownloadResult{}, e
		}
	}
	if resumeFrom > 0 {
		data, err := os.ReadFile(metaPath)
		if err != nil || json.Unmarshal(data, &identity) != nil || !strongETag(identity.ETag) ||
			identity.URLHash != urlHash(task.URL) ||
			(strongETag(task.ETag) && identity.ETag != task.ETag) {
			if err := discardPart(partPath, metaPath); err != nil {
				return DownloadResult{}, err
			}
			resumeFrom = 0
		}
	}

	resp, err := h.request(requestCtx, task.URL, resumeFrom, identity.ETag, authorizer)
	if err != nil {
		if cause := context.Cause(requestCtx); cause != nil && cause != context.Canceled && cause != context.DeadlineExceeded {
			return DownloadResult{}, cause
		}
		return DownloadResult{}, err
	}
	watchdog.Pulse()
	if resumeFrom > 0 && resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		_ = resp.Body.Close()
		if err := discardPart(partPath, metaPath); err != nil {
			return DownloadResult{}, err
		}
		resumeFrom = 0
		resp, err = h.request(requestCtx, task.URL, 0, "", authorizer)
		if err != nil {
			if cause := context.Cause(requestCtx); cause != nil && cause != context.Canceled && cause != context.DeadlineExceeded {
				return DownloadResult{}, cause
			}
			return DownloadResult{}, err
		}
		watchdog.Pulse()
	}
	defer resp.Body.Close()
	if excludedResponse(task, resp) {
		return DownloadResult{}, sourceaccess.ErrEarthCAREExcluded
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return DownloadResult{}, &HTTPError{Status: resp.StatusCode, RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}
	}
	if encoding := resp.Header.Get("Content-Encoding"); encoding != "" && !strings.EqualFold(encoding, "identity") {
		return DownloadResult{}, &IntegrityError{Detail: "origin returned encoded content for a byte-range download"}
	}
	if strongETag(task.ETag) && resp.Header.Get("ETag") != "" && resp.Header.Get("ETag") != task.ETag {
		return DownloadResult{}, &IntegrityError{Detail: "origin ETag does not match catalog"}
	}

	// These counts are HTTP range/framing coordinates, never product-integrity
	// assertions against a catalogue's approximate size metadata.
	remoteSize := identity.Size
	appendMode := resumeFrom > 0 && resp.StatusCode == http.StatusPartialContent
	var rangeEnd int64
	if resp.StatusCode == http.StatusPartialContent {
		start, end, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || start != resumeFrom || (resp.ContentLength >= 0 && resp.ContentLength != end-start+1) {
			return DownloadResult{}, &IntegrityError{Detail: "origin returned a mismatched Content-Range"}
		}
		if appendMode && resp.Header.Get("ETag") != identity.ETag {
			if err := discardPart(partPath, metaPath); err != nil {
				return DownloadResult{}, err
			}
			return DownloadResult{}, &IntegrityError{Detail: "origin changed ETag while resuming"}
		}
		rangeEnd = end
		if total == 0 && remoteSize == 0 {
			return DownloadResult{}, &IntegrityError{Detail: "origin did not specify complete object length"}
		}
		if total > 0 {
			if remoteSize > 0 && total != remoteSize {
				return DownloadResult{}, &IntegrityError{Detail: fmt.Sprintf("remote object changed size from %d to %d", remoteSize, total)}
			}
			remoteSize = total
		}
	} else if resp.ContentLength >= 0 {
		remoteSize = resp.ContentLength
	}
	if !appendMode {
		if err := discardPart(partPath, metaPath); err != nil {
			return DownloadResult{}, err
		}
		identity = partIdentity{URLHash: urlHash(task.URL), ETag: resp.Header.Get("ETag"), Size: remoteSize}
		data, err := json.Marshal(identity)
		if err != nil {
			return DownloadResult{}, err
		}
		if err := os.WriteFile(metaPath+".tmp", data, 0o600); err != nil {
			return DownloadResult{}, err
		}
		if err := os.Rename(metaPath+".tmp", metaPath); err != nil {
			return DownloadResult{}, err
		}
	}

	flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if appendMode {
		flags = os.O_RDWR | os.O_APPEND
	}
	handle, err := os.OpenFile(partPath, flags, 0o640)
	if err != nil {
		return DownloadResult{}, err
	}
	buffer := make([]byte, transferBufferSize)
	digest := sha256.New()
	if appendMode {
		// Hash the saved prefix before streaming the accepted range into the
		// same file. The newly received suffix does not need to be read back.
		prefix := progressWriter{Writer: digest, report: func(int64) { watchdog.Pulse() }}
		n, err := io.CopyBuffer(prefix, io.LimitReader(handle, resumeFrom), buffer)
		if err != nil {
			_ = handle.Close()
			return DownloadResult{}, err
		}
		if n != resumeFrom {
			_ = handle.Close()
			return DownloadResult{}, &IntegrityError{Detail: "staging file shrank before resuming download"}
		}
	}
	var throughputWatchdog *throughputWatchdog
	if recycleSlowTransfer && remoteSize > 0 && strongETag(identity.ETag) &&
		(appendMode || strings.EqualFold(strings.TrimSpace(resp.Header.Get("Accept-Ranges")), "bytes")) {
		throughputWatchdog = newThroughputWatchdog(h.lowThroughput, cancel)
	}
	defer throughputWatchdog.Stop()
	destination, err := spoolbudget.Wrap(requestCtx, handle)
	if err != nil {
		_ = handle.Close()
		return DownloadResult{}, err
	}
	destination = io.MultiWriter(destination, digest)
	if watchdog != nil || throughputWatchdog != nil || len(onProgress) > 0 && onProgress[0] != nil {
		destination = progressWriter{Writer: destination, report: func(n int64) {
			watchdog.Pulse()
			throughputWatchdog.Add(n)
			if len(onProgress) > 0 && onProgress[0] != nil {
				onProgress[0](n)
			}
		}}
	}
	written, copyErr := io.CopyBuffer(destination, resp.Body, buffer)
	syncErr := handle.Sync()
	var versionAtSync archivepublish.FileVersion
	if task.SourceID == "earthcare" {
		versionAtSync = archivepublish.OpenVersion(handle)
	}
	closeErr := handle.Close()
	if copyErr != nil {
		if cause := context.Cause(requestCtx); cause != nil && cause != context.Canceled && cause != context.DeadlineExceeded {
			return DownloadResult{}, fmt.Errorf("download body: %w", cause)
		}
		return DownloadResult{}, fmt.Errorf("download body: %w", copyErr)
	}
	if syncErr != nil {
		return DownloadResult{}, syncErr
	}
	if closeErr != nil {
		return DownloadResult{}, closeErr
	}
	info, err := os.Stat(partPath)
	if err != nil {
		return DownloadResult{}, err
	}
	if appendMode {
		written += resumeFrom
	}
	if info.Size() != written {
		return DownloadResult{}, &IntegrityError{Detail: "staging size does not match the bytes hashed during download"}
	}
	if remoteSize > 0 && info.Size() != remoteSize {
		return DownloadResult{}, &IntegrityError{Detail: fmt.Sprintf("downloaded size %d does not match expected size %d", info.Size(), remoteSize)}
	}
	if resp.StatusCode == http.StatusPartialContent && info.Size() != rangeEnd+1 {
		return DownloadResult{}, &IntegrityError{Detail: "partial response did not cover the complete requested range"}
	}
	sum := hex.EncodeToString(digest.Sum(nil))
	result, err := finishDownload(requestCtx, partPath, readyPath, info.Size(), readyIdentity{
		URLHash: urlHash(task.URL), ETag: resp.Header.Get("ETag"), SHA256: sum,
	})
	if err == nil && versionAtSync.Inode != 0 {
		versionAtSync.Published(readyPath, sum)
	}
	return result, err
}

func finishDownload(requestCtx context.Context, partPath, readyPath string, size int64, id readyIdentity) (DownloadResult, error) {
	readyMetaPath := readyPath + ".json"
	receipt, err := json.Marshal(id)
	if err != nil {
		return DownloadResult{}, err
	}
	if err := os.WriteFile(readyMetaPath+".tmp", receipt, 0o600); err != nil {
		return DownloadResult{}, err
	}
	if err := os.Rename(readyMetaPath+".tmp", readyMetaPath); err != nil {
		return DownloadResult{}, err
	}
	if err := spoolbudget.Rename(requestCtx, partPath, readyPath); err != nil {
		return DownloadResult{}, err
	}
	_ = os.Remove(partPath + ".json")
	_ = syncDir(filepath.Dir(partPath))
	return DownloadResult{Path: readyPath, Size: size}, nil
}

type progressWriter struct {
	io.Writer
	report func(int64)
}

func (w progressWriter) Write(data []byte) (int, error) {
	n, err := w.Writer.Write(data)
	w.report(int64(n))
	return n, err
}

func discardPart(partPath, metaPath string) error {
	if err := os.Remove(partPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Remove(metaPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (h *HTTP) request(ctx context.Context, locator string, resumeFrom int64, etag string, authorizer auth.Authorizer) (*http.Response, error) {
	var span string
	if resumeFrom > 0 {
		span = fmt.Sprintf("bytes=%d-", resumeFrom)
	}
	return h.get(ctx, locator, span, etag, authorizer)
}

func (h *HTTP) get(ctx context.Context, locator, span, etag string, authorizer auth.Authorizer) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, locator, nil)
	if err != nil {
		return nil, err
	}
	if span != "" {
		req.Header.Set("Range", span)
	}
	if span != "" && etag != "" {
		req.Header.Set("If-Range", etag)
	}
	req.Header.Set("Accept-Encoding", "identity")
	if authorizer != nil {
		if err := authorizer.Authorize(ctx, req); err != nil {
			return nil, err
		}
	}
	return h.client.Do(req)
}

func Promote(task model.Task, archiveRoot string, groupWritable ...bool) (PromoteResult, error) {
	return PromoteWithOfficial(task, archiveRoot, nil, groupWritable...)
}

// PromoteWithOfficial verifies authoritative provider digests *before* the
// first archive write; local SHA-256 remains mandatory for every source.
func PromoteWithOfficial(task model.Task, archiveRoot string, official []OfficialChecksum, groupWritable ...bool) (PromoteResult, error) {
	return promoteVerified(task, archiveRoot, official, sha256AndVerifyOfficial, groupWritable...)
}

func promoteVerified(task model.Task, archiveRoot string, official []OfficialChecksum, hashFile func(string, []OfficialChecksum) (string, error), groupWritable ...bool) (PromoteResult, error) {
	if task.ExcludedEarthCAREAsset() {
		return PromoteResult{}, sourceaccess.ErrEarthCAREExcluded
	}
	name, err := safeName(task.Name)
	if err != nil {
		return PromoteResult{}, err
	}
	relative, err := safeRelativeDir(task.RelativeDir)
	if err != nil {
		return PromoteResult{}, err
	}
	if strings.TrimSpace(task.StagingPath) == "" {
		return PromoteResult{}, &IntegrityError{Detail: "staging path is empty"}
	}
	targetDir := filepath.Join(archiveRoot, relative)
	shared := len(groupWritable) > 0 && groupWritable[0]
	target := filepath.Join(targetDir, name)
	source := task.StagingPath
	info, err := os.Stat(source)
	var receipt archivepublish.Receipt
	if errors.Is(err, os.ErrNotExist) && archivepublish.HasReceipt(source) {
		receipt, err = archivepublish.ReadReceipt(source, target)
		if err != nil {
			return PromoteResult{}, err
		}
		source = target
		info, err = os.Lstat(source)
	}
	if err != nil {
		return PromoteResult{}, err
	}
	if !info.Mode().IsRegular() {
		return PromoteResult{}, errors.New("verified payload must be a regular file")
	}
	var checked archivepublish.FileVersion
	if task.SourceID == "earthcare" {
		checked = archivepublish.Version(source)
		// An opaque URL can return a JPEG under a science filename. Inspect
		// only its signature, preserving the streamed checksum.
		if info.Size() >= 3 {
			f, err := os.Open(source)
			if err != nil {
				return PromoteResult{}, err
			}
			var sig [3]byte
			_, err = io.ReadFull(f, sig[:])
			f.Close()
			if err != nil {
				return PromoteResult{}, err
			}
			if sig == [3]byte{0xff, 0xd8, 0xff} {
				return PromoteResult{}, sourceaccess.ErrEarthCAREExcluded
			}
		}
	}
	proof, reuse := takeReadback(task)
	if reuse && checked.Inode != 0 && source != target && checked.Matches(source) {
		checked.Remember(proof.digest)
	}
	reuse = reuse && source != target && len(official) == 0
	digest := proof.digest
	if !reuse {
		digest, err = hashFile(source, official)
		if err != nil {
			return PromoteResult{}, err
		}
	}
	if checked.Inode != 0 && !checked.Matches(source) {
		return PromoteResult{}, &IntegrityError{Detail: "EarthCARE staging changed during verification"}
	}
	if source == target && (digest != receipt.SHA256 || info.Size() != receipt.Size) {
		return PromoteResult{}, &CollisionError{Path: target}
	}
	if source != target && strings.HasSuffix(source, ".downloaded") {
		identity, err := readReadyIdentity(source)
		if err == nil && digest != identity.SHA256 {
			return PromoteResult{}, &IntegrityError{Detail: "staged file SHA-256 does not match the completed download"}
		}
		if err != nil && (reuse || !errors.Is(err, os.ErrNotExist)) {
			return PromoteResult{}, err
		}
	}
	verification := PromoteResult{OfficialStatus: "local_only"}
	if len(official) > 0 {
		verification.OfficialStatus = "verified"
		for i, c := range official {
			if i > 0 {
				verification.OfficialAlgorithm += ","
				verification.OfficialValue += ","
			}
			verification.OfficialAlgorithm += c.Algorithm
			verification.OfficialValue += c.Value
		}
	}

	if err := ensureArchiveDirectory(archiveRoot, relative, shared); err != nil {
		return PromoteResult{}, err
	}
	unlock, err := archivepublish.Lock(target)
	if err != nil {
		return PromoteResult{}, err
	}
	defer unlock()
	if reuse {
		if now, ok := readyVersion(source); !ok || now != proof.version {
			return PromoteResult{}, &IntegrityError{Detail: "segmented staging changed before publication"}
		}
	}
	if source == target {
		// Reconcile a rename whose database commit was interrupted.
		current, err := os.Lstat(target)
		if err != nil {
			return PromoteResult{}, err
		}
		if !os.SameFile(info, current) || info.ModTime() != current.ModTime() || info.Size() != current.Size() {
			return PromoteResult{}, &CollisionError{Path: target}
		}
		if err := archivepublish.SyncRenameDirectories(task.StagingPath, target); err != nil {
			return PromoteResult{}, err
		}
		verification.Renamed = true
		verification.Path, verification.Size, verification.SHA256 = target, info.Size(), digest
		return verification, nil
	}
	if existing, err := os.Lstat(target); err == nil {
		if !existing.Mode().IsRegular() {
			return PromoteResult{}, &CollisionError{Path: target}
		}
		existingDigest, digestErr := fileSHA256(target)
		if digestErr != nil {
			return PromoteResult{}, digestErr
		}
		if existingDigest != digest {
			return PromoteResult{}, &CollisionError{Path: target}
		}
		_ = RemoveStaging(task.ID, task.StagingPath)
		verification.Path, verification.Size, verification.SHA256 = target, existing.Size(), digest
		return verification, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return PromoteResult{}, err
	}

	mode, exactMode := os.FileMode(0o640), os.FileMode(0)
	if shared {
		mode, exactMode = 0o666, 0o664
	}
	if checked.Inode != 0 && !checked.Matches(source) {
		return PromoteResult{}, &IntegrityError{Detail: "EarthCARE staging changed before publication"}
	}
	renamed, err := archivepublish.Rename(task.StagingPath, target, digest, info.Size(), mode, exactMode)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return PromoteResult{}, &CollisionError{Path: target}
		}
		return PromoteResult{}, err
	}
	if renamed {
		checked.Published(target, digest)
		verification.Renamed = true
		verification.Path, verification.Size, verification.SHA256 = target, info.Size(), digest
		return verification, nil
	}
	temp := filepath.Join(targetDir, fmt.Sprintf(".%s.task-%d.tmp", name, task.ID))
	_ = os.Remove(temp)
	if err := copyVerifiedFile(task.StagingPath, temp, digest, shared); err != nil {
		_ = os.Remove(temp)
		return PromoteResult{}, err
	}
	copied := archivepublish.Version(temp)
	if err := os.Link(temp, target); err != nil {
		if errors.Is(err, os.ErrExist) {
			_ = os.Remove(temp)
			return PromoteResult{}, &CollisionError{Path: target}
		}
		if errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.EXDEV) || errors.Is(err, syscall.EPERM) {
			if _, statErr := os.Lstat(target); statErr == nil {
				_ = os.Remove(temp)
				return PromoteResult{}, &CollisionError{Path: target}
			} else if !errors.Is(statErr, os.ErrNotExist) {
				_ = os.Remove(temp)
				return PromoteResult{}, statErr
			}
			if renameErr := os.Rename(temp, target); renameErr != nil {
				_ = os.Remove(temp)
				return PromoteResult{}, renameErr
			}
		} else {
			_ = os.Remove(temp)
			return PromoteResult{}, err
		}
	} else if err := os.Remove(temp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return PromoteResult{}, err
	}
	if copied.Digest() == digest {
		copied.Published(target, digest)
	}
	if err := syncDir(targetDir); err != nil {
		return PromoteResult{}, err
	}
	if err := RemoveStaging(task.ID, task.StagingPath); err != nil {
		return PromoteResult{}, err
	}
	verification.Path, verification.Size, verification.SHA256 = target, info.Size(), digest
	return verification, nil
}

func ValidateTaskPaths(name, relativeDir string) error {
	if _, err := safeName(name); err != nil {
		return err
	}
	_, err := safeRelativeDir(relativeDir)
	return err
}

func RemoveStaging(taskID int64, stagingPath string) error {
	if strings.TrimSpace(stagingPath) == "" {
		return nil
	}
	if err := os.Remove(stagingPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_ = os.Remove(stagingPath + ".json")
	dir := filepath.Dir(stagingPath)
	if taskID > 0 && filepath.Base(dir) == strconv.FormatInt(taskID, 10) {
		_ = os.Remove(dir)
		_ = syncDir(filepath.Dir(dir))
		return nil
	}
	_ = syncDir(dir)
	return nil
}

func ensureArchiveDirectory(root, relative string, groupWritable bool) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("archive root must be a real directory")
	}
	current := root
	for _, component := range strings.Split(relative, string(filepath.Separator)) {
		current = filepath.Join(current, component)
		mode := os.FileMode(0o750)
		if groupWritable {
			// Allow the parent ACL to propagate group write and public read.
			mode = os.ModeSetgid | 0o777
		}
		created := false
		if err := os.Mkdir(current, mode); err == nil {
			created = true
		} else if !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return &CollisionError{Path: current}
		}
		if created && groupWritable && (info.Mode().Perm() != 0o775 || info.Mode()&os.ModeSetgid == 0) {
			if err := os.Chmod(current, os.ModeSetgid|0o775); err != nil {
				return err
			}
		}
	}
	return nil
}

func copyVerifiedFile(source, destination, expectedDigest string, shared bool) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	mode := os.FileMode(0o640)
	if shared {
		mode = 0o666
	}
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if shared {
		info, err := out.Stat()
		if err == nil && info.Mode().Perm() != 0o664 {
			err = out.Chmod(0o664)
		}
		if err != nil {
			_ = out.Close()
			return err
		}
	}
	digest := sha256.New()
	// Hash each chunk after the destination accepts it. Comparing with the
	// verified source digest avoids reading the temporary archive back over NFS.
	_, copyErr := io.CopyBuffer(io.MultiWriter(out, digest), in, make([]byte, transferBufferSize))
	if copyErr != nil {
		_ = out.Close()
		return copyErr
	}
	if hex.EncodeToString(digest.Sum(nil)) != expectedDigest {
		_ = out.Close()
		return errors.New("archive copy SHA-256 mismatch")
	}
	syncErr := out.Sync()
	v := archivepublish.OpenVersion(out)
	if err := errors.Join(syncErr, out.Close()); err != nil {
		return err
	}
	v.Remember(expectedDigest)
	return nil
}

func fileSHA256(path string) (string, error) {
	return VerifyArchivedFile(path, nil, 0)
}

func safeName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name || strings.ContainsAny(name, `/\`) {
		return "", errors.New("asset name must be a plain filename")
	}
	return name, nil
}

func safeRelativeDir(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", errors.New("relative archive directory is required")
	}
	if filepath.IsAbs(value) {
		return "", errors.New("relative archive directory must not be absolute")
	}
	clean := filepath.Clean(value)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("relative archive directory escapes archive root")
	}
	return clean, nil
}

func taskURL(task model.Task) error {
	if task.ExcludedEarthCAREAsset() {
		return sourceaccess.ErrEarthCAREExcluded
	}
	parsed, err := url.Parse(task.URL)
	if err != nil {
		return err
	}
	if task.SourceID == "earthcare" && sourceaccess.IsJAXAAssetURL(parsed) {
		return nil
	}
	if parsed.Scheme != "https" || parsed.Hostname() == "" {
		return errors.New("invalid asset URL scheme or host")
	}
	return nil
}

func parseContentRange(value string) (start, end, total int64, ok bool) {
	match := contentRangePattern.FindStringSubmatch(strings.TrimSpace(value))
	if match == nil {
		return 0, 0, 0, false
	}
	start, err1 := strconv.ParseInt(match[1], 10, 64)
	end, err2 := strconv.ParseInt(match[2], 10, 64)
	if err1 != nil || err2 != nil || end < start {
		return 0, 0, 0, false
	}
	if match[3] != "*" {
		total, err1 = strconv.ParseInt(match[3], 10, 64)
		if err1 != nil || total <= end {
			return 0, 0, 0, false
		}
	}
	return start, end, total, true
}

func syncDir(path string) error {
	handle, err := os.Open(path)
	if err != nil {
		return err
	}
	defer handle.Close()
	return handle.Sync()
}

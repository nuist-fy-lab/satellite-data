package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/auth"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/spoolbudget"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
	"golang.org/x/sys/unix"
)

var errNoRanges = errors.New("object cannot be safely segmented")

const earthCARERangeProbeTimeout = 10 * time.Second

func rangeValidator(header http.Header) (string, bool) {
	if tag := header.Get("ETag"); strongETag(tag) {
		return "etag:" + tag, true
	}
	if modified := strings.TrimSpace(header.Get("Last-Modified")); modified != "" {
		return "last-modified:" + modified, true
	}
	return "", false
}

func rangeValidatorValue(tag string) (string, bool) {
	if strings.HasPrefix(tag, "etag:") {
		return strings.TrimPrefix(tag, "etag:"), true
	}
	if strings.HasPrefix(tag, "last-modified:") {
		return strings.TrimPrefix(tag, "last-modified:"), true
	}
	// Keep accepting checkpoints written by versions that stored a raw ETag.
	if strongETag(tag) {
		return tag, true
	}
	return "", false
}

func normalizeRangeValidator(tag string) string {
	if strings.HasPrefix(tag, "etag:") || strings.HasPrefix(tag, "last-modified:") {
		return tag
	}
	if strongETag(tag) {
		return "etag:" + tag
	}
	return tag
}

func matchesRangeValidator(header http.Header, tag string) bool {
	expected, ok := rangeValidatorValue(tag)
	if !ok {
		return false
	}
	if strings.HasPrefix(tag, "last-modified:") {
		return strings.TrimSpace(header.Get("Last-Modified")) == expected
	}
	return header.Get("ETag") == expected
}

// Nest the identity so an older downloader never appends to a sparse file.
type segmentPlan struct {
	Object partIdentity
	Prefix int64
	Chunk  int64
	Done   map[int64]string
}

func (p segmentPlan) save(path string) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err = os.WriteFile(path+".tmp", data, 0600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func (h *HTTP) downloadSegments(ctx context.Context, task model.Task, path, ready string, existing, segmentSize int64, a auth.Authorizer, watch *idleWatchdog, progress ...func(int64)) (DownloadResult, error) {
	// Probe before changing a previous single-stream checkpoint.
	probe, err := h.probeRange(ctx, task, a, earthCARERangeProbeTimeout)
	if err != nil {
		return DownloadResult{}, err
	}
	if excludedResponse(task, probe) {
		probe.Body.Close()
		return DownloadResult{}, sourceaccess.ErrEarthCAREExcluded
	}
	tag, hasValidator := rangeValidator(probe.Header)
	start, end, size, ok := parseContentRange(probe.Header.Get("Content-Range"))
	var n int64
	var readErr error
	if probe.StatusCode == 206 {
		n, readErr = io.Copy(io.Discard, io.LimitReader(probe.Body, 2))
	}
	probe.Body.Close()
	if probe.StatusCode >= 400 && probe.StatusCode != 416 {
		return DownloadResult{}, &HTTPError{Status: probe.StatusCode, RetryAfter: parseRetryAfter(probe.Header.Get("Retry-After"))}
	}
	if readErr != nil {
		return DownloadResult{}, readErr
	}
	if probe.StatusCode != 206 || !hasValidator {
		return DownloadResult{}, errNoRanges
	}
	if task.SourceID != "era5" && ok && size == 0 {
		return DownloadResult{}, errNoRanges
	}
	if n != 1 || !ok || start != 0 || end != 0 || (task.SourceID == "era5" && size != task.Size) || strongETag(task.ETag) && tag != "etag:"+task.ETag {
		return DownloadResult{}, &IntegrityError{Detail: "range probe does not match expected object"}
	}
	// Satellite catalog sizes may be rounded. Pin all ranges to the
	// exact length and strong validator returned by this probe.
	task.Size = size
	meta := path + ".json"
	plan := segmentPlan{Object: partIdentity{URLHash: urlHash(task.URL), ETag: tag, Size: size}, Chunk: segmentSize, Done: make(map[int64]string)}
	if existing > 0 {
		data, _ := os.ReadFile(meta)
		var old segmentPlan
		var stream partIdentity
		oldErr := json.Unmarshal(data, &old)
		old.Object.ETag = normalizeRangeValidator(old.Object.ETag)
		streamErr := json.Unmarshal(data, &stream)
		stream.ETag = normalizeRangeValidator(stream.ETag)
		if oldErr == nil && old.Object == plan.Object && old.Chunk == plan.Chunk && old.Done != nil && old.Prefix >= 0 && old.Prefix <= existing && existing <= size {
			plan = old
		} else if streamErr == nil && stream == plan.Object && existing < size {
			plan.Prefix = existing
		} else if err := discardPart(path, meta); err != nil {
			return DownloadResult{}, err
		}
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0640)
	if err != nil {
		return DownloadResult{}, err
	}
	defer f.Close()
	dest, err := spoolbudget.Wrap(ctx, f)
	if err != nil {
		return DownloadResult{}, err
	}
	writer, ok := dest.(io.WriterAt)
	if !ok {
		return DownloadResult{}, errNoRanges
	}
	if err = plan.save(meta); err != nil {
		return DownloadResult{}, err
	}
	var mu sync.Mutex
	report := func(n int64) {
		watch.Pulse()
		if len(progress) > 0 && progress[0] != nil {
			mu.Lock()
			progress[0](n)
			mu.Unlock()
		}
	}
	slog.Info("segmented transfer", "source", task.SourceID, "task", task.ID, "segment_bytes", plan.Chunk, "completed_segments", len(plan.Done), "prefix_bytes", plan.Prefix)
	err = plan.run(ctx, func(ctx context.Context, off, length int64) (string, error) {
		return h.fetchSegment(ctx, task, a, writer, tag, off, length, report)
	}, func(off int64, digest string) error {
		watch.Pulse()
		if err := f.Sync(); err != nil {
			return err
		}
		plan.Done[off] = digest
		return plan.save(meta)
	})
	if err != nil {
		if errors.Is(err, errNoRanges) {
			// Preserve the contiguous legacy prefix when falling back.
			if e := f.Truncate(plan.Prefix); e != nil {
				return DownloadResult{}, e
			}
			data, _ := json.Marshal(plan.Object)
			if e := os.WriteFile(meta, data, 0600); e != nil {
				return DownloadResult{}, e
			}
		}
		return DownloadResult{}, err
	}
	var before, after unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &before); err != nil {
		return DownloadResult{}, err
	}
	digest, err := plan.verify(ctx, f, watch)
	if err != nil {
		var integrity *IntegrityError
		if errors.As(err, &integrity) {
			if e := plan.save(meta); e != nil {
				return DownloadResult{}, e
			}
		}
		return DownloadResult{}, err
	}
	if err = unix.Fstat(int(f.Fd()), &after); err != nil {
		return DownloadResult{}, err
	}
	if version(&before) != version(&after) {
		return DownloadResult{}, &IntegrityError{Detail: "staging changed during readback"}
	}
	if err = f.Close(); err != nil {
		return DownloadResult{}, err
	}
	result, err := finishDownload(ctx, path, ready, size, readyIdentity{URLHash: plan.Object.URLHash, ETag: tag, SHA256: digest})
	if err == nil {
		rememberReadback(ready, task.ID, version(&after), digest)
	}
	return result, err
}

func (h *HTTP) probeRange(ctx context.Context, task model.Task, a auth.Authorizer, timeout time.Duration) (*http.Response, error) {
	probeCtx := ctx
	cancel := func() {}
	if task.SourceID == "earthcare" && timeout > 0 {
		probeCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()
	probe, err := h.get(probeCtx, task.URL, "bytes=0-0", "", a)
	if err != nil && task.SourceID == "earthcare" && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		// MAAP occasionally leaves a zero-byte range probe pending while a full
		// GET on the same asset is healthy. Let Download fall back to its
		// checkpointed single stream instead of cooling the whole source.
		return nil, errNoRanges
	}
	return probe, err
}

// Grow from four to eight only after clean completions. Each worker streams
// through a small buffer, never a chunk-sized allocation.
func (p segmentPlan) run(ctx context.Context, fetch func(context.Context, int64, int64) (string, error), commit func(int64, string) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		off  int64
		hash string
		err  error
	}
	results := make(chan result, 8)
	next, limit, active := p.Prefix, 4, 0
	var failure error
	for {
		for failure == nil && ctx.Err() == nil && active < limit && next < p.Object.Size {
			off := next
			length := min(p.Chunk, p.Object.Size-off)
			next += length
			if p.Done[off] != "" {
				continue
			}
			active++
			go func() { hash, err := fetch(ctx, off, length); results <- result{off, hash, err} }()
		}
		if active == 0 {
			break
		}
		r := <-results
		active--
		if r.err == nil {
			if err := commit(r.off, r.hash); err != nil {
				failure = err
				cancel()
			}
		}
		if r.err != nil {
			// Stop scheduling, but let healthy siblings finish their checkpoints
			// after a transient network failure. Never mask a later hard error.
			if failure == nil {
				failure = r.err
			}
			if !retrySegment(r.err) {
				if ctx.Err() == nil {
					failure = r.err
				}
				cancel()
			}
		}
		if r.err == nil && limit < 8 {
			limit++
		}
	}
	if failure != nil {
		return failure
	}
	return ctx.Err()
}

func retrySegment(err error) bool {
	if errors.Is(err, sourceaccess.ErrEarthCAREExcluded) {
		return false
	}
	var status *HTTPError
	if errors.As(err, &status) {
		return status.Status >= 500 && status.RetryAfter == 0
	}
	var integrity *IntegrityError
	var file *os.PathError
	return !errors.Is(err, errNoRanges) && !errors.Is(err, spoolbudget.ErrFull) && !errors.As(err, &integrity) && !errors.As(err, &file) && !errors.Is(err, context.Canceled) && !errors.Is(err, io.ErrShortWrite)
}

// WithSegmentRecycling leaves single-stream downloads unchanged.
func (h *HTTP) WithSegmentRecycling() *HTTP {
	clone := *h
	clone.recycleSegments = true
	return &clone
}

func (h *HTTP) segmentPolicy(attempt int) LowThroughputPolicy {
	if h.recycleSegments {
		// Bound route changes even when every available route is slow.
		// Progress on the final stream is preferable to endless reconnects.
		if attempt >= 3 {
			return LowThroughputPolicy{}
		}
		return LowThroughputPolicy{StartupGrace: 20 * time.Second, Window: 20 * time.Second, Sustain: 20 * time.Second, Threshold: func() int64 { return 64 << 10 }}
	}
	if attempt != 0 || !h.lowThroughput.enabled() {
		return LowThroughputPolicy{}
	}
	policy := h.lowThroughput
	policy.Threshold = func() int64 { return max(64<<10, h.lowThroughput.Threshold()/8) }
	return policy
}

func (h *HTTP) fetchSegment(ctx context.Context, task model.Task, a auth.Authorizer, dst io.WriterAt, tag string, off, length int64, report func(int64)) (string, error) {
	// The validator and exact Content-Range bind every suffix to the same object.
	digest := sha256.New()
	end := off + length
	consecutive := 0
	for attempt := 0; ; attempt++ {
		before := off
		pulse := func(n int64) { off += n; report(n) }
		sum, err := h.segmentAttempt(ctx, task, a, dst, tag, off, end-off, pulse, attempt, digest)
		if err == nil || ctx.Err() != nil || !retrySegment(err) || attempt >= 11 {
			return sum, err
		}
		if off == end {
			// A missing framing check cannot be retried with an empty range.
			return "", err
		}
		if off == before {
			consecutive++
		} else {
			consecutive = 0
		}
		if consecutive >= 3 {
			return "", err
		}
		slog.Warn("retry segment", "source", task.SourceID, "task", task.ID, "offset", off, "attempt", attempt+2, "cause", fmt.Sprintf("%T", err))
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Duration(attempt+1) * time.Second):
		}
	}
}

func (h *HTTP) segmentAttempt(ctx context.Context, task model.Task, a auth.Authorizer, dst io.WriterAt, tag string, off, length int64, report func(int64), attempt int, digest hash.Hash) (string, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timeout := h.idleTimeout
	if timeout <= 0 || timeout > 2*time.Minute {
		timeout = 2 * time.Minute
	}
	idle := newIdleWatchdog(timeout, cancel)
	defer idle.Stop()
	span := fmt.Sprintf("bytes=%d-%d", off, off+length-1)
	ifRange, ok := rangeValidatorValue(tag)
	if !ok {
		return "", errNoRanges
	}
	resp, err := h.get(ctx, task.URL, span, ifRange, a)
	if err != nil {
		if ctx.Err() != nil {
			return "", context.Cause(ctx)
		}
		return "", err
	}
	defer resp.Body.Close()
	if excludedResponse(task, resp) {
		return "", sourceaccess.ErrEarthCAREExcluded
	}
	if resp.StatusCode == 200 && !matchesRangeValidator(resp.Header, tag) && (resp.Header.Get("ETag") != "" || resp.Header.Get("Last-Modified") != "") {
		return "", &IntegrityError{Detail: "object changed during segmented transfer"}
	}
	if resp.StatusCode == 200 || resp.StatusCode == 416 {
		return "", errNoRanges
	}
	if resp.StatusCode != 206 {
		return "", &HTTPError{Status: resp.StatusCode, RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}
	}
	start, end, size, ok := parseContentRange(resp.Header.Get("Content-Range"))
	encoding := resp.Header.Get("Content-Encoding")
	if !ok || start != off || end != off+length-1 || size != task.Size || !matchesRangeValidator(resp.Header, tag) || resp.ContentLength >= 0 && resp.ContentLength != length || encoding != "" && !strings.EqualFold(encoding, "identity") {
		return "", &IntegrityError{Detail: "segment identity or range mismatch"}
	}
	slow := newThroughputWatchdog(h.segmentPolicy(attempt), cancel)
	defer slow.Stop()
	target := progressWriter{Writer: io.MultiWriter(io.NewOffsetWriter(dst, off), digest), report: func(n int64) { idle.Pulse(); slow.Add(n); report(n) }}
	n, err := io.CopyBuffer(target, io.LimitReader(resp.Body, length), make([]byte, transferBufferSize))
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	if err != nil {
		return "", err
	}
	if n != length {
		return "", io.ErrUnexpectedEOF
	}
	if _, err = io.ReadFull(resp.Body, make([]byte, 1)); err != io.EOF {
		return "", &IntegrityError{Detail: "invalid segment framing"}
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func (p segmentPlan) verify(ctx context.Context, f *os.File, watch *idleWatchdog) (string, error) {
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if info.Size() != p.Object.Size {
		clear(p.Done)
		return "", &IntegrityError{Detail: "staging size mismatch"}
	}
	whole := sha256.New()
	buf := make([]byte, transferBufferSize)
	for off := int64(0); off < p.Object.Size; {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		length := min(p.Chunk, p.Object.Size-off)
		if off < p.Prefix {
			length = min(length, p.Prefix-off)
		}
		part := sha256.New()
		w := progressWriter{Writer: io.MultiWriter(whole, part), report: func(int64) { watch.Pulse() }}
		n, err := io.CopyBuffer(w, io.NewSectionReader(f, off, length), buf)
		if err != nil {
			return "", err
		}
		if n != length || off >= p.Prefix && hex.EncodeToString(part.Sum(nil)) != p.Done[off] {
			delete(p.Done, off)
			return "", &IntegrityError{Detail: "segment failed readback"}
		}
		off += length
	}
	return hex.EncodeToString(whole.Sum(nil)), nil
}

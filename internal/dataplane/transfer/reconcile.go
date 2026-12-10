package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/auth"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
)

// ReconcileArchive compares an existing publication with an authoritative
// asset stream. The stream is never written to staging or to the archive.
func (h *HTTP) ReconcileArchive(ctx context.Context, task model.Task, archiveRoot string, authorizer auth.Authorizer) (PromoteResult, error) {
	if err := ValidateTaskPaths(task.Name, task.RelativeDir); err != nil {
		return PromoteResult{}, err
	}
	if task.Size <= 0 || task.Size == math.MaxInt64 {
		return PromoteResult{}, &IntegrityError{Detail: "archive check requires an official file size"}
	}
	if _, err := httpsURL(task.URL); err != nil {
		return PromoteResult{}, err
	}
	root, err := os.OpenRoot(archiveRoot)
	if err != nil {
		return PromoteResult{}, err
	}
	defer root.Close()
	relative := filepath.Join(task.RelativeDir, task.Name)
	info, err := root.Lstat(relative)
	if err != nil {
		return PromoteResult{}, err
	}
	if !info.Mode().IsRegular() || info.Size() != task.Size {
		return PromoteResult{}, &IntegrityError{Detail: "archive file type or size disagrees with the task"}
	}
	local, err := root.Open(relative)
	if err != nil {
		return PromoteResult{}, err
	}
	defer local.Close()
	opened, err := local.Stat()
	if err != nil {
		return PromoteResult{}, err
	}
	if !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		return PromoteResult{}, &IntegrityError{Detail: "archive file changed before the check"}
	}

	ctx, deadline := context.WithTimeout(ctx, 10*time.Minute)
	defer deadline()
	request, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	watchdog := newIdleWatchdog(h.idleTimeout, cancel)
	defer func() { watchdog.Stop() }()
	resp, err := h.request(request, task.URL, 0, "", authorizer)
	if err != nil {
		if cause := context.Cause(request); cause != nil {
			return PromoteResult{}, cause
		}
		return PromoteResult{}, errors.New("could not read official archive reference")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return PromoteResult{}, &HTTPError{Status: resp.StatusCode, RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}
	}
	if resp.ContentLength >= 0 && resp.ContentLength != task.Size {
		return PromoteResult{}, &IntegrityError{Detail: "official asset size changed"}
	}
	officialHash := sha256.New()
	buffer := make([]byte, transferBufferSize)
	count, err := io.CopyBuffer(progressWriter{officialHash, func(int64) { watchdog.Pulse() }}, io.LimitReader(resp.Body, task.Size+1), buffer)
	if err != nil {
		if cause := context.Cause(request); cause != nil {
			return PromoteResult{}, cause
		}
		return PromoteResult{}, errors.New("official archive stream was interrupted")
	}
	watchdog.Stop()
	watchdog = nil
	if count != task.Size {
		return PromoteResult{}, errors.New("official archive stream length disagrees with the task")
	}
	localHash := sha256.New()
	count, err = io.CopyBuffer(localHash, io.LimitReader(local, info.Size()+1), buffer)
	if err != nil {
		return PromoteResult{}, err
	}
	current, err := root.Lstat(relative)
	if err != nil {
		return PromoteResult{}, err
	}
	if count != info.Size() || !os.SameFile(info, current) || info.Size() != current.Size() || info.ModTime() != current.ModTime() {
		return PromoteResult{}, &IntegrityError{Detail: "archive file changed during the check"}
	}
	digest := hex.EncodeToString(localHash.Sum(nil))
	if digest != hex.EncodeToString(officialHash.Sum(nil)) {
		return PromoteResult{}, &IntegrityError{Detail: "local archive SHA-256 differs from the official asset"}
	}
	return PromoteResult{Path: filepath.Join(archiveRoot, relative), Size: info.Size(), SHA256: digest}, nil
}

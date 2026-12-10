package transfer

import (
	"bufio"
	"bytes"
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

type ArchiveCheck struct {
	LookupSHA256 func(ctx context.Context, path string, mtimeNS int64) (string, error)
	Resolve      func(context.Context) (*HTTP, auth.Authorizer, error)
	OnProgress   func(int64)
}

// ReconcileArchive verifies an existing publication against a recorded
// official proof or the authoritative asset stream, with no staging file.
func ReconcileArchive(ctx context.Context, task model.Task, archiveRoot string, check ArchiveCheck) (PromoteResult, error) {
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
	if !os.SameFile(info, opened) || !opened.Mode().IsRegular() ||
		info.Size() != opened.Size() || !info.ModTime().Equal(opened.ModTime()) {
		return PromoteResult{}, &IntegrityError{Detail: "archive file changed before the check"}
	}

	path := filepath.Join(archiveRoot, relative)
	var knownSHA256 string
	if check.LookupSHA256 != nil {
		knownSHA256, err = check.LookupSHA256(ctx, path, info.ModTime().UnixNano())
		if err != nil {
			return PromoteResult{}, err
		}
	}
	digest := sha256.New()
	buffer := make([]byte, transferBufferSize)
	if knownSHA256 == "" {
		if check.Resolve == nil {
			return PromoteResult{}, errors.New("no route resolver for official archive reference")
		}
		client, authorizer, err := check.Resolve(ctx)
		if err != nil {
			return PromoteResult{}, err
		}
		writer := archiveMatchWriter{local: bufio.NewReaderSize(local, len(buffer)), buffer: make([]byte, len(buffer)), digest: digest}
		if err := client.compareOfficialArchive(ctx, task, authorizer, writer, buffer, check.OnProgress); err != nil {
			return PromoteResult{}, err
		}
	} else {
		count, err := io.CopyBuffer(digest, io.LimitReader(local, info.Size()+1), buffer)
		if err != nil {
			return PromoteResult{}, err
		}
		if count != info.Size() {
			return PromoteResult{}, &IntegrityError{Detail: "archive file changed during the check"}
		}
	}
	current, err := root.Lstat(relative)
	if err != nil {
		return PromoteResult{}, err
	}
	if !os.SameFile(info, current) || info.Size() != current.Size() || !info.ModTime().Equal(current.ModTime()) {
		return PromoteResult{}, &IntegrityError{Detail: "archive file changed during the check"}
	}
	sha := hex.EncodeToString(digest.Sum(nil))
	if knownSHA256 != "" && sha != knownSHA256 {
		return PromoteResult{}, &IntegrityError{Detail: "local archive SHA-256 differs from the verified index"}
	}
	return PromoteResult{Path: path, Size: info.Size(), SHA256: sha}, nil
}

func (h *HTTP) compareOfficialArchive(ctx context.Context, task model.Task, authorizer auth.Authorizer, writer archiveMatchWriter, buffer []byte, onProgress func(int64)) error {
	// Allow large assets on a progressing slow link more time than small
	// assets, while retaining the no-progress watchdog and a hard ceiling.
	budget := min(30, 10+time.Duration(task.Size/(64<<20))) * time.Minute
	ctx, deadline := context.WithTimeout(ctx, budget)
	defer deadline()
	request, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	watchdog := newIdleWatchdog(h.idleTimeout, cancel)
	defer watchdog.Stop()
	resp, err := h.request(request, task.URL, 0, "", authorizer)
	if err != nil {
		if cause := context.Cause(request); cause != nil {
			return cause
		}
		return errors.New("could not read official archive reference")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &HTTPError{Status: resp.StatusCode, RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}
	}
	if resp.ContentLength >= 0 && resp.ContentLength != task.Size {
		return &IntegrityError{Detail: "official asset size changed"}
	}
	count, err := io.CopyBuffer(progressWriter{writer, func(n int64) {
		watchdog.Pulse()
		if onProgress != nil && n > 0 {
			onProgress(n)
		}
	}}, io.LimitReader(resp.Body, task.Size+1), buffer)
	if err != nil {
		var integrity *IntegrityError
		if errors.As(err, &integrity) || errors.Is(err, os.ErrPermission) {
			return err
		}
		if cause := context.Cause(request); cause != nil {
			return cause
		}
		return errors.New("official archive stream or local file read was interrupted")
	}
	if count != task.Size {
		return errors.New("official archive stream length disagrees with the task")
	}
	return nil
}

type archiveMatchWriter struct {
	local  io.Reader
	buffer []byte
	digest io.Writer
}

func (w archiveMatchWriter) Write(data []byte) (int, error) {
	local := w.buffer[:len(data)]
	if _, err := io.ReadFull(w.local, local); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return len(data), &IntegrityError{Detail: "archive stream lengths differ"}
		}
		return len(data), err
	}
	if !bytes.Equal(local, data) {
		return len(data), &IntegrityError{Detail: "local archive content differs from the official asset"}
	}
	return w.digest.Write(data)
}

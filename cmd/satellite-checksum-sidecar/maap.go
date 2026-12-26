package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/archivepublish"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/transfer"
	"github.com/nuist-fy-lab/satellite-data/internal/earthcarearchive"
)

const auditEndpoint = "http://unix/maap-audit"

// Only the coordinator advances the cursor and submits receipts. Parallel
// file reads share one budget and never overlap the downloader audit sweep.
func (s *sidecar) auditMAAP(ctx context.Context, until time.Time) error {
	var after string
	var pending []byte
	if err := s.state.QueryRowContext(ctx, "SELECT after_path,pending FROM maap_checkpoint WHERE id=1").Scan(&after, &pending); err != nil {
		return err
	}
	if len(pending) > 0 {
		if _, _, err := s.replayReceipts(ctx, pending); err != nil {
			return err
		}
	}
	var accepted, failed, stale int
	defer func() {
		if accepted+failed+stale > 0 {
			slog.Info("EarthCARE historical audit", "local", accepted, "retry", failed, "stale", stale, "read_limit_mibps", s.pacer.Rate()>>20)
		}
	}()
	for time.Now().Before(until) {
		page, err := s.maapPage(ctx, after)
		if err != nil {
			return err
		}
		for batch := range slices.Chunk(page.Files, max(1, s.workers)) {
			if !time.Now().Before(until) {
				return nil
			}
			var wg sync.WaitGroup
			errs := make([]error, len(batch))
			for i, f := range batch {
				wg.Go(func() {
					result, err := transfer.AuditEarthCAREWithPacer(ctx, page.Root, f.Path, f.Size, f.MtimeNS, s.pacer)
					errs[i] = err
					if err == nil {
						batch[i].SHA256 = result.SHA256
						batch[i].Proof = archivepublish.LocalProof(f.Path)
					}
				})
			}
			wg.Wait()
			var receipts []earthcarearchive.AuditFile
			for i, f := range batch {
				if errs[i] != nil {
					failed++
					if failed <= 3 {
						slog.Warn("EarthCARE file deferred", "file", filepath.Base(f.Path), "error", errs[i])
					}
					continue
				}
				receipts = append(receipts, f)
			}
			// Persist successful peers even if another read was interrupted. On
			// cancellation keep the old cursor so the interrupted read remains due.
			if ctx.Err() == nil {
				after = batch[len(batch)-1].Path
			}
			var data []byte
			if len(receipts) > 0 {
				data, err = json.Marshal(receipts)
				if err != nil {
					return err
				}
			}
			if err := s.checkpointMAAP(context.WithoutCancel(ctx), after, data); err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if len(data) > 0 {
				ok, conflicts, err := s.replayReceipts(ctx, data)
				if err != nil {
					return err
				}
				accepted += ok
				stale += conflicts
			}
		}
		if err := s.checkpointMAAP(ctx, page.Next, nil); err != nil {
			return err
		}
		if page.Next == "" {
			return nil
		}
		after = page.Next
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.metaDelay):
		}
	}
	return nil
}

func (s *sidecar) checkpointMAAP(ctx context.Context, after string, pending []byte) error {
	_, err := s.state.ExecContext(ctx, "UPDATE maap_checkpoint SET after_path=?,pending=? WHERE id=1", after, pending)
	return err
}

func (s *sidecar) maapPage(ctx context.Context, after string) (earthcarearchive.AuditPage, error) {
	var p earthcarearchive.AuditPage
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, auditEndpoint+"?jaxa=1&after="+url.QueryEscape(after), nil)
	if err != nil {
		return p, err
	}
	resp, err := s.archive.Do(req)
	if err != nil {
		return p, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return p, fmt.Errorf("MAAP inventory HTTP %d", resp.StatusCode)
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&p)
	return p, err
}

// Old checkpoints contain one JSON object. A batch stays durable until
// all receipts are acknowledged. A replayed receipt is idempotent (409).
func (s *sidecar) replayReceipts(ctx context.Context, data []byte) (int, int, error) {
	files := []json.RawMessage{data}
	if len(data) > 0 && data[0] == '[' {
		if err := json.Unmarshal(data, &files); err != nil {
			return 0, 0, err
		}
	}
	accepted := 0
	for _, file := range files {
		ok, err := s.deliverMAAP(ctx, file)
		if err != nil {
			return 0, 0, err
		}
		if ok {
			accepted++
		}
	}
	_, err := s.state.ExecContext(ctx, "UPDATE maap_checkpoint SET pending=NULL WHERE id=1")
	return accepted, len(files) - accepted, err
}

func (s *sidecar) deliverMAAP(ctx context.Context, data []byte) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, auditEndpoint, bytes.NewReader(data))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.archive.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	// A conflict means the inventory changed or a proof already exists.
	// A fresh pass will pick up any replacement with its new fingerprint.
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusConflict {
		return false, fmt.Errorf("MAAP receipt HTTP %d", resp.StatusCode)
	}
	return resp.StatusCode == http.StatusNoContent, nil
}

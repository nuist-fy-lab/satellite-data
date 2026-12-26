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
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/transfer"
	"github.com/nuist-fy-lab/satellite-data/internal/earthcarearchive"
)

const auditEndpoint = "http://unix/maap-audit"

// Use the existing worker's idle interval. Finish a started file before
// yielding to downloader audits, and never run two archive reads in parallel.
func (s *sidecar) auditMAAP(ctx context.Context, until time.Time) error {
	var after string
	var pending []byte
	if err := s.state.QueryRowContext(ctx, "SELECT after_path,pending FROM maap_checkpoint WHERE id=1").Scan(&after, &pending); err != nil {
		return err
	}
	if len(pending) > 0 {
		if _, err := s.deliverMAAP(ctx, pending); err != nil {
			return err
		}
	}
	var accepted, failed, stale int
	defer func() {
		if accepted+failed+stale > 0 {
			slog.Info("EarthCARE historical audit", "local", accepted, "retry", failed, "stale", stale)
		}
	}()
	for time.Now().Before(until) {
		page, err := s.maapPage(ctx, after)
		if err != nil {
			return err
		}
		for _, f := range page.Files {
			if time.Now().After(until) {
				return nil
			}
			result, err := transfer.AuditEarthCARE(ctx, page.Root, f.Path, f.Size, f.MtimeNS, s.rate)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				failed++
				if failed <= 3 {
					slog.Warn("EarthCARE file deferred", "file", filepath.Base(f.Path), "error", err)
				}
				if err := s.checkpointMAAP(ctx, f.Path, nil); err != nil {
					return err
				}
				continue
			}
			f.SHA256 = result.SHA256
			data, err := json.Marshal(f)
			if err != nil {
				return err
			}
			// Save the digest before attempting IPC. A socket outage or restart
			// only replays the receipt, even for a multi-gigabyte file.
			if err := s.checkpointMAAP(ctx, f.Path, data); err != nil {
				return err
			}
			ok, err := s.deliverMAAP(ctx, data)
			if err != nil {
				return err
			}
			if ok {
				accepted++
			} else {
				stale++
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
	_, err = s.state.ExecContext(ctx, "UPDATE maap_checkpoint SET pending=NULL WHERE id=1")
	return resp.StatusCode == http.StatusNoContent, err
}

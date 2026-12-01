package httpapi

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

type reanalysisInventoryBody struct {
	compressed []byte
	plainSize  int
}

type reanalysisInventoryCache struct {
	latest atomic.Pointer[reanalysisInventoryBody]
}

func (c *reanalysisInventoryCache) start(ctx context.Context, store *state.Store) {
	refresh := func() {
		read, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		if err := c.refresh(read, store); err != nil && ctx.Err() == nil {
			slog.Warn("refresh reanalysis inventory", "error", err)
		}
	}

	// Prime the response before listening, so the first request is also a copy.
	refresh()
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				refresh()
			}
		}
	}()
}

func (c *reanalysisInventoryCache) refresh(ctx context.Context, store *state.Store) error {
	inventory, err := store.OnDemandInventory(ctx, "")
	if err != nil {
		return err
	}
	plain, err := json.Marshal(inventory)
	if err != nil {
		return err
	}
	var compressed bytes.Buffer
	zip, err := gzip.NewWriterLevel(&compressed, gzip.BestSpeed)
	if err != nil {
		return err
	}
	if _, err := zip.Write(plain); err != nil {
		_ = zip.Close()
		return err
	}
	if err := zip.Close(); err != nil {
		return err
	}
	c.latest.Store(&reanalysisInventoryBody{plainSize: len(plain), compressed: compressed.Bytes()})
	return nil
}

func (c *reanalysisInventoryCache) write(w http.ResponseWriter) bool {
	latest := c.latest.Load()
	if latest == nil {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if _, acceptsGzip := w.(*gzipResponseWriter); acceptsGzip {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", strconv.Itoa(len(latest.compressed)))
		_, _ = w.Write(latest.compressed)
		return true
	}
	reader, err := gzip.NewReader(bytes.NewReader(latest.compressed))
	if err != nil {
		return false
	}
	defer reader.Close()
	w.Header().Set("Content-Length", strconv.Itoa(latest.plainSize))
	_, _ = io.Copy(w, reader)
	return true
}

package httpapi

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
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
	latest atomic.Pointer[reanalysisInventorySnapshot]
}

type reanalysisInventorySnapshot struct {
	full, summary reanalysisInventoryBody
	groups        map[string]*unclassifiedInventoryGroup
}

type unclassifiedInventorySummary struct {
	Dataset  string `json:"dataset"`
	Files    int    `json:"files"`
	Bytes    int64  `json:"bytes"`
	Revision string `json:"revision"`
}

type unclassifiedInventoryGroup struct {
	unclassifiedInventorySummary
	files []unclassifiedInventoryFile
}

type unclassifiedInventoryFile struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	State string `json:"state"`
}

const unclassifiedInventoryPageSize = 50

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
	snapshot, err := prepareReanalysisInventorySnapshot(inventory)
	if err == nil {
		c.latest.Store(snapshot)
	}
	return err
}

func prepareReanalysisInventorySnapshot(inventory state.ERA5Inventory) (*reanalysisInventorySnapshot, error) {
	full, err := encodeReanalysisInventory(inventory)
	if err != nil {
		return nil, err
	}
	snapshot := &reanalysisInventorySnapshot{full: full, groups: make(map[string]*unclassifiedInventoryGroup)}
	summary := struct {
		state.ERA5Inventory
		Unclassified []unclassifiedInventorySummary `json:"unclassified"`
	}{ERA5Inventory: inventory, Unclassified: []unclassifiedInventorySummary{}}
	summary.Files = make([]state.ERA5InventoryFile, 0)
	for _, file := range inventory.Files {
		if file.Verified {
			summary.Files = append(summary.Files, file)
			continue
		}
		group := snapshot.groups[file.Dataset]
		if group == nil {
			group = &unclassifiedInventoryGroup{}
			group.Dataset = file.Dataset
			snapshot.groups[file.Dataset] = group
		}
		group.Files++
		group.Bytes += file.Bytes
		group.files = append(group.files, unclassifiedInventoryFile{Name: file.Name, Bytes: file.Bytes, State: file.State})
	}
	for _, group := range snapshot.groups {
		hash := sha256.New()
		for _, file := range group.files {
			_, _ = io.WriteString(hash, file.Name+"\x00"+file.State+"\x00"+strconv.FormatInt(file.Bytes, 10)+"\x00")
		}
		group.Revision = fmt.Sprintf("%x", hash.Sum(nil))
		summary.Unclassified = append(summary.Unclassified, group.unclassifiedInventorySummary)
	}
	sort.Slice(summary.Unclassified, func(i, j int) bool { return summary.Unclassified[i].Dataset < summary.Unclassified[j].Dataset })
	snapshot.summary, err = encodeReanalysisInventory(summary)
	return snapshot, err
}

func encodeReanalysisInventory(value any) (reanalysisInventoryBody, error) {
	plain, err := json.Marshal(value)
	if err != nil {
		return reanalysisInventoryBody{}, err
	}
	var compressed bytes.Buffer
	zip, err := gzip.NewWriterLevel(&compressed, gzip.BestSpeed)
	if err != nil {
		return reanalysisInventoryBody{}, err
	}
	if _, err := zip.Write(plain); err != nil {
		_ = zip.Close()
		return reanalysisInventoryBody{}, err
	}
	if err := zip.Close(); err != nil {
		return reanalysisInventoryBody{}, err
	}
	return reanalysisInventoryBody{plainSize: len(plain), compressed: compressed.Bytes()}, nil
}

func (c *reanalysisInventoryCache) write(w http.ResponseWriter, r *http.Request) bool {
	latest := c.latest.Load()
	if latest == nil {
		return false
	}
	query := r.URL.Query()
	if dataset := query.Get("unclassified"); dataset != "" {
		latest.writeUnclassifiedPage(w, dataset, query.Get("revision"), query.Get("offset"))
		return true
	}
	if query.Get("view") == "summary" {
		return latest.summary.write(w)
	}
	return latest.full.write(w)
}

func (s *reanalysisInventorySnapshot) writeUnclassifiedPage(w http.ResponseWriter, dataset, revision, rawOffset string) {
	group := s.groups[dataset]
	if group == nil || group.Revision != revision {
		writeError(w, http.StatusConflict, errors.New("库存已更新，请刷新库存后重试"))
		return
	}
	offset, err := strconv.Atoi(rawOffset)
	if err != nil || offset < 0 || offset >= len(group.files) {
		writeError(w, http.StatusBadRequest, errors.New("invalid inventory offset"))
		return
	}
	end := min(offset+unclassifiedInventoryPageSize, len(group.files))
	writeJSON(w, http.StatusOK, struct {
		Files []unclassifiedInventoryFile `json:"files"`
	}{Files: group.files[offset:end]})
}

func (body reanalysisInventoryBody) write(w http.ResponseWriter) bool {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if _, acceptsGzip := w.(*gzipResponseWriter); acceptsGzip {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", strconv.Itoa(len(body.compressed)))
		_, _ = w.Write(body.compressed)
		return true
	}
	reader, err := gzip.NewReader(bytes.NewReader(body.compressed))
	if err != nil {
		return false
	}
	defer reader.Close()
	w.Header().Set("Content-Length", strconv.Itoa(body.plainSize))
	_, _ = io.Copy(w, reader)
	return true
}

package era5daily

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// Only pass diagnostic codes here, never upstream error text or URLs.
type GEEFailure struct {
	DurationMS int64  `json:"duration_ms"`
	Received   int64  `json:"received_bytes"`
	Expected   int64  `json:"expected_bytes,omitempty"`
	Detail     string `json:"detail,omitempty"`
	Reason     string `json:"reason"`
	Hours      []int  `json:"hours_utc"`
	Attempt    int    `json:"attempt,omitempty"`
	Route      string `json:"route,omitempty"`
	Status     int    `json:"http_status,omitempty"`
	Outcome    string `json:"outcome"`
}

func (p *GEEProgress) RecordFailure(event GEEFailure) {
	if p.runtime == nil || p.runtime.FailureLog == "" {
		return
	}
	if event.Hours == nil {
		event.Hours = p.batch.Hours
	}
	entry := struct {
		Time     time.Time `json:"time"`
		Order    int64     `json:"order_id"`
		Batch    int64     `json:"batch_id"`
		Day      string    `json:"day"`
		Variable string    `json:"variable"`
		Levels   []int     `json:"levels"`
		GEEFailure
	}{time.Now().UTC(), p.activity.OrderID, p.batchID, p.batch.Start, p.batch.Variable.ID, p.batch.Levels, event}
	if err := p.runtime.appendFailure(entry); err != nil {
		slog.Error("write ERA5 GEE failure log", "order", entry.Order, "batch", entry.Batch, "event", event, "error", err)
	}
}

const failureLogLimit = 16 << 20

// The single control plane owns this journal, independently of process logs.
func (r *Runtime) appendFailure(entry any) error {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	path := r.FailureLog
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if info != nil && info.Size() >= failureLogLimit {
		for i := 3; i >= 1; i-- {
			src := path
			if i > 1 {
				src += "." + strconv.Itoa(i-1)
			}
			if err := os.Rename(src, path+"."+strconv.Itoa(i)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	return errors.Join(json.NewEncoder(f).Encode(entry), f.Close())
}

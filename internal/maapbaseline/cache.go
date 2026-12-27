package maapbaseline

import (
	_ "embed"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"time"
)

// Available Baselines from URL, 2026-12-27. Used only until a validated chart is loaded.
//
//go:embed available.json
var bundled []byte
var fallback = func() map[string][]Revision {
	var products map[string][]Revision
	if err := json.Unmarshal(bundled, &products); err != nil {
		panic(err)
	}
	return products
}()

func (s *Snapshot) Revisions(product string) ([]Revision, bool) {
	if s != nil {
		r, ok := s.Products[product]
		return r, ok
	}
	r, ok := fallback[product]
	return r, ok
}

// 19:15 UTC, 03:15 China Standard Time. Recompute after each fetch.
func untilSync(now time.Time) time.Duration {
	next := now.UTC().Truncate(24 * time.Hour).Add(19*time.Hour + 15*time.Minute)
	if !next.After(now) {
		next = next.Add(24 * time.Hour)
	}
	return next.Sub(now)
}

// Keep only Plotly data, never the surrounding scripts. Revalidate on restart.
func saveChart(path string, traces []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".maap-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(traces); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func (f *Feed) restore(path string) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil || stat.Size() > maxBytes {
		return
	}
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || !json.Valid(data) {
		return
	}
	_ = f.publish(data, stat.ModTime().UTC(), true)
}

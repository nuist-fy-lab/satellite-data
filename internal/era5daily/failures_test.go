package era5daily

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestGEEFailureJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private", "failures.jsonl")
	batch := Batch{Start: "2024-01-01", Variable: Variables[0], Hours: []int{1, 3}, Levels: []int{0}}
	var workers sync.WaitGroup
	for cycle := range 2 {
		r := &Runtime{FailureLog: path}
		p, finish := r.StartGEE(31, 72, batch)
		for hour := range 24 {
			workers.Go(func() {
				p.RecordFailure(GEEFailure{Reason: "network", Outcome: "retry", Hours: []int{hour}})
				p.FinishHour(false)
			})
		}
		workers.Wait()
		p.RecordFailure(GEEFailure{Reason: "fetch_error", Outcome: "cds_fallback"})
		finish()
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		s := bufio.NewScanner(f)
		n := 0
		for s.Scan() {
			var line struct {
				Order int64 `json:"order_id"`
				Batch int64 `json:"batch_id"`
				GEEFailure
			}
			if err := json.Unmarshal(s.Bytes(), &line); err != nil || line.Order != 31 || line.Batch != 72 || len(line.Hours) == 0 || (line.Outcome == "cds_fallback" && len(line.Hours) != 2) {
				t.Fatalf("invalid entry %s", s.Text())
			}
			n++
		}
		f.Close()
		if s.Err() != nil || n != 25*(cycle+1) {
			t.Fatalf("lines %d: %v", n, s.Err())
		}
	}
	r := &Runtime{FailureLog: path}
	for range 4 {
		if err := os.Truncate(path, failureLogLimit); err != nil {
			t.Fatal(err)
		}
		if err := r.appendFailure(GEEFailure{Reason: "network"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, suffix := range []string{"", ".1", ".2", ".3"} {
		info, err := os.Stat(path + suffix)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("unexpected rotation permissions: %v %v", info, err)
		}
	}
	if _, err := os.Stat(path + ".4"); !os.IsNotExist(err) {
		t.Fatal("retained too many logs")
	}
}

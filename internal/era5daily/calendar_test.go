package era5daily

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCalendarEventSurvivesRestartAndRacingScan(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "index.json")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	open := func() *Runtime { r := &Runtime{Root: root}; r.StartCalendarIndex(ctx, path); return r }
	r := open()
	before := r.Calendar()
	if before == nil || !before.Building {
		t.Fatal("cold snapshot missing")
	}
	v := Variables[0]
	const day = "2025-01-02"
	f := filepath.Join(root, "day.nc")
	if err := os.WriteFile(f, []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(f)
	entry := archiveDay{File: "day.nc", Stamp: fmt.Sprintf("1:2:4:%d:0", info.ModTime().UnixNano()), Masks: map[int]uint32{0: 3}}
	r.applyDays(calendarFiles{v.ID: {day: entry}})
	r.reconcileVariable(v.ID, nil, map[string]archiveDay{day: {Stamp: "stale"}})
	if len(before.Files) != 0 {
		t.Fatal("mutated published snapshot")
	}
	restored := open()
	if got := restored.Calendar().Summary([]Variable{v}, 2025, 0).Days[day][v.ID].Hours; got != 2 {
		t.Fatalf("lost event: %d", got)
	}
	restored.reconcileVariable(v.ID, restored.Calendar().Files[v.ID], nil)
	if len(open().Calendar().Files[v.ID]) != 0 {
		t.Fatal("deleted day returned")
	}
}

func TestCalendarEventStream(t *testing.T) {
	py := os.Getenv("ERA5_TEST_PYTHON")
	if py == "" {
		t.Skip("requires NetCDF test environment")
	}
	root := t.TempDir()
	r := &Runtime{Root: root, Python: py}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r.StartCalendarIndex(ctx, filepath.Join(root, "index.json"))
	v := Variables[0]
	raster := filepath.Join(root, "day.npy")
	cmd := exec.Command(py, "-c", `import numpy as np,sys
b=sys.argv[2]
np.save(sys.argv[1],np.ones((721,1440),dtype=[(b,"f4"),(b+"_valid","u1")]))`, raster, v.Band)
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	b := Batch{Start: "2025-01-02", Variable: v, Levels: []int{0}}
	if n, err := r.MergeGEE(t.Context(), b, map[int]string{3: raster}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if len(r.Calendar().Day(v, b.Start).Hours[3]) != 1 {
		t.Fatal("missing live event")
	}
	if err := r.refreshCalendar(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r.Calendar().Building || len(r.Calendar().Day(v, b.Start).Hours[3]) != 1 {
		t.Fatal("reconciliation lost event")
	}
}

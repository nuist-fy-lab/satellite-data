package archiveevent

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/nuist-fy-lab/satellite-data/internal/archivepublish"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/store"
)

func TestDownloadedEarthCAREOutboxRetainsCatalogueReference(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	path := filepath.Join(root, "queue.sqlite")
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	spec := model.TaskSpec{Key: "ec", SourceID: "earthcare", CollectionID: "earthcare:maap:CPR_FMR_2A", GranuleID: "earthcare:scene", AssetID: "enclosure_h5", Name: "scene.h5", URL: "https://example.test/scene.h5", Size: 4, RelativeDir: "product/20260710"}
	task, _, err := s.Enqueue(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, spec.Name)
	data := []byte("data")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	sum := fmt.Sprintf("%x", sha256.Sum256(data))
	if err := s.CompleteWithOfficial(ctx, task.ID, file, sum, spec.Size, "local_only", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	batch, err := s.PendingArchiveEvents(ctx, 16)
	if err != nil || len(batch) != 1 {
		t.Fatalf("pending %d: %v", len(batch), err)
	}
	task = batch[0]
	event := eventForTask(task, false)
	if event.AssetID != spec.AssetID || event.ReferenceURL != spec.URL || event.AdoptedLocal || event.Proof != nil {
		t.Fatal("missing catalogue identity or fabricated local proof")
	}
	archivepublish.Version(file).Remember(sum)
	if e := eventForTask(task, false); e.Proof == nil || e.Proof.SHA256 != sum {
		t.Fatal("lost existing digest")
	}
	task.Size++
	if e := eventForTask(task, false); e.ReferenceURL != "" {
		t.Fatal("rounded catalogue size used for exact match")
	}
	task.Size--
	task.OfficialChecksumStatus = model.ArchiveAdoptedLocal
	if e := eventForTask(task, true); !e.AdoptedLocal || e.ReferenceURL != spec.URL {
		t.Fatal("lost local-only provenance")
	}
	task.SourceID = "modis"
	if e := eventForTask(task, false); e.ReferenceURL != "" || e.AssetID != "" || e.Proof != nil {
		t.Fatal("unrelated event changed")
	}
}

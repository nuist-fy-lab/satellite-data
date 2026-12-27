package state

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

func TestClaimBatchPrioritizesProductsAlreadyArchived(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	archived := model.Product{ProductKey: "earthcare:archived", SourceID: "earthcare"}
	newProduct := model.Product{ProductKey: "earthcare:new", SourceID: "earthcare"}
	if err := store.UpsertProducts(ctx, "earthcare", []model.Product{archived, newProduct}); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	for _, product := range []model.Product{archived, newProduct} {
		if err := store.EnqueueRange(ctx, product.ProductKey, day, day.AddDate(0, 0, 1), -10); err != nil {
			t.Fatal(err)
		}
	}
	_, err = store.writer.ExecContext(ctx, "INSERT INTO verified_archive_files(path,size,mtime_ns,sha256,source_id,official_collection,official_item,official_asset,verified_at) VALUES(?,?,?,?,?,?,?,?,?)",
		"/archive/earthcare/archived.h5", 1, 1, strings.Repeat("a", 64), "earthcare", archived.ProductKey, "item", "asset", day.Format(time.RFC3339))
	if err != nil {
		t.Fatal(err)
	}

	claimed, err := store.ClaimBatch(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if claimed.Product != archived.ProductKey || len(claimed.Days) != 1 {
		t.Fatalf("claimed=%+v, want archived product first", claimed)
	}
	if err := store.EnqueueRange(ctx, archived.ProductKey, day, day.AddDate(0, 0, 1), 200); err != nil {
		t.Fatal(err)
	}
	if err := store.EnqueueRange(ctx, newProduct.ProductKey, day, day.AddDate(0, 0, 1), previewIndexPriority); err != nil {
		t.Fatal(err)
	}
	if claimed, err = store.ClaimBatch(ctx, 1); err != nil || claimed.Product != newProduct.ProductKey {
		t.Fatalf("claimed=%+v %v, want the previewed product first", claimed, err)
	}
}

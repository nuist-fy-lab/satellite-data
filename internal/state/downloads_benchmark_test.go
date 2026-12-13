package state

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func BenchmarkActiveDownloadRequestsAfter(b *testing.B) {
	s, err := Open(filepath.Join(b.TempDir(), "state.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 1000; i++ {
		if _, err := s.EnqueueDownloadRequest(ctx, "modis", "modis", "modis:test", start.Add(time.Duration(i)*time.Hour), start.Add(time.Duration(i+1)*time.Hour)); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := s.ActiveDownloadRequestsAfter(ctx, int64((i*100)%1000), 100); err != nil {
			b.Fatal(err)
		}
	}
}

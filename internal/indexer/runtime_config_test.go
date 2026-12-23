package indexer

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOfficialIndexConfigGapReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "indexer.json")
	for _, tc := range []struct {
		json string
		want int
	}{
		{`{}`, 50}, {`{"query_gap_ms":750,"query_concurrency":2}`, 750}, {`{"query_gap_ms":250}`, 250},
		{`{"query_gap_ms":0}`, 0}, {`{"query_gap_ms":999999999999}`, 5000},
	} {
		if err := os.WriteFile(path, []byte(tc.json), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := readOfficialIndexConfig(path)
		if err != nil || got.QueryGapMillis != tc.want || normalizeOfficialIndexConfig(got) != got {
			t.Fatalf("%s: %+v, %v", tc.json, got, err)
		}
	}
}

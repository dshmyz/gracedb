package gracedb

import (
	"errors"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

func TestOpen_HNSWConfigValidationAndAcceptance(t *testing.T) {
	if _, err := Open(t.TempDir(), WithHNSWConfig(-1, 64, 50)); !errors.Is(err, types.ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig, got %v", err)
	}
	if _, err := Open(t.TempDir(), WithHNSWConfig(16, 64, -3)); !errors.Is(err, types.ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig, got %v", err)
	}

	db, err := Open(t.TempDir(), WithHNSWConfig(8, 32, 20))
	if err != nil {
		t.Fatalf("valid HNSW config rejected: %v", err)
	}
	defer db.Close()
	if _, err := db.CreateCollection("docs"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 70; i++ {
		vec := make([]float32, 4)
		vec[i%4] = 1
		if _, err := db.Upsert("docs", "d", vec, "", nil, nil); err != nil {
			t.Fatalf("upsert %d: %v", i, err)
		}
	}
	results, err := db.Search("docs", []float32{1, 0, 0, 0}, types.SearchOptions{
		TopK:            3,
		Threshold:       -1,
		UseVectorSearch: true,
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 results from configured HNSW index, got %d", len(results))
	}
}

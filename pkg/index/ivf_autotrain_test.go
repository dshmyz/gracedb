package index

import (
	"math/rand"
	"testing"
)

func TestIVFSearchUntrainedFallsBackToExactScan(t *testing.T) {
	idx := NewIVFIndex(3, 2)
	rng := rand.New(rand.NewSource(1))
	vectors := make([][]float32, 6)
	ids := make([]string, 6)
	for i := range vectors {
		vectors[i] = unitVec(rng, 4)
		ids[i] = "v" + itoaTest(i)
	}
	idx.InsertBatch(vectors, ids)
	// Deliberately do NOT call Train: search must still work via linear scan.
	results, err := idx.Search(vectors[0], 2)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	if results[0].ID != ids[0] {
		t.Fatalf("expected self match %s, got %s", ids[0], results[0].ID)
	}
}

func TestIVFEnsureTrainedAndMultiIndexEnsureTrained(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	const n, dim = 12, 4
	vectors := make([][]float32, n)
	ids := make([]string, n)
	for i := range vectors {
		vectors[i] = unitVec(rng, dim)
		ids[i] = "v" + itoaTest(i)
	}

	ivf := NewIVFIndex(3, 2)
	ivf.InsertBatch(vectors, ids)
	if err := ivf.EnsureTrained(); err != nil {
		t.Fatalf("ensure trained ivf: %v", err)
	}
	if len(ivf.centroids) == 0 {
		t.Fatal("expected centroid initialization after EnsureTrained")
	}

	multi := NewMultiIndex([]Index{NewIVFIndex(3, 2), NewFlat()}, nil)
	multi.InsertBatch(vectors, ids)
	if err := multi.EnsureTrained(); err != nil {
		t.Fatalf("ensure trained multi: %v", err)
	}
	results, err := multi.Search(vectors[0], 3)
	if err != nil {
		t.Fatalf("multi search: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("expected results from trained multi index")
	}
}

package index

import (
	"math"
	"math/rand"
	"testing"
)

// TestIVFTrainDeterministicAcrossInsertionOrder verifies that Train produces
// identical centroids and Search produces identical results regardless of the
// order vectors were inserted (vector storage is a map, so Train must order
// IDs itself).
func TestIVFTrainDeterministicAcrossInsertionOrder(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	const n, dim = 60, 4
	vectors := make([][]float32, n)
	ids := make([]string, n)
	for i := 0; i < n; i++ {
		v := make([]float32, dim)
		for j := range v {
			v[j] = float32(rng.Float64()*2 - 1)
		}
		vectors[i] = v
		ids[i] = "v" + itoaTest(i)
	}

	a := NewIVFIndex(5, 2)
	a.InsertBatch(vectors, ids)
	if err := a.Train(); err != nil {
		t.Fatalf("train a: %v", err)
	}

	revVectors := make([][]float32, n)
	revIDs := make([]string, n)
	for i := 0; i < n; i++ {
		revVectors[i] = vectors[n-1-i]
		revIDs[i] = ids[n-1-i]
	}
	b := NewIVFIndex(5, 2)
	b.InsertBatch(revVectors, revIDs)
	if err := b.Train(); err != nil {
		t.Fatalf("train b: %v", err)
	}

	if len(a.centroids) != len(b.centroids) {
		t.Fatalf("centroid count mismatch: %d vs %d", len(a.centroids), len(b.centroids))
	}
	for i := range a.centroids {
		for j := range a.centroids[i] {
			if math.Abs(float64(a.centroids[i][j]-b.centroids[i][j])) > 1e-6 {
				t.Fatalf("centroid %d dim %d differs: %v vs %v", i, j, a.centroids[i], b.centroids[i])
			}
		}
	}

	query := []float32{0.3, -0.2, 0.5, 0.1}
	ra, err := a.Search(query, 5)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := b.Search(query, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(ra) != len(rb) {
		t.Fatalf("result count mismatch: %d vs %d", len(ra), len(rb))
	}
	for i := range ra {
		if ra[i].ID != rb[i].ID {
			t.Fatalf("result %d ID mismatch: %s vs %s", i, ra[i].ID, rb[i].ID)
		}
	}
}

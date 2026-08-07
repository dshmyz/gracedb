package index

import "testing"

// TestHNSWExactFallbackOnSmallGraph pins the degenerate-small-collection
// behavior: below the exact-fallback threshold the approximate greedy HNSW
// search can return a wrong neighbor (even for a query vector that is
// literally stored, it can produce a <1.0 score), so HNSW must fall back to an
// exact linear scan for correctness and determinism on small collections.
func TestHNSWExactFallbackOnSmallGraph(t *testing.T) {
	h := NewHNSW(16, 64, 50)

	vectors := [][]float32{
		{1, 0, 0},
		{0, 1, 0},
		{0, 0, 1},
		{0.9, 0.1, 0},
	}
	ids := []string{"v1", "v2", "v3", "v4"}
	h.InsertBatch(vectors, ids)

	// Query equals the stored v1 exactly; the exact top-1 must be v1 with
	// score 1.0 (cosine of a vector with itself). On a tiny graph the
	// approximate greedy search can return a wrong neighbor and fewer results
	// than topK, so HNSW must fall back to an exact linear scan for
	// correctness and determinism on small collections.
	results, err := h.Search(vectors[0], 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results below exact-fallback threshold, got %d", len(results))
	}
	if results[0].ID != "v1" {
		t.Fatalf("expected exact top-1 v1, got %s (score %.4f)", results[0].ID, results[0].Score)
	}
	if results[0].Score < 0.9999 {
		t.Errorf("expected score 1.0 for self-match, got %.4f", results[0].Score)
	}

	// Returned results must be sorted descending by score.
	for i := 1; i < len(results); i++ {
		if results[i-1].Score < results[i].Score {
			t.Fatalf("results not sorted descending at %d: %.4f < %.4f", i, results[i-1].Score, results[i].Score)
		}
	}
}

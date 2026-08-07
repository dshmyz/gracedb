package store

import (
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

func TestVectorSearch(t *testing.T) {
	s := newTestStore(t)
	s.CreateCollection("test")

	vectors := [][]float32{
		{1, 0, 0},
		{0, 1, 0},
		{0, 0, 1},
		{0.9, 0.1, 0},
	}
	contents := []string{"alpha", "beta", "gamma", "alpha-variant"}

	_, err := s.UpsertBatch("test", vectors, contents, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Search for a vector similar to [1, 0, 0]. Cold collections are indexed
	// lazily on first search, and HNSW falls back to an exact scan below a size
	// threshold, so the exact top-2 are returned deterministically.
	results, err := s.Search("test", []float32{1, 0, 0}, types.SearchOptions{
		TopK:            2,
		UseVectorSearch: true,
	})
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	// Top result should be the exact match.
	if results[0].Score < 0.99 {
		t.Errorf("expected top score ~1.0, got %.4f", results[0].Score)
	}
}

func TestFTS(t *testing.T) {
	s := newTestStore(t)
	s.CreateCollection("test")

	embID, err := s.Upsert("test", "doc1", []float32{1, 2, 3}, "the quick brown fox jumps over the lazy dog", nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	coll, _ := s.GetCollection("test")

	// Index for FTS.
	err = s.IndexFTS(coll.ID, embID, "the quick brown fox jumps over the lazy dog")
	if err != nil {
		t.Fatalf("IndexFTS failed: %v", err)
	}

	// Search for "quick fox".
	results, err := s.SearchFTSWithContent(coll.ID, "quick fox", 5)
	if err != nil {
		t.Fatalf("SearchFTSWithContent failed: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("expected at least 1 FTS result")
	}
}

func TestHybridSearch(t *testing.T) {
	s := newTestStore(t)
	s.CreateCollection("test")

	vectors := [][]float32{
		{1, 0, 0},
		{0, 1, 0},
	}
	contents := []string{"hello world greeting", "goodbye farewell exit"}

	_, err := s.UpsertBatch("test", vectors, contents, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	coll, _ := s.GetCollection("test")
	ids, _ := s.ListEmbeddingIDs(coll.ID)
	for i, id := range ids {
		if i < len(contents) {
			_ = s.IndexFTS(coll.ID, id, contents[i])
		}
	}

	// Hybrid search.
	results, err := s.Search("test", []float32{1, 0, 0}, types.SearchOptions{
		TopK:            2,
		UseVectorSearch: true,
		UseTextSearch:   true,
		Collection:      "hello",
	})
	if err != nil {
		t.Fatalf("Hybrid search failed: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("expected at least 1 hybrid result")
	}
}

func TestUnindexFTS(t *testing.T) {
	s := newTestStore(t)
	s.CreateCollection("test")

	embID, _ := s.Upsert("test", "doc1", []float32{1, 2, 3}, "hello world", nil, nil)
	coll, _ := s.GetCollection("test")

	s.IndexFTS(coll.ID, embID, "hello world")

	// Verify FTS works.
	results, _ := s.SearchFTS(coll.ID, "hello")
	if len(results) == 0 {
		t.Fatal("expected FTS match before unindex")
	}

	// Unindex.
	err := s.UnindexFTS(coll.ID, embID)
	if err != nil {
		t.Fatalf("UnindexFTS failed: %v", err)
	}

	// Verify FTS no longer finds it.
	results, _ = s.SearchFTS(coll.ID, "hello")
	if len(results) != 0 {
		t.Error("expected no FTS match after unindex")
	}
}

// TestVectorSearch_FilterBeforeTopK verifies that MetadataFilter/DocID filters
// are applied BEFORE TopK truncation, so valid matches are not silently dropped
// when they fall outside the top-K nearest neighbors.
func TestVectorSearch_FilterBeforeTopK(t *testing.T) {
	cfg := types.DefaultConfig()
	cfg.Path = t.TempDir()
	cfg.IndexType = "flat" // deterministic: flat index truncates to TopK
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	// d1 ranks closest to the query; d2 is the filtered target.
	if _, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "one", map[string]string{"doc_id": "1"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Upsert("c", "d2", []float32{0, 1, 0}, "two", map[string]string{"doc_id": "2"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.LoadIndex("c"); err != nil {
		t.Fatal(err)
	}

	// Query biased toward d1 but filter for doc_id=d2 with TopK=1.
	// d2 must be returned even though it is not the top-1 nearest neighbor.
	res, err := s.Search("c", []float32{1, 0, 0}, types.SearchOptions{
		TopK:           1,
		MetadataFilter: map[string]string{"doc_id": "2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 {
		t.Fatalf("filtered search with TopK=1: expected 1 result (d2), got %d", len(res))
	}
	if res[0].DocID != "d2" {
		t.Errorf("expected result doc d2, got %q", res[0].DocID)
	}
}

package store

import (
	"fmt"
	"testing"

	"github.com/dshmyz/gracedb/pkg/index"
	"github.com/dshmyz/gracedb/pkg/types"
)

// TestSnapshotRoundTrip_AllIndexTypes verifies that SaveIndex → cold LoadIndex
// restores a working in-memory index for every supported index configuration
// (including multi-index mode) using the persisted snapshot rather than
// silently falling back to a flat scan.
func TestSnapshotRoundTrip_AllIndexTypes(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*types.Config)
	}{
		{"hnsw", func(c *types.Config) { c.IndexType = "hnsw" }},
		{"flat", func(c *types.Config) { c.IndexType = "flat" }},
		{"lsh", func(c *types.Config) { c.IndexType = "lsh" }},
		{"ivf", func(c *types.Config) { c.IndexType = "ivf" }},
		{"multi_hnsw_flat", func(c *types.Config) { c.IndexTypes = []string{"hnsw", "flat"} }},
	}

	// 10 distinct 3-dim vectors: enough for IVF's 10 clusters to train with
	// every vector becoming a centroid.
	vectors := [][]float32{
		{1, 0, 0},
		{0.8, 0.6, 0},
		{0.6, 0.8, 0},
		{0, 1, 0},
		{0, 0.8, 0.6},
		{0, 0.6, 0.8},
		{0, 0, 1},
		{0.6, 0, 0.8},
		{0.8, 0, 0.6},
		{0.5, 0.5, 0.7},
	}
	contents := make([]string, len(vectors))
	for i := range vectors {
		contents[i] = "doc"
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStoreCfg(t, tc.mutate)
			if _, err := s.CreateCollection("c"); err != nil {
				t.Fatal(err)
			}
			ids, err := s.UpsertBatch("c", vectors, contents, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			coll, err := s.GetCollection("c")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.LoadIndex("c"); err != nil {
				t.Fatal(err)
			}

			// IVF needs trained centroids to be persisted and restored.
			s.mu.RLock()
			loaded := s.indexes[coll.ID]
			s.mu.RUnlock()
			if ivf, ok := loaded.(*index.IVFIndex); ok {
				if err := ivf.Train(); err != nil {
					t.Fatalf("train ivf: %v", err)
				}
			}

			if err := s.SaveIndex("c"); err != nil {
				t.Fatalf("save index: %v", err)
			}
			snapDim, err := s.loadIndexSnapshotDim(coll.ID)
			if err != nil {
				t.Fatalf("load snapshot dim: %v", err)
			}
			if snapDim != 3 {
				t.Fatalf("expected snapshot dim 3, got %d", snapDim)
			}

			// Simulate a cold start: drop the in-memory index, then search.
			s.mu.Lock()
			delete(s.indexes, coll.ID)
			s.mu.Unlock()

			results, err := s.Search("c", []float32{1, 0, 0}, types.SearchOptions{
				TopK:            1,
				UseVectorSearch: true,
			})
			if err != nil {
				t.Fatalf("search after cold load: %v", err)
			}
			if len(results) != 1 || results[0].ID != ids[0] {
				t.Fatalf("expected top result %s, got %+v", ids[0], results)
			}

			// The index must have been restored from the snapshot.
			s.mu.RLock()
			restored := s.indexes[coll.ID]
			s.mu.RUnlock()
			if restored == nil || restored.Len() != len(vectors) {
				t.Fatalf("expected restored index with %d vectors, got %v", len(vectors), restored)
			}
		})
	}
}

func TestReembedModelSwitch_InvalidatesSnapshot(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	s.SetEmbedderModel("model-a")
	if _, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "alpha", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.LoadIndex("c"); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveIndex("c"); err != nil {
		t.Fatal(err)
	}
	coll, _ := s.GetCollection("c")

	// Switch to another model of the same dimension.
	s.SetEmbedderModel("model-b")
	if _, err := s.Search("c", []float32{1, 0, 0}, types.SearchOptions{
		TopK: 1, UseVectorSearch: true,
	}); err == nil {
		t.Fatal("expected search with different model to fail before migration")
	}

	res, err := s.ReembedCollection("c", fixedDimEmbedBatch(3))
	if err != nil {
		t.Fatalf("reembed: %v", err)
	}
	if res.Model != "model-b" || res.Migrated != 1 {
		t.Fatalf("unexpected reembed result: %+v", res)
	}

	// The snapshot written under the old model must be gone.
	err = s.View(func(tx KVTxn) error {
		if _, err := tx.Get([]byte(idxSnapshotPrefix + coll.ID)); err != ErrKVNotFound {
			return fmt.Errorf("snapshot key still present: %v", err)
		}
		if _, err := tx.Get(idxSnapshotDimKey(coll.ID)); err != ErrKVNotFound {
			return fmt.Errorf("snapshot dim key still present: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Cold load rebuilds from the re-embedded vectors and searches work again.
	s.mu.Lock()
	delete(s.indexes, coll.ID)
	s.mu.Unlock()
	results, err := s.Search("c", []float32{1, 0, 0}, types.SearchOptions{
		TopK:            1,
		UseVectorSearch: true,
	})
	if err != nil {
		t.Fatalf("search after reembed and cold load: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %+v", results)
	}
}

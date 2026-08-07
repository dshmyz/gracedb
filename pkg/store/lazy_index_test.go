package store

import (
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

// The core goal of lazy index recovery: searching a collection that has no
// loaded in-memory index yet must build one on the fly from the persisted
// snapshot (or the stored vectors) instead of silently falling back to a full
// scan. The discriminator that proves recovery actually happened is that the
// in-memory index becomes resident after the search.
func seedOrthogonalVectors(s *BadgerStore, t *testing.T) {
	t.Helper()
	if _, err := s.CreateCollection("test"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertBatch("test", [][]float32{{1, 0, 0}, {0, 1, 0}, {0, 0, 1}},
		[]string{"a", "b", "c"}, nil, nil); err != nil {
		t.Fatal(err)
	}
}

// TestLazyLoadIndex_RecoversFromSnapshot: a valid snapshot is persisted and the
// in-memory index dropped to simulate a cold start. The first search must load
// the snapshot and leave a resident index.
func TestLazyLoadIndex_RecoversFromSnapshot(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedOrthogonalVectors(s, t)

	coll, err := s.GetCollection("test")
	if err != nil {
		t.Fatal(err)
	}

	// Persist a valid snapshot, then drop the in-memory index to simulate a
	// cold start where the caller never calls LoadIndex.
	if err := s.LoadIndex("test"); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveIndex("test"); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	delete(s.indexes, coll.ID)
	s.mu.Unlock()

	results, err := s.Search("test", []float32{1, 0, 0}, types.SearchOptions{
		TopK:            1,
		UseVectorSearch: true,
	})
	if err != nil {
		t.Fatalf("Search after cold start failed: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
	if results[0].Score < 0.99 {
		t.Errorf("expected top score ~1.0 after snapshot recovery, got %.4f", results[0].Score)
	}
	assertIndexResident(s, coll.ID, t)
}

// TestLazyLoadIndex_RecoversFromCorruptSnapshot: when the persisted snapshot is
// unreadable, the lazy path rebuilds from the stored vectors and still leaves a
// resident index returning correct results.
func TestLazyLoadIndex_RecoversFromCorruptSnapshot(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedOrthogonalVectors(s, t)

	coll, err := s.GetCollection("test")
	if err != nil {
		t.Fatal(err)
	}

	// Write garbage over the snapshot key to simulate a corrupt/partial write.
	if err := s.Update(func(tx KVTxn) error {
		return tx.Set([]byte(idxSnapshotPrefix+coll.ID), []byte("<<<corrupted>>>"))
	}); err != nil {
		t.Fatal(err)
	}

	results, err := s.Search("test", []float32{1, 0, 0}, types.SearchOptions{
		TopK:            1,
		UseVectorSearch: true,
	})
	if err != nil {
		t.Fatalf("Search over corrupt snapshot failed: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
	if results[0].Score < 0.99 {
		t.Errorf("expected top score ~1.0 after rebuild-from-vectors, got %.4f", results[0].Score)
	}
	assertIndexResident(s, coll.ID, t)
}

// assertIndexResident fails the test unless the collection ID has a usable
// in-memory index — the proof that lazy recovery (not flat scan) ran.
func assertIndexResident(s *BadgerStore, collectionID string, t *testing.T) {
	t.Helper()
	s.mu.RLock()
	idx, ok := s.indexes[collectionID]
	s.mu.RUnlock()
	if !ok || idx.Len() == 0 {
		t.Fatal("expected in-memory index to be populated after lazy recovery")
	}
}

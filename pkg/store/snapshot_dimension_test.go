package store

import (
	"fmt"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

func TestSaveIndex_RecordsSnapshotDimension(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	coll, _ := s.GetCollection("c")
	if _, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "one", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.LoadIndex("c"); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveIndex("c"); err != nil {
		t.Fatal(err)
	}

	dim, err := s.loadIndexSnapshotDim(coll.ID)
	if err != nil {
		t.Fatalf("load snapshot dim: %v", err)
	}
	if dim != 3 {
		t.Fatalf("expected snapshot dim 3, got %d", dim)
	}
}

func TestLoadIndex_RejectsLegacySnapshotWithoutDimension(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	coll, _ := s.GetCollection("c")
	if _, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "one", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.LoadIndex("c"); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveIndex("c"); err != nil {
		t.Fatal(err)
	}
	// Simulate a snapshot written before dimension metadata was recorded.
	if err := s.Update(func(tx KVTxn) error {
		return tx.Delete(idxSnapshotDimKey(coll.ID))
	}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	delete(s.indexes, coll.ID)
	s.mu.Unlock()

	results, err := s.Search("c", []float32{1, 0, 0}, types.SearchOptions{
		TopK:            1,
		UseVectorSearch: true,
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(results) != 1 || results[0].Score < 0.99 {
		t.Fatalf("expected rebuild from stored vectors, got %+v", results)
	}
	// The untrusted snapshot must be discarded.
	err = s.View(func(tx KVTxn) error {
		_, err := tx.Get([]byte(idxSnapshotPrefix + coll.ID))
		return err
	})
	if err != ErrKVNotFound {
		t.Fatalf("expected legacy snapshot to be removed, got %v", err)
	}
}

func TestLoadIndex_RejectsSnapshotWithMismatchedDimension(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	coll, _ := s.GetCollection("c")
	id1, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "one", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.LoadIndex("c"); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveIndex("c"); err != nil {
		t.Fatal(err)
	}

	// Simulate an out-of-band migration: the stored vector and recorded
	// dimension change to 4-d, but the old 3-d snapshot is still present.
	if err := s.Update(func(tx KVTxn) error {
		if err := tx.Set([]byte(fmt.Sprintf("%s%s:%s", embVecPrefix, coll.ID, id1)),
			vectorToBytes([]float32{1, 0, 0, 0})); err != nil {
			return err
		}
		return setDimTxn(tx, embeddingDimKey(coll.ID), 4)
	}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	delete(s.indexes, coll.ID)
	s.mu.Unlock()

	results, err := s.Search("c", []float32{1, 0, 0, 0}, types.SearchOptions{
		TopK:            1,
		UseVectorSearch: true,
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(results) != 1 || results[0].ID != id1 || results[0].Score < 0.99 {
		t.Fatalf("expected rebuild from 4-dim stored vectors, got %+v", results)
	}
	// The stale snapshot must be removed.
	err = s.View(func(tx KVTxn) error {
		_, err := tx.Get([]byte(idxSnapshotPrefix + coll.ID))
		return err
	})
	if err != ErrKVNotFound {
		t.Fatalf("expected stale snapshot to be removed, got %v", err)
	}
}

func TestRebuildVectorIndex_SkipsMismatchedDimensions(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	coll, _ := s.GetCollection("c")
	if _, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "one", nil, nil); err != nil {
		t.Fatal(err)
	}
	// Inject a legacy vector with a different dimension.
	if err := s.Update(func(tx KVTxn) error {
		return tx.Set([]byte(fmt.Sprintf("%s%s:%s", embVecPrefix, coll.ID, "legacy")),
			vectorToBytes([]float32{1, 0, 0, 0}))
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.RebuildVectorIndex("c"); err != nil {
		t.Fatal(err)
	}
	s.mu.RLock()
	idx, ok := s.indexes[coll.ID]
	var length int
	if ok && idx != nil {
		length = idx.Len()
	}
	s.mu.RUnlock()
	if length != 1 {
		t.Fatalf("expected only the matching-dimension vector to be indexed, got %d", length)
	}
}

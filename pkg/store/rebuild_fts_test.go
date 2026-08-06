package store

import (
	"strings"
	"testing"

	"github.com/dgraph-io/badger/v4"
	"github.com/dshmyz/gracedb/pkg/types"
)

// wipeFTSCollection deletes every fts: inverted-index key belonging to a
// collection, simulating index corruption or loss.
func wipeFTSCollection(t *testing.T, s *BadgerStore, collectionID string) {
	t.Helper()
	err := s.Update(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.Prefix = []byte(ftsPrefix)
		it := txn.NewIterator(opts)
		defer it.Close()

		var keys [][]byte
		marker := ":" + collectionID + ":"
		for it.Rewind(); it.Valid(); it.Next() {
			k := it.Item().Key()
			if strings.Contains(string(k), marker) {
				c := make([]byte, len(k))
				copy(c, k)
				keys = append(keys, c)
			}
		}
		for _, k := range keys {
			if err := txn.Delete(k); err != nil && err != badger.ErrKeyNotFound {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestRebuildFTSIndex_RecoversAfterCorruption verifies RebuildFTSIndex restores
// a collection's inverted index from stored content after the fts: keys are
// lost, and that rebuilding one collection leaves others' indexes intact.
func TestRebuildFTSIndex_RecoversAfterCorruption(t *testing.T) {
	s := newFTSStore(t)
	collA, _ := s.CreateCollection("a")
	collB, _ := s.CreateCollection("b")

	// Collection A: two docs.
	e1, _ := s.Upsert("a", "d1", []float32{0.1}, "the quick brown fox", nil, nil)
	_ = s.IndexFTS(collA.ID, e1, "the quick brown fox")
	e2, _ := s.Upsert("a", "d2", []float32{0.2}, "a lazy dog sleeps", nil, nil)
	_ = s.IndexFTS(collA.ID, e2, "a lazy dog sleeps")

	// Collection B: one doc, must be unaffected.
	e3, _ := s.Upsert("b", "d1", []float32{0.3}, "fox in the forest", nil, nil)
	_ = s.IndexFTS(collB.ID, e3, "fox in the forest")

	// Corrupt only collection A's index.
	wipeFTSCollection(t, s, collA.ID)

	ids, _ := s.SearchFTS(collA.ID, "fox")
	if len(ids) != 0 {
		t.Fatalf("expected no results for A after corruption, got %d", len(ids))
	}

	// B is untouched.
	idsB, _ := s.SearchFTS(collB.ID, "fox")
	if len(idsB) != 1 {
		t.Fatalf("expected collection B to be unaffected, got %d", len(idsB))
	}

	if err := s.RebuildFTSIndex("a"); err != nil {
		t.Fatalf("RebuildFTSIndex failed: %v", err)
	}

	ids, _ = s.SearchFTS(collA.ID, "fox")
	if len(ids) != 1 {
		t.Fatalf("expected 1 result for A after rebuild, got %d", len(ids))
	}
	ids, _ = s.SearchFTS(collA.ID, "sleeps")
	if len(ids) != 1 {
		t.Fatalf("expected 'sleeps' to match after rebuild, got %d", len(ids))
	}
}

// TestRebuildMemoryFTSIndex verifies the memory bucket FTS index can be rebuilt
// from stored content using the independent mem:fts: namespace.
func TestRebuildMemoryFTSIndex(t *testing.T) {
	s := newFTSStore(t)
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		UserID:    "u1",
		Namespace: "notes",
		Content:   "alpha beta gamma",
	}); err != nil {
		t.Fatal(err)
	}
	bucketID := "memory:user:u1:notes"

	// Corrupt the memory FTS index.
	if err := s.Update(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.Prefix = []byte(memFTSPrefix)
		it := txn.NewIterator(opts)
		defer it.Close()
		var keys [][]byte
		for it.Rewind(); it.Valid(); it.Next() {
			c := make([]byte, len(it.Item().Key()))
			copy(c, it.Item().Key())
			keys = append(keys, c)
		}
		for _, k := range keys {
			if err := txn.Delete(k); err != nil && err != badger.ErrKeyNotFound {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// After corruption, lexical memory search returns nothing.
	before, err := s.SearchMemory(types.MemorySearchRequest{
		Query:     "beta",
		UserID:    "u1",
		Namespace: "notes",
		TopK:      5,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(before.Results) != 0 {
		t.Fatalf("expected 0 memory results after corruption, got %d", len(before.Results))
	}

	// Rebuild and search again.
	if err := s.RebuildMemoryFTSIndex(bucketID); err != nil {
		t.Fatalf("RebuildMemoryFTSIndex failed: %v", err)
	}
	after, err := s.SearchMemory(types.MemorySearchRequest{
		Query:     "beta",
		UserID:    "u1",
		Namespace: "notes",
		TopK:      5,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Results) != 1 {
		t.Fatalf("expected 1 memory result after rebuild, got %d", len(after.Results))
	}
}

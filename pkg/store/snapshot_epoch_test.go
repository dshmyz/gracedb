package store

import (
	"sync"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

func snapshotKeyExists(t *testing.T, s *BadgerStore, collectionID string) bool {
	t.Helper()
	var exists bool
	err := s.View(func(tx KVTxn) error {
		_, err := tx.Get([]byte(idxSnapshotPrefix + collectionID))
		if err == nil {
			exists = true
			return nil
		}
		if err == ErrKVNotFound {
			return nil
		}
		return err
	})
	if err != nil {
		t.Fatalf("check snapshot key: %v", err)
	}
	return exists
}

func TestLoadIndex_RejectsStaleSnapshotAfterUpsert(t *testing.T) {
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

	newID, err := s.Upsert("c", "d2", []float32{0, 1, 0}, "two", nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Explicit LoadIndex must not resurrect the snapshot written before the
	// second vector was persisted.
	if err := s.LoadIndex("c"); err != nil {
		t.Fatal(err)
	}
	idx := s.idxManager.Ready(collectionIndexKey(coll.ID))
	if idx == nil || idx.Len() != 2 {
		t.Fatalf("expected rebuilt index with 2 vectors, got %v", idx)
	}
	if snapshotKeyExists(t, s, coll.ID) {
		t.Fatal("expected stale snapshot to be removed")
	}

	results, err := s.Search("c", []float32{0, 1, 0}, types.SearchOptions{
		TopK:            1,
		UseVectorSearch: true,
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(results) != 1 || results[0].ID != newID {
		t.Fatalf("expected newly persisted %s, got %+v", newID, results)
	}
}

func TestLazyLoad_RejectsStaleSnapshotAfterDelete(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	coll, _ := s.GetCollection("c")
	id1, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "one", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	id2, err := s.Upsert("c", "d2", []float32{0, 1, 0}, "two", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.LoadIndex("c"); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveIndex("c"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteEmbedding(coll.ID, id1); err != nil {
		t.Fatal(err)
	}

	// Cold start via lazy search: the pre-delete snapshot must be rejected.
	s.idxManager.Invalidate(collectionIndexKey(coll.ID))
	results, err := s.Search("c", []float32{0, 1, 0}, types.SearchOptions{
		TopK:            1,
		UseVectorSearch: true,
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(results) != 1 || results[0].ID != id2 {
		t.Fatalf("expected %s, got %+v", id2, results)
	}
	idx := s.idxManager.Ready(collectionIndexKey(coll.ID))
	if idx == nil || idx.Len() != 1 {
		t.Fatalf("expected rebuilt index with 1 vector, got %v", idx)
	}
	if snapshotKeyExists(t, s, coll.ID) {
		t.Fatal("expected stale snapshot to be removed")
	}
}

func TestLazyLoad_RejectsStaleSnapshotAfterBulkDeletes(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(s *BadgerStore, collectionID, id1 string) error
	}{
		{
			name: "delete_batch",
			mutate: func(s *BadgerStore, collectionID, id1 string) error {
				return s.DeleteBatch(collectionID, []string{id1})
			},
		},
		{
			name: "delete_by_doc_id",
			mutate: func(s *BadgerStore, collectionID, _ string) error {
				return s.DeleteByDocID(collectionID, "doc1")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t)
			if _, err := s.CreateCollection("c"); err != nil {
				t.Fatal(err)
			}
			coll, _ := s.GetCollection("c")
			id1, err := s.Upsert("c", "doc1", []float32{1, 0, 0}, "one", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			id2, err := s.Upsert("c", "doc2", []float32{0, 1, 0}, "two", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.LoadIndex("c"); err != nil {
				t.Fatal(err)
			}
			if err := s.SaveIndex("c"); err != nil {
				t.Fatal(err)
			}
			if err := tc.mutate(s, coll.ID, id1); err != nil {
				t.Fatal(err)
			}

			s.idxManager.Invalidate(collectionIndexKey(coll.ID))
			results, err := s.Search("c", []float32{0, 1, 0}, types.SearchOptions{
				TopK:            1,
				UseVectorSearch: true,
			})
			if err != nil {
				t.Fatalf("search: %v", err)
			}
			if len(results) != 1 || results[0].ID != id2 {
				t.Fatalf("expected %s, got %+v", id2, results)
			}
			idx := s.idxManager.Ready(collectionIndexKey(coll.ID))
			if idx == nil || idx.Len() != 1 {
				t.Fatalf("expected rebuilt index with 1 vector, got %v", idx)
			}
			if snapshotKeyExists(t, s, coll.ID) {
				t.Fatal("expected stale snapshot to be removed")
			}
		})
	}
}

func TestLoadIndex_RejectsSnapshotWithoutEpoch(t *testing.T) {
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
	// Simulate a snapshot written before epoch tracking existed.
	if err := s.Update(func(tx KVTxn) error {
		return tx.Delete(idxSnapshotEpochKey(coll.ID))
	}); err != nil {
		t.Fatal(err)
	}
	s.idxManager.Invalidate(collectionIndexKey(coll.ID))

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
	if snapshotKeyExists(t, s, coll.ID) {
		t.Fatal("expected legacy snapshot to be removed")
	}
}

func TestSnapshotEpoch_StaleSnapshotNotReusedAfterRestart(t *testing.T) {
	dir := t.TempDir()
	s1 := openPersistentTestStore(t, dir)
	if _, err := s1.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	if _, err := s1.Upsert("c", "d1", []float32{1, 0, 0}, "one", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := s1.LoadIndex("c"); err != nil {
		t.Fatal(err)
	}
	if err := s1.SaveIndex("c"); err != nil {
		t.Fatal(err)
	}
	newID, err := s1.Upsert("c", "d2", []float32{0, 1, 0}, "two", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}

	s2 := openPersistentTestStore(t, dir)
	defer s2.Close()

	// Startup path: LoadIndex prefers the persisted snapshot when valid.
	if err := s2.LoadIndex("c"); err != nil {
		t.Fatal(err)
	}
	coll, err := s2.GetCollection("c")
	if err != nil {
		t.Fatal(err)
	}
	idx := s2.idxManager.Ready(collectionIndexKey(coll.ID))
	if idx == nil || idx.Len() != 2 {
		t.Fatalf("expected index rebuilt with 2 vectors after restart, got %v", idx)
	}
	results, err := s2.Search("c", []float32{0, 1, 0}, types.SearchOptions{
		TopK:            1,
		UseVectorSearch: true,
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(results) != 1 || results[0].ID != newID {
		t.Fatalf("expected newly written %s after restart, got %+v", newID, results)
	}
	if snapshotKeyExists(t, s2, coll.ID) {
		t.Fatal("expected stale snapshot to be removed after restart load")
	}
}

func TestConcurrentUpsertAndSaveIndex_NeverPersistsStaleSnapshot(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	coll, _ := s.GetCollection("c")
	if _, err := s.Upsert("c", "seed", []float32{1, 0, 0}, "seed", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.LoadIndex("c"); err != nil {
		t.Fatal(err)
	}

	const iterations = 25
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			if _, err := s.Upsert("c", "", []float32{float32(i + 1), 1, 0}, "x", nil, nil); err != nil {
				t.Errorf("upsert: %v", err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			if err := s.SaveIndex("c"); err != nil {
				t.Errorf("save index: %v", err)
				return
			}
		}
	}()
	wg.Wait()

	// Any snapshot left on disk must either match the current epoch or be
	// rejected; a cold load must always see every persisted vector.
	if snapshotKeyExists(t, s, coll.ID) {
		snapEpoch, err := s.loadIndexSnapshotEpoch(coll.ID)
		if err != nil {
			t.Fatalf("load snapshot epoch: %v", err)
		}
		curEpoch, err := s.collectionIndexEpoch(coll.ID)
		if err != nil {
			t.Fatalf("load collection epoch: %v", err)
		}
		if snapEpoch > curEpoch {
			t.Fatalf("snapshot epoch %d ahead of collection epoch %d", snapEpoch, curEpoch)
		}
	}

	s.idxManager.Invalidate(collectionIndexKey(coll.ID))
	if err := s.LoadIndex("c"); err != nil {
		t.Fatal(err)
	}
	idx := s.idxManager.Ready(collectionIndexKey(coll.ID))
	if idx == nil || idx.Len() != iterations+1 {
		t.Fatalf("expected index with %d vectors after cold load, got %v", iterations+1, idx)
	}
}

func TestSaveIndex_RecordsSnapshotEpoch(t *testing.T) {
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

	snapEpoch, err := s.loadIndexSnapshotEpoch(coll.ID)
	if err != nil {
		t.Fatalf("load snapshot epoch: %v", err)
	}
	curEpoch, err := s.collectionIndexEpoch(coll.ID)
	if err != nil {
		t.Fatalf("load collection epoch: %v", err)
	}
	if snapEpoch == 0 {
		t.Fatal("expected a non-zero epoch after a vector write")
	}
	if snapEpoch != curEpoch {
		t.Fatalf("snapshot epoch %d != collection epoch %d", snapEpoch, curEpoch)
	}

	if _, err := s.Upsert("c", "d2", []float32{0, 1, 0}, "two", nil, nil); err != nil {
		t.Fatal(err)
	}
	nextEpoch, err := s.collectionIndexEpoch(coll.ID)
	if err != nil {
		t.Fatalf("load collection epoch after write: %v", err)
	}
	if nextEpoch <= curEpoch {
		t.Fatalf("expected epoch to advance on write, before=%d after=%d", curEpoch, nextEpoch)
	}
}

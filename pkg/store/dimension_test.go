package store

import (
	"context"
	"errors"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

func fixedDimEmbedBatch(dim int) func(context.Context, []string) ([][]float32, error) {
	return func(_ context.Context, texts []string) ([][]float32, error) {
		out := make([][]float32, len(texts))
		for i, text := range texts {
			v := make([]float32, dim)
			for j := range v {
				v[j] = 1
			}
			v[0] += float32(len(text))
			out[i] = v
		}
		return out, nil
	}
}

func TestUpsert_DimensionMismatchReturnsError(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "one", nil, nil); err != nil {
		t.Fatal(err)
	}

	_, err := s.Upsert("c", "d2", []float32{1, 0, 0, 0, 0}, "two", nil, nil)
	if !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch, got %v", err)
	}

	coll, _ := s.GetCollection("c")
	count, err := s.EmbeddingCount(coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("rejected upsert must not persist: count=%d", count)
	}
}

func TestUpsertBatch_MixedDimensionsRollsBack(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}

	_, err := s.UpsertBatch("c",
		[][]float32{{1, 0, 0}, {0, 1, 0, 0}},
		[]string{"a", "b"}, nil, nil)
	if !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch, got %v", err)
	}

	coll, _ := s.GetCollection("c")
	count, err := s.EmbeddingCount(coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("mixed-dimension batch must roll back entirely: count=%d", count)
	}

	// A failed batch must not record the dimension either.
	if _, err := s.Upsert("c", "d", []float32{1, 0, 0, 0, 0}, "ok", nil, nil); err != nil {
		t.Fatalf("dimension should not be recorded after rollback: %v", err)
	}
}

func TestUpsertBatch_DimensionMismatchAgainstExisting(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "one", nil, nil); err != nil {
		t.Fatal(err)
	}

	_, err := s.UpsertBatch("c",
		[][]float32{{0, 1, 0, 0}, {0, 0, 1, 0}},
		[]string{"two", "three"}, nil, nil)
	if !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch, got %v", err)
	}
}

func TestSearch_DimensionMismatchReturnsError(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "one", nil, nil); err != nil {
		t.Fatal(err)
	}

	_, err := s.Search("c", []float32{1, 0, 0, 0}, types.SearchOptions{
		TopK:            5,
		UseVectorSearch: true,
	})
	if !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch, got %v", err)
	}

	results, err := s.Search("c", []float32{1, 0, 0}, types.SearchOptions{
		TopK:            5,
		UseVectorSearch: true,
	})
	if err != nil {
		t.Fatalf("matching dimension search failed: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("expected results for matching dimension")
	}
}

func TestMemory_DimensionMismatchReturnsError(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m1", UserID: "u", Content: "cats", Vector: []float32{1, 0},
	}); err != nil {
		t.Fatal(err)
	}

	_, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m2", UserID: "u", Content: "dogs", Vector: []float32{1, 0, 0},
	})
	if !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch on SaveMemory, got %v", err)
	}

	_, err = s.UpdateMemory(types.MemoryUpdateRequest{
		MemoryID: "m1", Vector: []float32{1, 0, 0},
	})
	if !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch on UpdateMemory, got %v", err)
	}

	// Updating other fields without touching the vector still works.
	newContent := "cats updated"
	if _, err := s.UpdateMemory(types.MemoryUpdateRequest{
		MemoryID: "m1", Content: &newContent,
	}); err != nil {
		t.Fatalf("content-only update failed: %v", err)
	}

	_, err = s.SearchMemory(types.MemorySearchRequest{
		UserID: "u", QueryVector: []float32{1, 0, 0}, TopK: 5,
	})
	if !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch on SearchMemory, got %v", err)
	}

	resp, err := s.SearchMemory(types.MemorySearchRequest{
		UserID: "u", QueryVector: []float32{1, 0}, TopK: 5,
	})
	if err != nil {
		t.Fatalf("matching dimension memory search failed: %v", err)
	}
	if len(resp.Results) == 0 {
		t.Fatal("expected memory results for matching dimension")
	}
}

func TestCollection_DimensionResetsWhenEmptied(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	id, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "one", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	coll, _ := s.GetCollection("c")
	if err := s.DeleteEmbedding(coll.ID, id); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Upsert("c", "d2", []float32{1, 0, 0, 0, 0}, "two", nil, nil); err != nil {
		t.Fatalf("expected dimension reset after collection emptied: %v", err)
	}
}

func TestMemory_DimensionResetsWhenBucketEmptied(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m1", UserID: "u", Content: "cats", Vector: []float32{1, 0},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteMemory("m1"); err != nil {
		t.Fatal(err)
	}

	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m2", UserID: "u", Content: "dogs", Vector: []float32{1, 0, 0},
	}); err != nil {
		t.Fatalf("expected dimension reset after bucket emptied: %v", err)
	}
}

func TestDeleteCollection_ClearsDimension(t *testing.T) {
	s := newTestStore(t)
	coll, err := s.CreateCollection("c")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "one", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteCollection("c"); err != nil {
		t.Fatal(err)
	}

	err = s.View(func(tx KVTxn) error {
		_, err := tx.Get(embeddingDimKey(coll.ID))
		return err
	})
	if err != ErrKVNotFound {
		t.Fatalf("expected dimension key to be deleted, got %v", err)
	}
}

func TestDimension_InferredFromLegacyDataWithoutRecord(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	coll, _ := s.GetCollection("c")
	if _, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "one", nil, nil); err != nil {
		t.Fatal(err)
	}
	// Simulate data written before dimension tracking existed.
	if err := s.Update(func(tx KVTxn) error {
		return tx.Delete(embeddingDimKey(coll.ID))
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Upsert("c", "d2", []float32{1, 0, 0, 0, 0}, "two", nil, nil); !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch inferred from legacy vectors, got %v", err)
	}
	if _, err := s.Search("c", []float32{1, 0, 0, 0}, types.SearchOptions{
		TopK: 5, UseVectorSearch: true,
	}); !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch on search against legacy vectors, got %v", err)
	}
	if _, err := s.Search("c", []float32{1, 0, 0}, types.SearchOptions{
		TopK: 5, UseVectorSearch: true,
	}); err != nil {
		t.Fatalf("matching legacy dimension search failed: %v", err)
	}

	// Legacy memory vectors are inferred the same way.
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m1", UserID: "u", Content: "cats", Vector: []float32{1, 0},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(tx KVTxn) error {
		return tx.Delete(memoryDimKey("memory:user:u:default"))
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m2", UserID: "u", Content: "dogs", Vector: []float32{1, 0, 0},
	}); !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch inferred from legacy memory vectors, got %v", err)
	}
	if _, err := s.SearchMemory(types.MemorySearchRequest{
		UserID: "u", QueryVector: []float32{1, 0, 0}, TopK: 5,
	}); !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch on memory search against legacy vectors, got %v", err)
	}
}

func TestReembedCollection(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	id1, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "alpha", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	id2, err := s.Upsert("c", "d2", []float32{0, 1, 0}, "beta", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Vector-only record without content cannot be re-embedded.
	if _, err := s.Upsert("c", "d3", []float32{0, 0, 1}, "", nil, nil); err != nil {
		t.Fatal(err)
	}

	coll, _ := s.GetCollection("c")
	if err := s.LoadIndex("c"); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveIndex("c"); err != nil {
		t.Fatal(err)
	}

	res, err := s.ReembedCollection("c", fixedDimEmbedBatch(4))
	if err != nil {
		t.Fatalf("reembed: %v", err)
	}
	if res.Total != 3 || res.Migrated != 2 || res.Skipped != 1 || res.Dimension != 4 {
		t.Fatalf("unexpected result: %+v", res)
	}

	emb, err := s.GetEmbedding(coll.ID, id1, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(emb.Vector) != 4 {
		t.Fatalf("expected 4-dim vector after reembed, got %d", len(emb.Vector))
	}
	if emb.Content != "alpha" {
		t.Fatalf("content must be preserved, got %q", emb.Content)
	}
	emb2, err := s.GetEmbedding(coll.ID, id2, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(emb2.Vector) != 4 {
		t.Fatalf("expected 4-dim vector after reembed, got %d", len(emb2.Vector))
	}

	// Old dimension is rejected, the new dimension is accepted.
	if _, err := s.Upsert("c", "d4", []float32{1, 0, 0}, "x", nil, nil); !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch for old dimension, got %v", err)
	}
	if _, err := s.Upsert("c", "d5", []float32{1, 0, 0, 0}, "x", nil, nil); err != nil {
		t.Fatalf("new dimension should be accepted: %v", err)
	}

	// Search through the rebuilt index works with the new dimension.
	results, err := s.Search("c", []float32{1, 1, 1, 1}, types.SearchOptions{
		TopK:            3,
		UseVectorSearch: true,
	})
	if err != nil {
		t.Fatalf("search after reembed: %v", err)
	}
	if len(results) == 0 || results[0].Score <= 0 {
		t.Fatalf("expected positive-score results after reembed, got %+v", results)
	}

	// Stale index snapshot must be removed.
	err = s.View(func(tx KVTxn) error {
		_, err := tx.Get([]byte(idxSnapshotPrefix + coll.ID))
		return err
	})
	if err != ErrKVNotFound {
		t.Fatalf("expected stale snapshot to be removed, got %v", err)
	}
}

func TestReembedCollection_SkippedOldVectorsExcludedFromSearch(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	// Vector-only record without content: cannot be re-embedded.
	oldID, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	newID, err := s.Upsert("c", "d2", []float32{0, 1, 0}, "keep me", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	coll, _ := s.GetCollection("c")
	if err := s.LoadIndex("c"); err != nil {
		t.Fatal(err)
	}

	res, err := s.ReembedCollection("c", fixedDimEmbedBatch(4))
	if err != nil {
		t.Fatalf("reembed: %v", err)
	}
	if res.Total != 2 || res.Migrated != 1 || res.Skipped != 1 {
		t.Fatalf("unexpected result: %+v", res)
	}

	assertOnlyMigrated := func(stage string) {
		t.Helper()
		results, err := s.Search("c", []float32{1, 1, 1, 1}, types.SearchOptions{
			TopK:            5,
			UseVectorSearch: true,
		})
		if err != nil {
			t.Fatalf("%s: search: %v", stage, err)
		}
		if len(results) != 1 {
			t.Fatalf("%s: expected only the migrated vector, got %+v", stage, results)
		}
		if results[0].ID != newID {
			t.Fatalf("%s: expected %s, got %s", stage, newID, results[0].ID)
		}
		if results[0].Score <= 0 {
			t.Fatalf("%s: expected positive score, got %.4f", stage, results[0].Score)
		}
	}
	assertOnlyMigrated("after reembed")

	// A forced index rebuild must not resurrect the skipped old-dimension vector.
	if err := s.RebuildVectorIndex("c"); err != nil {
		t.Fatal(err)
	}
	assertOnlyMigrated("after rebuild")

	// Nor must a cold LoadIndex rebuild.
	s.mu.Lock()
	delete(s.indexes, coll.ID)
	s.mu.Unlock()
	if err := s.LoadIndex("c"); err != nil {
		t.Fatal(err)
	}
	assertOnlyMigrated("after cold load")

	// The skipped record itself is still preserved for inspection.
	old, err := s.GetEmbedding(coll.ID, oldID, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(old.Vector) != 3 {
		t.Fatalf("expected skipped vector to be preserved at 3 dims, got %d", len(old.Vector))
	}
}

func TestReembedCollection_OnlyVectorRecordsKeepsDimension(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "", nil, nil); err != nil {
		t.Fatal(err)
	}

	res, err := s.ReembedCollection("c", fixedDimEmbedBatch(4))
	if err != nil {
		t.Fatalf("reembed: %v", err)
	}
	if res.Total != 1 || res.Migrated != 0 || res.Skipped != 1 || res.Dimension != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	// Dimension remains the original one.
	if _, err := s.Upsert("c", "d2", []float32{1, 0, 0}, "x", nil, nil); err != nil {
		t.Fatalf("original dimension should still be accepted: %v", err)
	}
}

func TestReembedMemoryBucket(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m1", UserID: "u", Content: "cats", Vector: []float32{1, 0},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m2", UserID: "u", Content: "dogs", Vector: []float32{0, 1},
	}); err != nil {
		t.Fatal(err)
	}

	bucketID := "memory:user:u:default"
	res, err := s.ReembedMemoryBucket(bucketID, fixedDimEmbedBatch(3))
	if err != nil {
		t.Fatalf("reembed bucket: %v", err)
	}
	if res.Total != 2 || res.Migrated != 2 || res.Skipped != 0 || res.Dimension != 3 {
		t.Fatalf("unexpected result: %+v", res)
	}

	rec, err := s.GetMemory("m1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Vector) != 3 {
		t.Fatalf("expected 3-dim vector after reembed, got %d", len(rec.Vector))
	}
	if rec.Content != "cats" {
		t.Fatalf("content must be preserved, got %q", rec.Content)
	}

	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m3", UserID: "u", Content: "birds", Vector: []float32{1, 0},
	}); !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch for old dimension, got %v", err)
	}

	resp, err := s.SearchMemory(types.MemorySearchRequest{
		UserID: "u", QueryVector: []float32{1, 1, 1}, TopK: 5,
	})
	if err != nil {
		t.Fatalf("search after reembed: %v", err)
	}
	if len(resp.Results) == 0 {
		t.Fatal("expected memories after reembed")
	}
}

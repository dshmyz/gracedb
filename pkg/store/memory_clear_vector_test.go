package store

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

func TestUpdateMemory_ClearVectorDeletesKeyAndResetsVectorSpace(t *testing.T) {
	s := newTestStore(t)
	s.SetEmbedderModel("model-a")
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m1", UserID: "u", Content: "cats", Vector: []float32{1, 0, 0},
	}); err != nil {
		t.Fatal(err)
	}
	bucketID, err := s.memoryBucketID("m1")
	if err != nil {
		t.Fatal(err)
	}
	bucketKey := memoryIndexKey(bucketID)
	vecKey := []byte(fmt.Sprintf("%s%s:%s", memVecPrefix, bucketID, "m1"))

	// Hydrate the bucket index so the update path also removes the vector from
	// the resident index.
	if _, err := s.SearchMemory(types.MemorySearchRequest{
		UserID: "u", QueryVector: []float32{1, 0, 0}, TopK: 5,
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := s.UpdateMemory(types.MemoryUpdateRequest{
		MemoryID: "m1", Vector: []float32{},
	}); err != nil {
		t.Fatalf("clear vector: %v", err)
	}

	err = s.View(func(tx KVTxn) error {
		if _, err := tx.Get(vecKey); err != ErrKVNotFound {
			return fmt.Errorf("expected vector key deleted, got %v", err)
		}
		if _, err := tx.Get(memoryDimKey(bucketID)); err != ErrKVNotFound {
			return fmt.Errorf("expected dimension record cleared, got %v", err)
		}
		if _, err := tx.Get(memoryModelKey(bucketID)); err != ErrKVNotFound {
			return fmt.Errorf("expected model record cleared, got %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if idx := s.idxManager.Ready(bucketKey); idx != nil && idx.Len() != 0 {
		t.Fatalf("expected cleared vector removed from index, got len %d", idx.Len())
	}
	if dim, err := s.memoryBucketDim(bucketID); err != nil || dim != 0 {
		t.Fatalf("expected bucket dimension 0, got %d (err=%v)", dim, err)
	}
	rec, err := s.GetMemory("m1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Vector) != 0 {
		t.Fatalf("expected cleared vector on record, got %v", rec.Vector)
	}

	// With no vectors left the bucket can start fresh under a new model and
	// dimension without a Reembed migration.
	s.SetEmbedderModel("model-b")
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m2", UserID: "u", Content: "dogs", Vector: []float32{0, 1, 0, 0},
	}); err != nil {
		t.Fatalf("save new-dimension vector after clearing old one: %v", err)
	}
	resp, err := s.SearchMemory(types.MemorySearchRequest{
		UserID: "u", QueryVector: []float32{0, 1, 0, 0}, TopK: 5,
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(resp.Results) != 1 || resp.Results[0].Memory.ID != "m2" {
		t.Fatalf("expected only m2, got %+v", resp.Results)
	}

	// Cold rebuild must not resurrect the cleared memory.
	s.idxManager.Invalidate(bucketKey)
	if err := s.idxManager.Ensure(context.Background(), bucketKey); err != nil {
		t.Fatal(err)
	}
	idx := s.idxManager.Ready(bucketKey)
	if idx == nil || idx.Len() != 1 {
		t.Fatalf("expected rebuilt index with 1 vector, got %v", idx)
	}
}

func TestUpdateMemory_ClearVectorKeepsVectorSpaceWhenOthersRemain(t *testing.T) {
	s := newTestStore(t)
	s.SetEmbedderModel("model-a")
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m1", UserID: "u", Content: "cats", Vector: []float32{1, 0, 0},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m2", UserID: "u", Content: "dogs", Vector: []float32{0, 1, 0},
	}); err != nil {
		t.Fatal(err)
	}
	bucketID, err := s.memoryBucketID("m1")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.UpdateMemory(types.MemoryUpdateRequest{
		MemoryID: "m1", Vector: []float32{},
	}); err != nil {
		t.Fatalf("clear vector: %v", err)
	}

	vecKey1 := []byte(fmt.Sprintf("%s%s:%s", memVecPrefix, bucketID, "m1"))
	vecKey2 := []byte(fmt.Sprintf("%s%s:%s", memVecPrefix, bucketID, "m2"))
	err = s.View(func(tx KVTxn) error {
		if _, err := tx.Get(vecKey1); err != ErrKVNotFound {
			return fmt.Errorf("expected m1 vector key deleted, got %v", err)
		}
		if _, err := tx.Get(vecKey2); err != nil {
			return fmt.Errorf("expected m2 vector key preserved: %v", err)
		}
		if _, err := tx.Get(memoryDimKey(bucketID)); err != nil {
			return fmt.Errorf("expected dimension record preserved: %v", err)
		}
		model, err := tx.Get(memoryModelKey(bucketID))
		if err != nil {
			return fmt.Errorf("expected model record preserved: %v", err)
		}
		if string(model) != "model-a" {
			return fmt.Errorf("expected model-a, got %q", model)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if dim, err := s.memoryBucketDim(bucketID); err != nil || dim != 3 {
		t.Fatalf("expected bucket dimension 3, got %d (err=%v)", dim, err)
	}
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m3", UserID: "u", Content: "birds", Vector: []float32{1, 0, 0, 0},
	}); !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch while m2 keeps dimension 3, got %v", err)
	}
	resp, err := s.SearchMemory(types.MemorySearchRequest{
		UserID: "u", QueryVector: []float32{0, 1, 0}, TopK: 5,
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(resp.Results) != 1 || resp.Results[0].Memory.ID != "m2" {
		t.Fatalf("expected only m2, got %+v", resp.Results)
	}
}

func TestMemoryBucket_IgnoresLegacyEmptyVectorKeys(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m-empty", UserID: "u", Content: "legacy cleared", Vector: []float32{1, 0, 0},
	}); err != nil {
		t.Fatal(err)
	}
	bucketID, err := s.memoryBucketID("m-empty")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate the old buggy state: a zero-length vector value left in KV and
	// the bucket's dimension/model records removed.
	vecKey := []byte(fmt.Sprintf("%s%s:%s", memVecPrefix, bucketID, "m-empty"))
	if err := s.Update(func(tx KVTxn) error {
		if err := tx.Set(vecKey, vectorToBytes([]float32{})); err != nil {
			return err
		}
		if err := tx.Delete(memoryDimKey(bucketID)); err != nil {
			return err
		}
		return tx.Delete(memoryModelKey(bucketID))
	}); err != nil {
		t.Fatal(err)
	}
	s.SetEmbedderModel("model-b")

	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m-good", UserID: "u", Content: "dogs", Vector: []float32{0, 1, 0, 0},
	}); err != nil {
		t.Fatalf("save after legacy empty vector should succeed: %v", err)
	}

	// Dimension inference must skip the empty legacy key.
	if err := s.Update(func(tx KVTxn) error {
		return tx.Delete(memoryDimKey(bucketID))
	}); err != nil {
		t.Fatal(err)
	}
	if dim, err := s.memoryBucketDim(bucketID); err != nil || dim != 4 {
		t.Fatalf("expected inferred dimension 4, got %d (err=%v)", dim, err)
	}

	vectors, err := s.readMemoryVectors(context.Background(), bucketID)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := vectors["m-empty"]; ok {
		t.Fatal("expected legacy empty vector key to be skipped")
	}
	if len(vectors) != 1 || len(vectors["m-good"]) != 4 {
		t.Fatalf("expected only m-good vector, got %v", vectors)
	}
}

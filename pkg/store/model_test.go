package store

import (
	"errors"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

func TestModelMismatch_CollectionWriteAndSearch(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	s.SetEmbedderModel("model-a")
	if _, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "one", nil, nil); err != nil {
		t.Fatal(err)
	}

	// Same dimension, different model: write and search must both fail.
	s.SetEmbedderModel("model-b")
	if _, err := s.Upsert("c", "d2", []float32{1, 0, 0}, "two", nil, nil); !errors.Is(err, types.ErrModelMismatch) {
		t.Fatalf("expected ErrModelMismatch on write, got %v", err)
	}
	if _, err := s.Search("c", []float32{1, 0, 0}, types.SearchOptions{
		TopK: 5, UseVectorSearch: true,
	}); !errors.Is(err, types.ErrModelMismatch) {
		t.Fatalf("expected ErrModelMismatch on search, got %v", err)
	}

	// Switching back to the recorded model works.
	s.SetEmbedderModel("model-a")
	if _, err := s.Upsert("c", "d2", []float32{1, 0, 0}, "two", nil, nil); err != nil {
		t.Fatalf("write with original model failed: %v", err)
	}
	if _, err := s.Search("c", []float32{1, 0, 0}, types.SearchOptions{
		TopK: 5, UseVectorSearch: true,
	}); err != nil {
		t.Fatalf("search with original model failed: %v", err)
	}
}

func TestModelMismatch_Memory(t *testing.T) {
	s := newTestStore(t)
	s.SetEmbedderModel("model-a")
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m1", UserID: "u", Content: "cats", Vector: []float32{1, 0},
	}); err != nil {
		t.Fatal(err)
	}

	s.SetEmbedderModel("model-b")
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m2", UserID: "u", Content: "dogs", Vector: []float32{1, 0},
	}); !errors.Is(err, types.ErrModelMismatch) {
		t.Fatalf("expected ErrModelMismatch on SaveMemory, got %v", err)
	}
	if _, err := s.UpdateMemory(types.MemoryUpdateRequest{
		MemoryID: "m1", Vector: []float32{1, 0},
	}); !errors.Is(err, types.ErrModelMismatch) {
		t.Fatalf("expected ErrModelMismatch on UpdateMemory, got %v", err)
	}
	if _, err := s.SearchMemory(types.MemorySearchRequest{
		UserID: "u", QueryVector: []float32{1, 0}, TopK: 5,
	}); !errors.Is(err, types.ErrModelMismatch) {
		t.Fatalf("expected ErrModelMismatch on SearchMemory, got %v", err)
	}

	s.SetEmbedderModel("model-a")
	resp, err := s.SearchMemory(types.MemorySearchRequest{
		UserID: "u", QueryVector: []float32{1, 0}, TopK: 5,
	})
	if err != nil {
		t.Fatalf("search with original model failed: %v", err)
	}
	if len(resp.Results) == 0 {
		t.Fatal("expected memory results with original model")
	}
}

func TestModelMismatch_LegacyVectorsRequireReembed(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	// Written before any model was configured: model metadata is absent.
	if _, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "one", nil, nil); err != nil {
		t.Fatal(err)
	}

	s.SetEmbedderModel("model-a")
	if _, err := s.Upsert("c", "d2", []float32{1, 0, 0}, "two", nil, nil); !errors.Is(err, types.ErrModelMismatch) {
		t.Fatalf("expected ErrModelMismatch on write to legacy data, got %v", err)
	}
	if _, err := s.Search("c", []float32{1, 0, 0}, types.SearchOptions{
		TopK: 5, UseVectorSearch: true,
	}); !errors.Is(err, types.ErrModelMismatch) {
		t.Fatalf("expected ErrModelMismatch on search of legacy data, got %v", err)
	}

	res, err := s.ReembedCollection("c", fixedDimEmbedBatch(3))
	if err != nil {
		t.Fatalf("reembed: %v", err)
	}
	if res.Migrated != 1 || res.Model != "model-a" {
		t.Fatalf("unexpected reembed result: %+v", res)
	}
	if _, err := s.Upsert("c", "d2", []float32{1, 0, 0}, "two", nil, nil); err != nil {
		t.Fatalf("write after reembed failed: %v", err)
	}
}

func TestReembed_UpdatesRecordedModel(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	s.SetEmbedderModel("model-a")
	if _, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "one", nil, nil); err != nil {
		t.Fatal(err)
	}

	s.SetEmbedderModel("model-b")
	res, err := s.ReembedCollection("c", fixedDimEmbedBatch(3))
	if err != nil {
		t.Fatalf("reembed: %v", err)
	}
	if res.Model != "model-b" {
		t.Fatalf("expected result model model-b, got %q", res.Model)
	}
	if _, err := s.Upsert("c", "d2", []float32{1, 0, 0}, "two", nil, nil); err != nil {
		t.Fatalf("write with migrated model failed: %v", err)
	}

	s.SetEmbedderModel("model-a")
	if _, err := s.Upsert("c", "d3", []float32{1, 0, 0}, "three", nil, nil); !errors.Is(err, types.ErrModelMismatch) {
		t.Fatalf("expected ErrModelMismatch for old model after migration, got %v", err)
	}
}

func TestReembedMemoryBucket_UpdatesRecordedModel(t *testing.T) {
	s := newTestStore(t)
	s.SetEmbedderModel("model-a")
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m1", UserID: "u", Content: "cats", Vector: []float32{1, 0},
	}); err != nil {
		t.Fatal(err)
	}

	s.SetEmbedderModel("model-b")
	res, err := s.ReembedMemoryBucket("memory:user:u:default", fixedDimEmbedBatch(2))
	if err != nil {
		t.Fatalf("reembed bucket: %v", err)
	}
	if res.Model != "model-b" {
		t.Fatalf("expected result model model-b, got %q", res.Model)
	}
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m2", UserID: "u", Content: "dogs", Vector: []float32{1, 1},
	}); err != nil {
		t.Fatalf("save memory with migrated model failed: %v", err)
	}
}

func TestModel_ResetWhenCollectionEmptied(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	s.SetEmbedderModel("model-a")
	id, err := s.Upsert("c", "d1", []float32{1, 0, 0}, "one", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	coll, _ := s.GetCollection("c")
	if err := s.DeleteEmbedding(coll.ID, id); err != nil {
		t.Fatal(err)
	}

	s.SetEmbedderModel("model-b")
	if _, err := s.Upsert("c", "d2", []float32{1, 0, 0}, "two", nil, nil); err != nil {
		t.Fatalf("expected model reset after collection emptied: %v", err)
	}
}

package gracedb

import (
	"errors"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

type modeledEmbedder struct {
	*mockEmbedder
	model string
}

func (m modeledEmbedder) ModelID() string { return m.model }

func TestDB_ModelSwitchSameDimRejectedAndReembedFixes(t *testing.T) {
	db := testDB(t, WithEmbedder(modeledEmbedder{newMockEmbedder(4), "openai/model-a"}))
	if _, err := db.CreateCollection("docs"); err != nil {
		t.Fatal(err)
	}
	id1, err := db.InsertText("docs", "d1", "hello world", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveMemory(types.MemorySaveRequest{
		UserID: "u", Namespace: "n", Content: "user likes cats",
	}); err != nil {
		t.Fatal(err)
	}

	// Same dimension, different model: must be rejected instead of silently
	// mixing vector spaces.
	if err := db.SetEmbedder(modeledEmbedder{newMockEmbedder(4), "openai/model-b"}); err != nil {
		t.Fatalf("set embedder: %v", err)
	}

	if _, err := db.InsertText("docs", "d2", "new doc", nil); !errors.Is(err, types.ErrModelMismatch) {
		t.Fatalf("expected ErrModelMismatch on InsertText, got %v", err)
	}
	if _, err := db.SearchText("docs", "hello world", 3); !errors.Is(err, types.ErrModelMismatch) {
		t.Fatalf("expected ErrModelMismatch on SearchText, got %v", err)
	}
	if _, err := db.SaveMemory(types.MemorySaveRequest{
		UserID: "u", Namespace: "n", Content: "user likes dogs",
	}); !errors.Is(err, types.ErrModelMismatch) {
		t.Fatalf("expected ErrModelMismatch on SaveMemory, got %v", err)
	}
	if _, err := db.SearchMemory(types.MemorySearchRequest{
		UserID: "u", Namespace: "n", Query: "cats", TopK: 5,
	}); !errors.Is(err, types.ErrModelMismatch) {
		t.Fatalf("expected ErrModelMismatch on SearchMemory, got %v", err)
	}

	res, err := db.ReembedAll()
	if err != nil {
		t.Fatalf("reembed all: %v", err)
	}
	if res.Migrated != 2 || res.Dimension != 4 || res.Model != "openai/model-b" {
		t.Fatalf("unexpected reembed result: %+v", res)
	}

	if _, err := db.InsertText("docs", "d2", "new doc", nil); err != nil {
		t.Fatalf("insert after reembed: %v", err)
	}
	if _, err := db.SearchText("docs", "hello world", 3); err != nil {
		t.Fatalf("search after reembed: %v", err)
	}
	if _, err := db.SaveMemory(types.MemorySaveRequest{
		UserID: "u", Namespace: "n", Content: "user likes dogs",
	}); err != nil {
		t.Fatalf("save memory after reembed: %v", err)
	}
	resp, err := db.SearchMemory(types.MemorySearchRequest{
		UserID: "u", Namespace: "n", Query: "cats", TopK: 5,
	})
	if err != nil {
		t.Fatalf("search memory after reembed: %v", err)
	}
	if len(resp.Results) == 0 {
		t.Fatal("expected memories recallable after reembed")
	}
	emb, err := db.GetEmbedding("docs", id1, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(emb.Vector) != 4 {
		t.Fatalf("expected 4-dim vector, got %d", len(emb.Vector))
	}
}

func TestDB_EmbedderModelOverride(t *testing.T) {
	db := testDB(t, WithEmbedder(newMockEmbedder(4)), WithEmbedderModel("custom/v1"))
	if _, err := db.CreateCollection("docs"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertText("docs", "d1", "hello", nil); err != nil {
		t.Fatal(err)
	}

	db.SetEmbedderModel("custom/v2")
	if _, err := db.InsertText("docs", "d2", "world", nil); !errors.Is(err, types.ErrModelMismatch) {
		t.Fatalf("expected ErrModelMismatch after model override change, got %v", err)
	}
	if _, err := db.SearchText("docs", "hello", 3); !errors.Is(err, types.ErrModelMismatch) {
		t.Fatalf("expected ErrModelMismatch on search after override change, got %v", err)
	}

	res, err := db.ReembedCollection("docs")
	if err != nil {
		t.Fatalf("reembed: %v", err)
	}
	if res.Model != "custom/v2" || res.Migrated != 1 {
		t.Fatalf("unexpected reembed result: %+v", res)
	}
	if _, err := db.InsertText("docs", "d2", "world", nil); err != nil {
		t.Fatalf("insert after reembed: %v", err)
	}
	if _, err := db.SearchText("docs", "hello", 3); err != nil {
		t.Fatalf("search after reembed: %v", err)
	}
}

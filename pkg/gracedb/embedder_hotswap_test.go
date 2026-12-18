package gracedb

import (
	"context"
	"errors"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

// mismatchedEmbedder reports one dimension via Dimension() but returns vectors
// of another dimension, simulating a misbehaving embedder.
type mismatchedEmbedder struct {
	reported int
	returned int
}

func (m mismatchedEmbedder) Embed(_ context.Context, _ string) ([]float32, error) {
	return make([]float32, m.returned), nil
}

func (m mismatchedEmbedder) EmbedBatch(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = make([]float32, m.returned)
	}
	return out, nil
}

func (m mismatchedEmbedder) Dimension() int { return m.reported }

func TestOpen_VectorDimMismatchWithEmbedder(t *testing.T) {
	_, err := Open(t.TempDir(), WithEmbedder(newMockEmbedder(8)), WithVectorDim(4))
	if !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch, got %v", err)
	}
}

func TestOpen_ValidatesEmbedderOutputDimension(t *testing.T) {
	db := testDB(t, WithEmbedder(mismatchedEmbedder{reported: 4, returned: 6}))
	if _, err := db.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertText("c", "d1", "hello", nil); !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected InsertText to reject mismatched embedder output, got %v", err)
	}
	if _, err := db.SaveMemory(types.MemorySaveRequest{UserID: "u", Content: "cats"}); !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected SaveMemory to reject mismatched embedder output, got %v", err)
	}
	if _, err := db.SearchText("c", "hello", 3); !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected SearchText to reject mismatched embedder output, got %v", err)
	}

	// A configured VectorDim also validates embedders that do not report a dim.
	db2 := testDB(t, WithEmbedder(mismatchedEmbedder{reported: 0, returned: 3}), WithVectorDim(4))
	if _, err := db2.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	if _, err := db2.InsertText("c", "d1", "hello", nil); !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected VectorDim to reject mismatched embedder output, got %v", err)
	}
}

func TestDB_SetEmbedderHotSwitch(t *testing.T) {
	db := testDBWithEmbedder(t, 4)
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

	// Hot-swap to an embedder with a different dimension (no reopen).
	if err := db.SetEmbedder(newMockEmbedder(8)); err != nil {
		t.Fatalf("set embedder: %v", err)
	}
	if !db.HasEmbedder() {
		t.Fatal("expected embedder after SetEmbedder")
	}

	if _, err := db.InsertText("docs", "d2", "new doc", nil); !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch on InsertText after switch, got %v", err)
	}
	if _, err := db.SearchText("docs", "hello", 3); !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch on SearchText after switch, got %v", err)
	}
	if _, err := db.SaveMemory(types.MemorySaveRequest{
		UserID: "u", Namespace: "n", Content: "user likes dogs",
	}); !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch on SaveMemory after switch, got %v", err)
	}
	if _, err := db.SearchMemory(types.MemorySearchRequest{
		UserID: "u", Namespace: "n", Query: "cats", TopK: 5,
	}); !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch on SearchMemory after switch, got %v", err)
	}

	res, err := db.ReembedAll()
	if err != nil {
		t.Fatalf("reembed all: %v", err)
	}
	if res.Migrated != 2 || res.Dimension != 8 {
		t.Fatalf("unexpected reembed result: %+v", res)
	}

	if _, err := db.InsertText("docs", "d2", "new doc", nil); err != nil {
		t.Fatalf("insert after reembed: %v", err)
	}
	if _, err := db.SaveMemory(types.MemorySaveRequest{
		UserID: "u", Namespace: "n", Content: "user likes dogs",
	}); err != nil {
		t.Fatalf("save memory after reembed: %v", err)
	}
	emb, err := db.GetEmbedding("docs", id1, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(emb.Vector) != 8 {
		t.Fatalf("expected 8-dim vector after hot-switch + reembed, got %d", len(emb.Vector))
	}
}

func TestDB_SetEmbedderRespectsVectorDim(t *testing.T) {
	db := testDB(t, WithEmbedder(newMockEmbedder(4)), WithVectorDim(4))
	if err := db.SetEmbedder(newMockEmbedder(8)); !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch when new embedder conflicts with VectorDim, got %v", err)
	}
	if err := db.SetEmbedder(newMockEmbedder(4)); err != nil {
		t.Fatalf("compatible embedder rejected: %v", err)
	}
	if err := db.SetEmbedder(nil); err != nil {
		t.Fatalf("nil embedder rejected: %v", err)
	}
	if db.HasEmbedder() {
		t.Fatal("expected HasEmbedder false after SetEmbedder(nil)")
	}
	if _, err := db.InsertText("c", "d", "hello", nil); !errors.Is(err, types.ErrEmbedderNotConfigured) {
		t.Fatalf("expected ErrEmbedderNotConfigured after disabling embedder, got %v", err)
	}
}

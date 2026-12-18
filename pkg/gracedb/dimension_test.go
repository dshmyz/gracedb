package gracedb

import (
	"errors"
	"os"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

func openDBAt(t *testing.T, dir string, dim int) *DB {
	t.Helper()
	db, err := Open(dir, WithEmbedder(newMockEmbedder(dim)))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	return db
}

func TestDB_DimensionSwitchInsertTextReturnsErrorAndReembedFixes(t *testing.T) {
	dir, err := os.MkdirTemp("", "gracedb-dim-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	db := openDBAt(t, dir, 4)
	if _, err := db.CreateCollection("docs"); err != nil {
		t.Fatal(err)
	}
	id1, err := db.InsertText("docs", "d1", "hello world", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertText("docs", "d2", "second doc", nil); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen with an embedder of a different dimension (model switch).
	db2 := openDBAt(t, dir, 8)
	defer db2.Close()

	_, err = db2.InsertText("docs", "d3", "new doc", nil)
	if !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch on insert, got %v", err)
	}

	_, err = db2.Search("docs", make([]float32, 8), types.SearchOptions{
		TopK: 3, UseVectorSearch: true,
	})
	if !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch on search, got %v", err)
	}

	res, err := db2.ReembedCollection("docs")
	if err != nil {
		t.Fatalf("reembed: %v", err)
	}
	if res.Total != 2 || res.Migrated != 2 || res.Dimension != 8 {
		t.Fatalf("unexpected reembed result: %+v", res)
	}

	if _, err := db2.InsertText("docs", "d3", "new doc", nil); err != nil {
		t.Fatalf("insert after reembed: %v", err)
	}
	emb, err := db2.GetEmbedding("docs", id1, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(emb.Vector) != 8 {
		t.Fatalf("expected 8-dim vector after reembed, got %d", len(emb.Vector))
	}
	results, err := db2.SearchText("docs", "hello world", 3)
	if err != nil {
		t.Fatalf("search after reembed: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("expected search results after reembed")
	}
}

func TestDB_MemoryDimensionSwitchAndReembed(t *testing.T) {
	dir, err := os.MkdirTemp("", "gracedb-dim-mem-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	db := openDBAt(t, dir, 4)
	if _, err := db.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m1", UserID: "u", Namespace: "n", Content: "user likes cats",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db2 := openDBAt(t, dir, 8)
	defer db2.Close()

	_, err = db2.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m2", UserID: "u", Namespace: "n", Content: "user likes dogs",
	})
	if !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch on SaveMemory, got %v", err)
	}
	_, err = db2.SearchMemory(types.MemorySearchRequest{
		UserID: "u", Namespace: "n", Query: "cats", TopK: 5,
	})
	if !errors.Is(err, types.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch on SearchMemory, got %v", err)
	}

	buckets, err := db2.EnumMemoryBuckets()
	if err != nil {
		t.Fatal(err)
	}
	if len(buckets) != 1 {
		t.Fatalf("expected 1 bucket, got %v", buckets)
	}
	res, err := db2.ReembedMemoryBucket(buckets[0])
	if err != nil {
		t.Fatalf("reembed bucket: %v", err)
	}
	if res.Total != 1 || res.Migrated != 1 || res.Dimension != 8 {
		t.Fatalf("unexpected reembed result: %+v", res)
	}

	if _, err := db2.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m2", UserID: "u", Namespace: "n", Content: "user likes dogs",
	}); err != nil {
		t.Fatalf("save after reembed: %v", err)
	}
	resp, err := db2.SearchMemory(types.MemorySearchRequest{
		UserID: "u", Namespace: "n", Query: "cats", TopK: 5,
	})
	if err != nil {
		t.Fatalf("search after reembed: %v", err)
	}
	if len(resp.Results) == 0 {
		t.Fatal("expected old memory recallable after reembed")
	}
}

func TestDB_ReembedAll(t *testing.T) {
	dir, err := os.MkdirTemp("", "gracedb-dim-all-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	db := openDBAt(t, dir, 4)
	if _, err := db.CreateCollection("docs"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertText("docs", "d1", "hello", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveMemory(types.MemorySaveRequest{
		UserID: "u", Namespace: "n", Content: "cats",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db2 := openDBAt(t, dir, 8)
	defer db2.Close()

	res, err := db2.ReembedAll()
	if err != nil {
		t.Fatalf("reembed all: %v", err)
	}
	if res.Total != 2 || res.Migrated != 2 || res.Dimension != 8 {
		t.Fatalf("unexpected reembed-all result: %+v", res)
	}
	if _, err := db2.InsertText("docs", "d2", "world", nil); err != nil {
		t.Fatalf("insert after reembed all: %v", err)
	}
	if _, err := db2.SaveMemory(types.MemorySaveRequest{
		UserID: "u", Namespace: "n", Content: "dogs",
	}); err != nil {
		t.Fatalf("save memory after reembed all: %v", err)
	}
}

func TestDB_ReembedWithoutEmbedder(t *testing.T) {
	db := testDB(t)
	if _, err := db.ReembedCollection("docs"); !errors.Is(err, types.ErrEmbedderNotConfigured) {
		t.Fatalf("expected ErrEmbedderNotConfigured, got %v", err)
	}
	if _, err := db.ReembedMemoryBucket("memory:user:u:default"); !errors.Is(err, types.ErrEmbedderNotConfigured) {
		t.Fatalf("expected ErrEmbedderNotConfigured, got %v", err)
	}
}

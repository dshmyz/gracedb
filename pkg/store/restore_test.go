package store

import (
	"bytes"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

func TestRestore_InvalidatesInMemoryIndexesAndSnapshots(t *testing.T) {
	src := newTestStore(t)
	if _, err := src.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Upsert("c", "d1", []float32{1, 0, 0}, "one", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := src.LoadIndex("c"); err != nil {
		t.Fatal(err)
	}
	if err := src.SaveIndex("c"); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := src.Backup(&buf); err != nil {
		t.Fatal(err)
	}

	dst := newTestStore(t)
	if _, err := dst.CreateCollection("other"); err != nil {
		t.Fatal(err)
	}
	if _, err := dst.Upsert("other", "o1", []float32{1, 0, 0}, "other", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := dst.LoadIndex("other"); err != nil {
		t.Fatal(err)
	}
	if err := dst.SaveIndex("other"); err != nil {
		t.Fatal(err)
	}

	if err := dst.Restore(bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatalf("restore: %v", err)
	}

	dst.mu.RLock()
	indexCount := len(dst.indexes)
	dst.mu.RUnlock()
	if indexCount != 0 {
		t.Fatalf("expected in-memory indexes to be cleared after restore, got %d", indexCount)
	}

	// Snapshots (including the one restored from the backup and dst's old one)
	// must be gone so indexes rebuild from the restored vectors.
	err := dst.View(func(tx KVTxn) error {
		it := tx.NewIterator([]byte(idxSnapshotPrefix))
		defer it.Close()
		for ; it.Valid(); it.Next() {
			t.Fatalf("expected snapshot key %q to be removed after restore", string(it.Key()))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	results, err := dst.Search("c", []float32{1, 0, 0}, types.SearchOptions{
		TopK:            1,
		UseVectorSearch: true,
	})
	if err != nil {
		t.Fatalf("search after restore: %v", err)
	}
	if len(results) != 1 || results[0].Score < 0.99 {
		t.Fatalf("expected restored vector searchable after rebuild, got %+v", results)
	}
}

package store

import (
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

func openPersistentTestStore(t *testing.T, dir string) *BadgerStore {
	t.Helper()
	cfg := types.DefaultConfig()
	cfg.Path = dir
	cfg.SlowQueryThreshold = 0
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestMemory_BucketIndexColdWriteAndLazyHydration(t *testing.T) {
	dir := t.TempDir()

	s1 := openPersistentTestStore(t, dir)
	if _, err := s1.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m-old",
		UserID:   "u",
		Content:  "old memory",
		Vector:   []float32{1, 0, 0},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}

	s2 := openPersistentTestStore(t, dir)
	defer s2.Close()

	// First write after restart must not create a partial bucket index.
	if _, err := s2.SaveMemory(types.MemorySaveRequest{
		MemoryID: "m-new",
		UserID:   "u",
		Content:  "new memory",
		Vector:   []float32{0, 1, 0},
	}); err != nil {
		t.Fatal(err)
	}
	key := memoryIndexKey("memory:user:u:default")
	if idx := s2.idxManager.Ready(key); idx != nil {
		t.Fatalf("cold write created a partial bucket index with %d vectors", idx.Len())
	}

	resp, err := s2.SearchMemory(types.MemorySearchRequest{
		UserID:      "u",
		QueryVector: []float32{1, 0, 0},
		TopK:        5,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Results) != 1 || resp.Results[0].Memory.ID != "m-old" {
		t.Fatalf("expected old memory after lazy hydration, got %+v", resp.Results)
	}
	idx := s2.idxManager.Ready(key)
	if idx == nil || idx.Len() != 2 {
		t.Fatalf("expected hydrated index with both memories, got %v", idx)
	}
}

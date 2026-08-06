package store

import (
	"testing"
	"time"

	"github.com/dshmyz/gracedb/pkg/types"
)

// TestSearchMemory_EmptyQueryListsAll verifies that SearchMemory with an empty
// query and no query vector returns all non-expired memories in the bucket.
// This is the behavior ListDiaryEntries (and other "list" flows) depends on;
// previously SearchMemory early-returned an empty result in this case, so
// listing diary entries always returned nothing.
func TestSearchMemory_EmptyQueryListsAll(t *testing.T) {
	s := newTestStore(t)

	// Save two diary memories for the same user in the "diary" namespace.
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		UserID:    "u1",
		Namespace: "diary",
		Content:   "today I reviewed the fuzzy matching code",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		UserID:    "u1",
		Namespace: "diary",
		Content:   "tomorrow I will fix the SPARQL variable bug",
	}); err != nil {
		t.Fatal(err)
	}

	resp, err := s.SearchMemory(types.MemorySearchRequest{
		Query:     "",
		UserID:    "u1",
		Namespace: "diary",
		TopK:      10,
	})
	if err != nil {
		t.Fatalf("SearchMemory failed: %v", err)
	}
	if len(resp.Results) != 2 {
		t.Fatalf("expected 2 diary entries with empty query, got %d", len(resp.Results))
	}
}

// TestSearchMemory_EmptyQueryExcludesExpired verifies that the empty-query
// listing path does not return TTL-expired memories.
func TestSearchMemory_EmptyQueryExcludesExpired(t *testing.T) {
	s := newTestStore(t)

	if _, err := s.SaveMemory(types.MemorySaveRequest{
		UserID:    "u1",
		Namespace: "diary",
		Content:   "active memory",
	}); err != nil {
		t.Fatal(err)
	}
	// TTL = 1 second, will expire shortly after being written.
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		UserID:    "u1",
		Namespace: "diary",
		Content:   "expiring memory",
		TTLSeconds: 1,
	}); err != nil {
		t.Fatal(err)
	}

	// The expiring memory has TTL 1s; wait for it to expire.
	time.Sleep(1100 * time.Millisecond)

	resp, err := s.SearchMemory(types.MemorySearchRequest{
		Query:     "",
		UserID:    "u1",
		Namespace: "diary",
		TopK:      10,
	})
	if err != nil {
		t.Fatalf("SearchMemory failed: %v", err)
	}
	if len(resp.Results) != 1 {
		t.Fatalf("expected only the non-expired memory, got %d", len(resp.Results))
	}
	if resp.Results[0].Memory.Content != "active memory" {
		t.Errorf("expected 'active memory', got %q", resp.Results[0].Memory.Content)
	}
}

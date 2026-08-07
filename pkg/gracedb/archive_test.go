package gracedb

import (
	"testing"

	"github.com/dshmyz/gracedb/pkg/store"
	"github.com/dshmyz/gracedb/pkg/types"
)

// TestArchiveWeakMemoriesUser_ArchivesWeakLongIdle verifies the facade proxy
// archives weak, idle memories in a user bucket and returns the count, and is
// idempotent.
func TestArchiveWeakMemoriesUser_ArchivesWeakLongIdle(t *testing.T) {
	db := testDB(t, WithIndexType("flat"))

	// A strong memory (high importance) should survive archiving.
	if _, err := db.SaveMemory(types.MemorySaveRequest{
		UserID: "u1", Namespace: "diary", Content: "important reference",
		Importance: 0.9,
	}); err != nil {
		t.Fatal(err)
	}
	// A weak, forgettable memory should be archived.
	if _, err := db.SaveMemory(types.MemorySaveRequest{
		UserID: "u1", Namespace: "diary", Content: "forgotten note",
		Importance: 0.1,
	}); err != nil {
		t.Fatal(err)
	}

	// MaxIdle=0 → "any positive idle qualifies"; decision driven by strength.
	archived, err := db.ArchiveWeakMemoriesUser("u1", "diary", store.ArchiveOptions{
		StrengthThreshold: 0.5,
		MaxIdle:           0,
	})
	if err != nil {
		t.Fatalf("ArchiveWeakMemoriesUser failed: %v", err)
	}
	if archived != 1 {
		t.Errorf("expected 1 archived, got %d", archived)
	}

	// Idempotent: a second run archives nothing new.
	archived2, err := db.ArchiveWeakMemoriesUser("u1", "diary", store.ArchiveOptions{
		StrengthThreshold: 0.5,
		MaxIdle:           0,
	})
	if err != nil {
		t.Fatalf("ArchiveWeakMemoriesUser #2 failed: %v", err)
	}
	if archived2 != 0 {
		t.Errorf("expected 0 archived on second run, got %d", archived2)
	}

	// Only the strong memory remains in normal retrieval.
	resp, err := db.SearchMemory(types.MemorySearchRequest{
		UserID: "u1", Namespace: "diary", TopK: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Results) != 1 {
		t.Fatalf("expected only the strong memory after archive, got %d results", len(resp.Results))
	}
	for _, h := range resp.Results {
		if h.Memory.Archived {
			t.Errorf("memory %q should not be archived", h.Memory.ID)
		}
	}
}

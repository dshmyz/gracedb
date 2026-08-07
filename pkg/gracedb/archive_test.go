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

// TestEnumMemoryBuckets_Facade verifies the DB facade forwards bucket
// enumeration to the store: saving memories across distinct scope/user/namespace
// buckets surfaces exactly those buckets, deduplicated.
func TestEnumMemoryBuckets_Facade(t *testing.T) {
	db := testDB(t)
	defer db.Close()

	for _, req := range []types.MemorySaveRequest{
		{UserID: "u1", Namespace: "diary", Content: "a"},
		{UserID: "u1", Namespace: "diary", Content: "b"}, // same bucket as above
		{UserID: "u1", Namespace: "notes", Content: "c"},
		{Scope: types.MemoryScopeGlobal, Content: "d"},
	} {
		if _, err := db.SaveMemory(req); err != nil {
			t.Fatalf("save memory: %v", err)
		}
	}

	buckets, err := db.EnumMemoryBuckets()
	if err != nil {
		t.Fatalf("EnumMemoryBuckets: %v", err)
	}
	want := map[string]bool{
		"memory:user:u1:diary":  true,
		"memory:user:u1:notes":  true,
		"memory:global:default": true,
	}
	if len(buckets) != len(want) {
		t.Fatalf("EnumMemoryBuckets returned %d buckets %v, want %d", len(buckets), buckets, len(want))
	}
	for _, b := range buckets {
		if !want[b] {
			t.Errorf("unexpected bucket %q in %v", b, buckets)
		}
	}
}

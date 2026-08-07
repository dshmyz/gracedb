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
		UserID:     "u1",
		Namespace:  "diary",
		Content:    "expiring memory",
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

// TestTouchMemory_RecordsAccess verifies TouchMemory atomically increments
// AccessCount and refreshes LastAccessAt on a saved memory.
func TestTouchMemory_RecordsAccess(t *testing.T) {
	s := newTestStore(t)

	saved, err := s.SaveMemory(types.MemorySaveRequest{
		UserID:    "u1",
		Namespace: "diary",
		Content:   "a memory to touch",
	})
	if err != nil {
		t.Fatal(err)
	}
	bucketID := "memory:user:u1:diary"

	if err := s.TouchMemory(bucketID, saved.ID); err != nil {
		t.Fatalf("TouchMemory failed: %v", err)
	}
	if err := s.TouchMemory(bucketID, saved.ID); err != nil {
		t.Fatalf("TouchMemory #2 failed: %v", err)
	}

	// Re-list to observe the updated record.
	resp, err := s.SearchMemory(types.MemorySearchRequest{
		Query:     "",
		UserID:    "u1",
		Namespace: "diary",
		TopK:      10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Results) != 1 {
		t.Fatalf("expected 1 memory, got %d", len(resp.Results))
	}
	rec := resp.Results[0].Memory
	if rec.AccessCount != 2 {
		t.Errorf("expected AccessCount=2 after two touches, got %d", rec.AccessCount)
	}
	if rec.LastAccessAt == nil {
		t.Errorf("expected LastAccessAt to be set after touch")
	}
}

// TestArchiveWeakMemories_MarksWeakOnly verifies ArchiveWeakMemories archives
// low-strength idle memories but keeps strong ones, and is idempotent.
func TestArchiveWeakMemories_MarksWeakOnly(t *testing.T) {
	s := newTestStore(t)

	bucketID := "memory:user:u1:diary"
	// A strong, frequently-reviewed memory (created long ago but touched now).
	strong, err := s.SaveMemory(types.MemorySaveRequest{
		UserID:     "u1",
		Namespace:  "diary",
		Content:    "important pinned reference",
		Importance: 0.9,
	})
	if err != nil {
		t.Fatal(err)
	}
	// A weak idle memory.
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		UserID:     "u1",
		Namespace:  "diary",
		Content:    "forgotten note",
		Importance: 0.1,
	}); err != nil {
		t.Fatal(err)
	}

	// Touch the strong one so its strength stays high from recent review.
	if err := s.TouchMemory(bucketID, strong.ID); err != nil {
		t.Fatal(err)
	}

	// MaxIdle=0 means "any positive idle qualifies", so the decision is driven by
	// strength: the weak, unreviewed memory is archived while the strong one is
	// not. (A real long-idle test would need time control; strength here is the
	// signal under test.)
	archived, err := s.ArchiveWeakMemories(bucketID, ArchiveOptions{
		StrengthThreshold: 0.5,
		MaxIdle:           0,
	})
	if err != nil {
		t.Fatalf("ArchiveWeakMemories failed: %v", err)
	}
	if archived != 1 {
		t.Errorf("expected 1 archived, got %d", archived)
	}

	// Archived run again -> idempotent, nothing new.
	archived2, err := s.ArchiveWeakMemories(bucketID, ArchiveOptions{
		StrengthThreshold: 0.5,
		MaxIdle:           0,
	})
	if err != nil {
		t.Fatalf("ArchiveWeakMemories #2 failed: %v", err)
	}
	if archived2 != 0 {
		t.Errorf("expected 0 archived on second run (idempotent), got %d", archived2)
	}

	// Strong memory not archived.
	resp, err := s.SearchMemory(types.MemorySearchRequest{
		Query:     "",
		UserID:    "u1",
		Namespace: "diary",
		TopK:      10,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range resp.Results {
		if hit.Memory.Archived {
			t.Errorf("memory %q should not be archived", hit.Memory.ID)
		}
	}
	if len(resp.Results) != 1 {
		t.Fatalf("expected only the strong memory after archiving, got %d results", len(resp.Results))
	}
}

// TestSearchMemory_ExcludesArchivedByDefault verifies archived memories are
// hidden from search unless IncludeArchived is set.
func TestSearchMemory_ExcludesArchivedByDefault(t *testing.T) {
	s := newTestStore(t)

	bucketID := "memory:user:u2:notes"
	saved, err := s.SaveMemory(types.MemorySaveRequest{
		UserID:     "u2",
		Namespace:  "notes",
		Content:    "archivable memory",
		Importance: 0.1,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Force-archive it.
	if _, err := s.ArchiveWeakMemories(bucketID, ArchiveOptions{
		StrengthThreshold: 1.0, // everything below 1.0 ... but fresh mem is ~0.46
		MaxIdle:           0,
	}); err != nil {
		t.Fatal(err)
	}
	_ = saved

	// Default: archived hidden.
	resp, err := s.SearchMemory(types.MemorySearchRequest{
		Query:     "",
		UserID:    "u2",
		Namespace: "notes",
		TopK:      10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Results) != 0 {
		t.Fatalf("expected archived memory hidden by default, got %d results", len(resp.Results))
	}

	// IncludeArchived: archive visible again.
	resp2, err := s.SearchMemory(types.MemorySearchRequest{
		Query:           "",
		UserID:          "u2",
		Namespace:       "notes",
		TopK:            10,
		IncludeArchived: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp2.Results) != 1 {
		t.Fatalf("expected archived memory visible with IncludeArchived, got %d results", len(resp2.Results))
	}
	if !resp2.Results[0].Memory.Archived {
		t.Errorf("expected returned memory to be flagged Archived")
	}
}

// TestSearchMemory_EmptyQueryRanksStrongerFirst verifies the empty-query listing
// ranks by strength: a freshly-reviewed memory outranks a stale one.
func TestSearchMemory_EmptyQueryRanksStrongerFirst(t *testing.T) {
	s := newTestStore(t)

	bucketID := "memory:user:u3:diary"
	stale, err := s.SaveMemory(types.MemorySaveRequest{
		UserID:     "u3",
		Namespace:  "diary",
		Content:    "stale memory",
		Importance: 0.5,
	})
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := s.SaveMemory(types.MemorySaveRequest{
		UserID:     "u3",
		Namespace:  "diary",
		Content:    "fresh memory",
		Importance: 0.5,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Review the "fresh" one many times so it outranks by strength.
	for i := 0; i < 10; i++ {
		if err := s.TouchMemory(bucketID, fresh.ID); err != nil {
			t.Fatal(err)
		}
	}
	_ = stale

	resp, err := s.SearchMemory(types.MemorySearchRequest{
		Query:     "",
		UserID:    "u3",
		Namespace: "diary",
		TopK:      10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(resp.Results))
	}
	if resp.Results[0].Memory.ID != fresh.ID {
		t.Errorf("expected freshly-reviewed memory first, got %q", resp.Results[0].Memory.ID)
	}
}

// TestSearchMemory_StrengthConfigTakesEffect verifies a store configured with a
// very short decay half-life scores the same freshly-saved memory far weaker
// than a default store, proving the DB strength config flows into search scoring.
func TestSearchMemory_StrengthConfigTakesEffect(t *testing.T) {
	// Default store: 7-day half-life, a just-saved memory barely decays.
	defStore := newTestStore(t)
	defRec, err := defStore.SaveMemory(types.MemorySaveRequest{
		UserID: "u", Namespace: "ns", Content: "same memory", Importance: 0.8,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Custom store: 1ns half-life, so even a moment's idle crushes strength.
	fastStore := newTestStoreCfg(t, func(c *types.Config) {
		c.StrengthConfig = &types.StrengthConfig{DecayHalfLife: time.Nanosecond}
	})
	fastRec, err := fastStore.SaveMemory(types.MemorySaveRequest{
		UserID: "u", Namespace: "ns", Content: "same memory", Importance: 0.8,
	})
	if err != nil {
		t.Fatal(err)
	}

	defScore := searchStrengthScore(t, defStore, defRec.ID)
	fastScore := searchStrengthScore(t, fastStore, fastRec.ID)
	if fastScore >= defScore {
		t.Errorf("short half-life should reduce strength score, fast=%v default=%v",
			fastScore, defScore)
	}
}

// searchStrengthScore returns the StrengthScore assigned to id by an empty-query
// memory search.
func searchStrengthScore(t *testing.T, s *BadgerStore, id string) float64 {
	t.Helper()
	resp, err := s.SearchMemory(types.MemorySearchRequest{
		Query: "", UserID: "u", Namespace: "ns", TopK: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range resp.Results {
		if hit.Memory.ID == id {
			return hit.StrengthScore
		}
	}
	t.Fatalf("memory %s not found in search results", id)
	return 0
}

// TestEnumMemoryBuckets_ReturnsUniqueBuckets verifies that EnumMemoryBuckets
// discovers every bucket that actually holds memories (across scope/user/
// namespace), de-duplicated — the complement of ArchiveWeakMemories' explicit
// bucket list, and the capability the memoryflow auto-archiver previously could
// not reach.
func TestEnumMemoryBuckets_ReturnsUniqueBuckets(t *testing.T) {
	s := newTestStore(t)

	// Three distinct buckets: two user buckets plus one default-namespace user
	// bucket that resolves to "memory:user:u2:default".
	for _, req := range []types.MemorySaveRequest{
		{UserID: "u1", Namespace: "diary", Content: "memory in user:u1:diary"},
		{UserID: "u1", Namespace: "diary", Content: "second in the same bucket"},
		{UserID: "u1", Namespace: "notes", Content: "memory in user:u1:notes"},
		{UserID: "u2", Content: "memory in user:u2:default namespace"},
	} {
		if _, err := s.SaveMemory(req); err != nil {
			t.Fatalf("save memory: %v", err)
		}
	}

	buckets, err := s.EnumMemoryBuckets()
	if err != nil {
		t.Fatalf("EnumMemoryBuckets: %v", err)
	}
	want := map[string]bool{
		"memory:user:u1:diary":   true,
		"memory:user:u1:notes":   true,
		"memory:user:u2:default": true,
	}
	if len(buckets) != len(want) {
		t.Fatalf("EnumMemoryBuckets returned %d buckets %v, want %d %v",
			len(buckets), buckets, len(want), want)
	}
	for _, b := range buckets {
		if !want[b] {
			t.Errorf("unexpected bucket %q in %v", b, buckets)
		}
	}
}

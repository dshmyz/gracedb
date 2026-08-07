package memoryflow

import (
	"context"
	"testing"
	"time"

	"github.com/dshmyz/gracedb/pkg/types"
)

// memRec builds a MemoryRecord with the strength-relevant fields set.
func memRec(id string, importance float64, created, updated time.Time, content string) *types.MemoryRecord {
	return &types.MemoryRecord{
		ID:         id,
		Content:    content,
		Importance: importance,
		CreatedAt:  created,
		UpdatedAt:  updated,
	}
}

func TestSelectByStrength(t *testing.T) {
	now := time.Now()
	cluster := []*types.MemoryRecord{
		memRec("weak", 0.1, now, now, "w"),
		memRec("strong", 0.9, now, now, "s"),
		memRec("mid", 0.5, now, now, "m"),
	}
	got := SelectByStrength(cluster, now)
	if got.ID != "strong" {
		t.Errorf("SelectByStrength = %s, want strong", got.ID)
	}
	// Tie on importance still resolves deterministically (by id as tiebreaker).
	tie := []*types.MemoryRecord{
		memRec("z", 0.5, now, now, "z"),
		memRec("a", 0.5, now, now, "a"),
	}
	got = SelectByStrength(tie, now)
	if got.ID != "a" {
		t.Errorf("strength tiebreak = %s, want a", got.ID)
	}
}

func TestSelectByImportance(t *testing.T) {
	now := time.Now()
	cluster := []*types.MemoryRecord{
		memRec("low", 0.1, now, now, "l"),
		memRec("high", 0.8, now, now, "h"),
	}
	if got := SelectByImportance(cluster, now); got.ID != "high" {
		t.Errorf("SelectByImportance = %s, want high", got.ID)
	}
}

func TestSelectByRecency(t *testing.T) {
	now := time.Now()
	cluster := []*types.MemoryRecord{
		memRec("old", 0, now, now.Add(-2*time.Hour), "o"),
		memRec("recent", 0, now, now.Add(-time.Minute), "r"),
	}
	if got := SelectByRecency(cluster, now); got.ID != "recent" {
		t.Errorf("SelectByRecency = %s, want recent", got.ID)
	}
}

func TestSelectByOldestNewest(t *testing.T) {
	now := time.Now()
	cluster := []*types.MemoryRecord{
		memRec("yellow", 0, now.Add(-3*time.Hour), now, "y"),
		memRec("green", 0, now.Add(-1*time.Hour), now, "g"),
	}
	if got := SelectByOldest(cluster, now); got.ID != "yellow" {
		t.Errorf("SelectByOldest = %s, want yellow", got.ID)
	}
	if got := SelectByNewest(cluster, now); got.ID != "green" {
		t.Errorf("SelectByNewest = %s, want green", got.ID)
	}
}

func TestResolveMainPicker_UnknownFallsBackToStrength(t *testing.T) {
	now := time.Now()
	picker := resolveMainPicker(ConsolidateOptions{MainBy: "bogus"})
	cluster := []*types.MemoryRecord{
		memRec("a", 0.2, now, now, "a"),
		memRec("b", 0.9, now, now, "b"),
	}
	if got := picker(cluster, now); got.ID != "b" {
		t.Errorf("unknown MainBy should fall back to strength, got %s", got.ID)
	}
}

func TestResolveMainPicker_CustomUsesSelector(t *testing.T) {
	now := time.Now()
	// Custom: pick the shortest-content member.
	want := "short"
	picker := resolveMainPicker(ConsolidateOptions{
		MainBy: "custom",
		MainSelector: func(cluster []*types.MemoryRecord, _ time.Time) *types.MemoryRecord {
			var best *types.MemoryRecord
			for _, m := range cluster {
				if best == nil || len(m.Content) < len(best.Content) {
					best = m
				}
			}
			return best
		},
	})
	_ = want
	cluster := []*types.MemoryRecord{
		memRec("longword", 0, now, now, "abcdefgh"),
		memRec("short", 0, now, now, "ab"),
	}
	if got := picker(cluster, now); got.ID != "short" {
		t.Errorf("custom selector should pick shortest, got %s", got.ID)
	}
}

func TestResolveMainPicker_CustomNilSelectorFallsBack(t *testing.T) {
	now := time.Now()
	picker := resolveMainPicker(ConsolidateOptions{MainBy: "custom", MainSelector: nil})
	cluster := []*types.MemoryRecord{
		memRec("a", 0.2, now, now, "a"),
		memRec("b", 0.9, now, now, "b"),
	}
	if got := picker(cluster, now); got.ID != "b" {
		t.Errorf("custom with nil selector should fall back to strength, got %s", got.ID)
	}
}

// Integration: MainBy selects the surviving main memory in a real consolidation.
func TestConsolidateMemories_MainByImportance(t *testing.T) {
	db := newFakeDB()
	svc := New(db, nil, nil)
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "low", UserID: "u", Namespace: "ns", Content: "low content", Vector: vec1a, Importance: 0.1})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "high", UserID: "u", Namespace: "ns", Content: "high content", Vector: vec1b, Importance: 0.9})

	_, err := svc.ConsolidateMemories(context.Background(), "u", "ns", ConsolidateOptions{
		SimilarityThreshold: 0.9,
		MinClusterSize:      2,
		ReplaceOriginals:    true,
		MainBy:              "importance",
	})
	if err != nil {
		t.Fatal(err)
	}
	// high has greater importance and must be the survivor.
	if _, ok := db.records["high"]; !ok {
		t.Errorf("MainBy=importance should keep 'high', records=%v", recordIDs(db))
	}
	if _, ok := db.records["low"]; ok {
		t.Errorf("MainBy=importance should drop 'low', records=%v", recordIDs(db))
	}
}

func recordIDs(db *fakeDB) []string {
	ids := make([]string, 0, len(db.records))
	for id := range db.records {
		ids = append(ids, id)
	}
	return ids
}

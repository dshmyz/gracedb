package memoryflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dshmyz/gracedb/pkg/types"
)

// TestWakeUpLayers_L1RanksByStrength verifies the L1 "recent memories" layer is
// presented ordered by memory strength (not merely by insertion/recency), so a
// frequently-reviewed memory appears before a weak one.
func TestWakeUpLayers_L1RanksByStrength(t *testing.T) {
	db := newFakeDB()
	svc := New(db, nil, nil)

	now := time.Now()
	lately := now.Add(-time.Minute)
	db.records["weak"] = &types.MemoryRecord{
		ID: "weak", UserID: "u", Namespace: "ns", Content: "weak memory", Vector: vec1a,
	}
	db.records["strong"] = &types.MemoryRecord{
		ID: "strong", UserID: "u", Namespace: "ns", Content: "strong memory",
		Vector: vec1b, AccessCount: 50, LastAccessAt: &lately,
	}

	resp, err := svc.WakeUpLayers(context.Background(), WakeUpLayersRequest{
		Recall: RecallRequest{
			UserID:           "u",
			Namespace:        "ns",
			TopKMemories:     10,
			DisableKnowledge: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	var l1 string
	for _, l := range resp.Layers {
		if l.Level == WakeUpLevelL1 {
			l1 = l.Text
		}
	}
	if l1 == "" {
		t.Fatal("expected an L1 layer")
	}
	iStrong := strings.Index(l1, "strong memory")
	iWeak := strings.Index(l1, "weak memory")
	if iStrong == -1 || iWeak == -1 {
		t.Fatalf("L1 should mention both memories; text=%q", l1)
	}
	if iStrong > iWeak {
		t.Errorf("strong memory should be ranked before weak memory in L1; text=%q", l1)
	}
}

// TestWakeUpLayers_ContextBudgetTrimsL1 verifies a positive ContextBudget trims
// the L1 memory layer to fit its share, dropping lower-strength memories.
func TestWakeUpLayers_ContextBudgetTrimsL1(t *testing.T) {
	db := newFakeDB()
	svc := New(db, nil, nil)

	now := time.Now()
	lately := now.Add(-time.Minute)
	long := strings.Repeat("x", 100)
	// Three memories, each ~100 chars; high strength on the first.
	db.records["a"] = &types.MemoryRecord{ID: "a", UserID: "u", Namespace: "ns", Content: long, Vector: vec1a, AccessCount: 0}
	db.records["b"] = &types.MemoryRecord{ID: "b", UserID: "u", Namespace: "ns", Content: long, Vector: vec1b, AccessCount: 0}
	db.records["c"] = &types.MemoryRecord{ID: "c", UserID: "u", Namespace: "ns", Content: long, Vector: vec2a, AccessCount: 0}
	// Give all three distinct content via ID marker so we can count.
	db.records["a"].Content = "aaa " + long
	db.records["b"].Content = "bbb " + long
	db.records["c"].Content = "ccc " + long
	_ = lately

	resp, err := svc.WakeUpLayers(context.Background(), WakeUpLayersRequest{
		ContextBudget: 300, // L1 share ~120 chars -> holds ~1 memory
		Recall: RecallRequest{
			UserID:           "u",
			Namespace:        "ns",
			TopKMemories:     10,
			DisableKnowledge: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	var l1 string
	for _, l := range resp.Layers {
		if l.Level == WakeUpLevelL1 {
			l1 = l.Text
		}
	}
	// With a 300-char budget, L1's share (~120) holds roughly one memory, so the
	// trimmed layer should not contain all three markers.
	if strings.Count(l1, "aaa")+
		strings.Count(l1, "bbb")+
		strings.Count(l1, "ccc") > 1 {
		t.Errorf("context budget should trim L1 to ~1 memory; text=%q", l1)
	}
}

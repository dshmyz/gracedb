package memoryflow

import (
	"context"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

func TestConsolidateDefaults_NewStrategyFields(t *testing.T) {
	// Zero-value opts fill MergeSeparator (default " | ") and Deduplicate (true),
	// leaving the new strategy dimensions zero (meaning "use built-in defaults").
	d := consolidateDefaults(ConsolidateOptions{})
	if d.MergeSeparator != " | " {
		t.Errorf("MergeSeparator default = %q, want \" | \"", d.MergeSeparator)
	}
	if d.Deduplicate == nil || !*d.Deduplicate {
		t.Errorf("Deduplicate default = %v, want ptr(true)", d.Deduplicate)
	}
	// These must remain zero so ConsolidateMemories can detect "not set".
	if d.MainBy != "" || d.MainSelector != nil {
		t.Errorf("MainBy/MainSelector should stay zero by default (MainBy=%q, MainSelector set=%v)", d.MainBy, d.MainSelector != nil)
	}
	if d.ContentMerger != nil || d.MetadataMerger != nil {
		t.Errorf("ContentMerger/MetadataMerger should stay nil by default")
	}
	if d.Trigger.Enabled {
		t.Errorf("Trigger.Enabled should default false (no auto-trigger)")
	}
	if d.MaxClusterSize != 0 || d.Clusterer != nil {
		t.Errorf("MaxClusterSize/Clusterer should stay zero/nil by default")
	}
}

func TestConsolidateDefaults_RespectsExplicitValues(t *testing.T) {
	dedupFalse := false
	d := consolidateDefaults(ConsolidateOptions{
		MergeSeparator: "; ",
		Deduplicate:    &dedupFalse,
		MaxClusterSize: 5,
		MainBy:         "recency",
	})
	if d.MergeSeparator != "; " {
		t.Errorf("MergeSeparator = %q, want \"; \"", d.MergeSeparator)
	}
	if d.Deduplicate == nil || *d.Deduplicate {
		t.Errorf("Deduplicate should respect explicit false, got %v", d.Deduplicate)
	}
	if d.MaxClusterSize != 5 {
		t.Errorf("MaxClusterSize = %d, want 5", d.MaxClusterSize)
	}
	if d.MainBy != "recency" {
		t.Errorf("MainBy = %q, want recency", d.MainBy)
	}
}

// TestConsolidateMemories_ZeroValueEqualsDefaultBehavior guards the backward
// compatibility guarantee: a zero-value opts (no new fields) must still merge
// content with the default " | " separator and dedup.
func TestConsolidateMemories_ZeroValueBehavior(t *testing.T) {
	db := newFakeDB()
	svc := New(db, nil, nil)
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a1", UserID: "u", Namespace: "ns", Content: "like cats", Vector: vec1a})
	// Same content on both to exercise dedup.
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a2", UserID: "u", Namespace: "ns", Content: "like cats", Vector: vec1b})

	_, err := svc.ConsolidateMemories(context.Background(), "u", "ns", ConsolidateOptions{
		SimilarityThreshold: 0.9,
		MinClusterSize:      2,
		ReplaceOriginals:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Hard merge keeps exactly one survivor with the deduplicated content, but
	// with equal-strength inputs the surviving ID is unspecified (stable
	// tie-breaking arrives with the main-selection strategy). Assert on the
	// invariant, not the ID.
	if len(db.records) != 1 {
		t.Fatalf("hard merge should leave one survivor, got %d records", len(db.records))
	}
	for _, m := range db.records {
		if m.Content != "like cats" {
			t.Errorf("deduplicated content = %q, want \"like cats\"", m.Content)
		}
	}
}

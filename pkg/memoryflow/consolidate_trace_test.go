package memoryflow

import (
	"context"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

// TestConsolidationTrace_FromRoot lists all sub-memories a root memory absorbed.
func TestConsolidationTrace_FromRoot(t *testing.T) {
	db := newFakeDB()
	svc := New(db, nil, nil)

	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a1", UserID: "u", Namespace: "ns", Content: "like cats", Vector: vec1a, Importance: 0.6})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a2", UserID: "u", Namespace: "ns", Content: "love cats", Vector: vec1b, Importance: 0.4})

	if _, err := svc.ConsolidateMemories(context.Background(), "u", "ns", ConsolidateOptions{
		SimilarityThreshold: 0.9,
		MinClusterSize:      2,
	}); err != nil {
		t.Fatal(err)
	}

	res, err := svc.ConsolidationTrace(context.Background(), "a1")
	if err != nil {
		t.Fatal(err)
	}
	if res == nil || res.Root == nil || res.Root.ID != "a1" {
		t.Fatalf("expected root a1, got %+v", res.Root)
	}
	if !traceHasMember(res, "a2") || traceHasMember(res, "a1-elsewhere") {
		t.Errorf("root a1 trace should contain member a2 only; got members %v", traceIDs(res))
	}
}

// TestConsolidationTrace_FromMember back-finds the root from a sub-memory.
func TestConsolidationTrace_FromMember(t *testing.T) {
	db := newFakeDB()
	svc := New(db, nil, nil)

	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a1", UserID: "u", Namespace: "ns", Content: "like cats", Vector: vec1a, Importance: 0.6})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a2", UserID: "u", Namespace: "ns", Content: "love cats", Vector: vec1b, Importance: 0.4})

	if _, err := svc.ConsolidateMemories(context.Background(), "u", "ns", ConsolidateOptions{
		SimilarityThreshold: 0.9,
		MinClusterSize:      2,
	}); err != nil {
		t.Fatal(err)
	}

	// Query from the sub-memory: it should still resolve to the root a1 and the
	// full member set.
	res, err := svc.ConsolidationTrace(context.Background(), "a2")
	if err != nil {
		t.Fatal(err)
	}
	if res == nil || res.Root == nil || res.Root.ID != "a1" {
		t.Fatalf("expected root a1 from member query, got %+v", res.Root)
	}
	if !traceHasMember(res, "a2") {
		t.Errorf("root a1 trace should contain member a2; got members %v", traceIDs(res))
	}
}

// TestConsolidationTrace_TransitiveClosure follows multi-level merges to the
// ultimate root and collects all absorbed members.
func TestConsolidationTrace_TransitiveClosure(t *testing.T) {
	db := newFakeDB()
	svc := New(db, nil, nil)

	// Level 1: a1 absorbs a2 (same vector family).
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a1", UserID: "u", Namespace: "ns", Content: "like cats", Vector: vec1a, Importance: 0.5})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a2", UserID: "u", Namespace: "ns", Content: "love cats", Vector: vec1b, Importance: 0.4})
	if _, err := svc.ConsolidateMemories(context.Background(), "u", "ns", ConsolidateOptions{
		SimilarityThreshold: 0.9,
		MinClusterSize:      2,
	}); err != nil {
		t.Fatal(err)
	}
	// a1 becomes the level-1 main (higher strength) and records a2.
	if !hasMergedFrom(db.records["a1"].Metadata, "a2") {
		t.Fatalf("expected a1 to record merged_from=[a2]")
	}

	// Level 2: c1 (stronger, same family) absorbs the already-merged a1.
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "c1", UserID: "u", Namespace: "ns", Content: "user likes felines", Vector: vec1a, Importance: 0.99})
	if _, err := svc.ConsolidateMemories(context.Background(), "u", "ns", ConsolidateOptions{
		SimilarityThreshold: 0.9,
		MinClusterSize:      2,
	}); err != nil {
		t.Fatal(err)
	}
	if !hasMergedFrom(db.records["c1"].Metadata, "a1") {
		t.Fatalf("expected c1 to record merged_from=[a1]")
	}

	// Query from the deepest member a2: must climb to the ultimate root c1 and
	// gather every absorbed member across both levels.
	res, err := svc.ConsolidationTrace(context.Background(), "a2")
	if err != nil {
		t.Fatal(err)
	}
	if res == nil || res.Root == nil || res.Root.ID != "c1" {
		t.Fatalf("expected ultimate root c1, got %+v", res.Root)
	}
	for _, want := range []string{"a1", "a2"} {
		if !traceHasMember(res, want) {
			t.Errorf("expected member %s in trace; got %v", want, traceIDs(res))
		}
	}
	if len(res.Members) != 2 {
		t.Errorf("expected exactly 2 members [a1 a2], got %d", len(res.Members))
	}
}

// traceHasMember reports whether id appears in a trace's member set.
func traceHasMember(res *ConsolidationTraceResult, id string) bool {
	for _, m := range res.Members {
		if m.ID == id {
			return true
		}
	}
	return false
}

// traceIDs returns the sorted IDs of a trace's members (Root excluded).
func traceIDs(res *ConsolidationTraceResult) []string {
	var ids []string
	for _, m := range res.Members {
		ids = append(ids, m.ID)
	}
	return ids
}

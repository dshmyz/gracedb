package memoryflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

// fakeDB is a minimal in-memory DBInterface implementation for testing
// consolidation logic without a real Badger store.
type fakeDB struct {
	records map[string]*types.MemoryRecord
}

func newFakeDB() *fakeDB {
	return &fakeDB{records: map[string]*types.MemoryRecord{}}
}

func (f *fakeDB) SaveMemory(req types.MemorySaveRequest) (*types.MemoryRecord, error) {
	id := req.MemoryID
	if id == "" {
		id = fmt.Sprintf("m%d", len(f.records)+1)
	}
	rec := &types.MemoryRecord{
		ID:         id,
		UserID:     req.UserID,
		Namespace:  req.Namespace,
		Content:    req.Content,
		Vector:     req.Vector,
		Metadata:   req.Metadata,
		Importance: req.Importance,
	}
	f.records[id] = rec
	return rec, nil
}

func (f *fakeDB) GetMemory(id string) (*types.MemoryRecord, error) {
	if rec, ok := f.records[id]; ok {
		return rec, nil
	}
	return nil, types.ErrNotFound
}

func (f *fakeDB) UpdateMemory(req types.MemoryUpdateRequest) (*types.MemoryRecord, error) {
	rec, ok := f.records[req.MemoryID]
	if !ok {
		return nil, types.ErrNotFound
	}
	if req.Content != nil {
		rec.Content = *req.Content
	}
	if len(req.Vector) > 0 {
		rec.Vector = req.Vector
	}
	if req.Importance != nil {
		rec.Importance = *req.Importance
	}
	if req.Metadata != nil {
		if rec.Metadata == nil {
			rec.Metadata = make(map[string]any)
		}
		for k, v := range req.Metadata {
			rec.Metadata[k] = v
		}
	}
	return rec, nil
}

func (f *fakeDB) DeleteMemory(id string) error {
	delete(f.records, id)
	return nil
}

func (f *fakeDB) SearchMemory(req types.MemorySearchRequest) (*types.MemorySearchResponse, error) {
	var hits []types.MemorySearchHit
	for _, r := range f.records {
		if r.UserID == req.UserID && r.Namespace == req.Namespace {
			hits = append(hits, types.MemorySearchHit{Memory: *r})
		}
	}
	return &types.MemorySearchResponse{Results: hits}, nil
}

// Unused DBInterface methods are stubs.
func (f *fakeDB) SaveKnowledge(string, string, string, string, types.KnowledgeSaveRequest) (*types.KnowledgeRecord, error) {
	return nil, fmt.Errorf("not implemented")
}
func (f *fakeDB) GetKnowledge(string, string) (*types.KnowledgeRecord, error) {
	return nil, fmt.Errorf("not implemented")
}
func (f *fakeDB) SearchKnowledge(string, string, int) (*types.KnowledgeSearchResponse, error) {
	return nil, fmt.Errorf("not implemented")
}
func (f *fakeDB) DeleteKnowledge(string, string) error { return fmt.Errorf("not implemented") }

// vec1 and vec2 are two distinct vector families; each has its own group of
// near-identical members (cos ~= 1 within a group, low across groups).
var (
	vec1a = []float32{1, 0, 0, 0}
	vec1b = []float32{0.999, 0.01, 0, 0}
	vec2a = []float32{0, 1, 0, 0}
	vec2b = []float32{0, 0.999, 0.01, 0}
)

func TestConsolidateMemories_ClustersBySimilarity(t *testing.T) {
	db := newFakeDB()
	svc := New(db, nil, nil)

	// Two similar memories form one cluster; an orthogonal third stays separate.
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a1", UserID: "u", Namespace: "ns", Content: "like cats", Vector: vec1a})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a2", UserID: "u", Namespace: "ns", Content: "I love cats", Vector: vec1b})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "b1", UserID: "u", Namespace: "ns", Content: "hate dogs", Vector: vec2a})

	res, err := svc.ConsolidateMemories(context.Background(), "u", "ns", ConsolidateOptions{
		SimilarityThreshold: 0.9,
		MinClusterSize:      2,
	})
	if err != nil {
		t.Fatal(err)
	}
	// One cluster (a1+a2 merged) formed; b1 has no neighbor above threshold.
	if res.Clusters != 1 {
		t.Errorf("expected 1 cluster, got %d", res.Clusters)
	}
	if res.Merged != 1 {
		t.Errorf("expected 1 merged sub-memory, got %d", res.Merged)
	}
}

func TestConsolidateMemories_SoftKeepsSubmemories(t *testing.T) {
	db := newFakeDB()
	svc := New(db, nil, nil)

	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a1", UserID: "u", Namespace: "ns", Content: "like cats", Vector: vec1a})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a2", UserID: "u", Namespace: "ns", Content: "I love cats", Vector: vec1b})

	_, err := svc.ConsolidateMemories(context.Background(), "u", "ns", ConsolidateOptions{
		SimilarityThreshold: 0.9,
		MinClusterSize:      2,
		ReplaceOriginals:    false,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Soft merge: both originals remain; the sub-memory is linked to the main one.
	if len(db.records) != 2 {
		t.Fatalf("soft merge should keep both memories, got %d records", len(db.records))
	}
	sub := db.records["a2"]
	if sub.Metadata["merged_into"] != "a1" {
		t.Errorf("sub-memory a2 should be flagged merged_into=a1, got %v", sub.Metadata["merged_into"])
	}
}

func TestConsolidateMemories_HardReplacesOriginals(t *testing.T) {
	db := newFakeDB()
	svc := New(db, nil, nil)

	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a1", UserID: "u", Namespace: "ns", Content: "like cats", Vector: vec1a, Importance: 0.5})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a2", UserID: "u", Namespace: "ns", Content: "I love cats", Vector: vec1b, Importance: 0.4})

	_, err := svc.ConsolidateMemories(context.Background(), "u", "ns", ConsolidateOptions{
		SimilarityThreshold: 0.9,
		MinClusterSize:      2,
		ReplaceOriginals:    true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Hard merge: only the main memory remains, with consolidated content.
	if len(db.records) != 1 {
		t.Fatalf("hard merge should leave one memory, got %d records", len(db.records))
	}
	if _, ok := db.records["a1"]; !ok {
		t.Errorf("main memory a1 should remain")
	}
	if _, ok := db.records["a2"]; ok {
		t.Errorf("sub-memory a2 should be removed in hard merge")
	}
}

func TestConsolidateMemories_RespectsMinClusterSize(t *testing.T) {
	db := newFakeDB()
	svc := New(db, nil, nil)

	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a1", UserID: "u", Namespace: "ns", Content: "like cats", Vector: vec1a})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a2", UserID: "u", Namespace: "ns", Content: "I love cats", Vector: vec1b})

	res, err := svc.ConsolidateMemories(context.Background(), "u", "ns", ConsolidateOptions{
		SimilarityThreshold: 0.9,
		MinClusterSize:      3, // no cluster reaches size 3
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Clusters != 0 {
		t.Errorf("expected 0 clusters when below MinClusterSize, got %d", res.Clusters)
	}
}

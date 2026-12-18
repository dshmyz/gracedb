package store

import (
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

func TestIVFIndexAutoTrainsOnLoadAndSearch(t *testing.T) {
	dataset := newEvalDataset(evalDataSeed, evalN, evalDim)
	queries := newEvalQueries(evalQuerySeed, evalQueries, evalDim)
	vectors := make([][]float32, len(dataset))
	for i, d := range dataset {
		vectors[i] = d.Vector
	}

	s := newEvalStore(t, evalIndexCase{name: "ivf", indexType: "ivf", exact: false})
	embIDs, _ := seedEvalCollection(t, s, "eval", dataset, nil, nil, nil, nil)
	// LoadIndex must train IVF automatically; do not call Train manually here.
	if err := s.LoadIndex("eval"); err != nil {
		t.Fatalf("load index: %v", err)
	}

	var totalRecall float64
	for qi, q := range queries {
		results, err := s.Search("eval", q, types.SearchOptions{
			TopK:            evalTopK,
			UseVectorSearch: true,
		})
		if err != nil {
			t.Fatalf("query=%d: search: %v", qi, err)
		}
		if len(results) == 0 {
			t.Fatalf("query=%d: expected results from auto-trained IVF index, got none", qi)
		}
		truthIDs, _ := bruteForceTopKScores(vectors, embIDs, q, evalTopK)
		totalRecall += recallAtK(evalResultIDs(results), truthIDs, evalTopK)
	}
	mean := totalRecall / float64(len(queries))
	t.Logf("auto-trained ivf mean recall@%d=%.4f", evalTopK, mean)
	if mean < evalIVFMinRecall {
		t.Fatalf("auto-trained IVF mean recall %.4f below floor %.2f", mean, evalIVFMinRecall)
	}

	// Snapshot saved after auto-training must restore and search without retraining.
	if err := s.SaveIndex("eval"); err != nil {
		t.Fatalf("save index: %v", err)
	}
	coll, err := s.GetCollection("eval")
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	delete(s.indexes, coll.ID)
	s.mu.Unlock()
	results, err := s.Search("eval", queries[0], types.SearchOptions{
		TopK:            evalTopK,
		UseVectorSearch: true,
	})
	if err != nil {
		t.Fatalf("search after snapshot reload: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("expected results from snapshot-restored IVF index")
	}
}

func TestIVFRebuildVectorIndexAutoTrains(t *testing.T) {
	dataset := newEvalDataset(evalDataSeed, evalN, evalDim)
	queries := newEvalQueries(evalQuerySeed, 1, evalDim)
	s := newEvalStore(t, evalIndexCase{name: "ivf", indexType: "ivf", exact: false})
	seedEvalCollection(t, s, "eval", dataset, nil, nil, nil, nil)
	if err := s.RebuildVectorIndex("eval"); err != nil {
		t.Fatalf("rebuild vector index: %v", err)
	}
	results, err := s.Search("eval", queries[0], types.SearchOptions{
		TopK:            evalTopK,
		UseVectorSearch: true,
	})
	if err != nil {
		t.Fatalf("search after rebuild: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("expected results from auto-trained rebuilt IVF index")
	}
}

func TestIVFSmallCollectionFallsBackToExactScan(t *testing.T) {
	s := newEvalStore(t, evalIndexCase{name: "ivf", indexType: "ivf", exact: false})
	dataset := newEvalDataset(99, 5, 4) // below nclusters=10
	embIDs, _ := seedEvalCollection(t, s, "eval", dataset, nil, nil, nil, nil)
	if err := s.LoadIndex("eval"); err != nil {
		t.Fatalf("load index: %v", err)
	}
	results, err := s.Search("eval", dataset[0].Vector, types.SearchOptions{
		TopK:            3,
		Threshold:       -1, // include negative cosine scores so all 3 slots fill
		UseVectorSearch: true,
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 results, got %d", len(results))
	}
	if results[0].ID != embIDs[0] {
		t.Fatalf("expected nearest self %s, got %s", embIDs[0], results[0].ID)
	}
}

func TestIVFInMultiIndexAutoTrains(t *testing.T) {
	dataset := newEvalDataset(evalDataSeed, evalN, evalDim)
	queries := newEvalQueries(evalQuerySeed, 3, evalDim)
	s := newEvalStore(t, evalIndexCase{
		name:       "multi_ivf_flat",
		indexTypes: []string{"ivf", "flat"},
	})
	seedEvalCollection(t, s, "eval", dataset, nil, nil, nil, nil)
	if err := s.LoadIndex("eval"); err != nil {
		t.Fatalf("load index: %v", err)
	}
	for qi, q := range queries {
		results, err := s.Search("eval", q, types.SearchOptions{
			TopK:            evalTopK,
			UseVectorSearch: true,
		})
		if err != nil {
			t.Fatalf("query=%d: search: %v", qi, err)
		}
		if len(results) == 0 {
			t.Fatalf("query=%d: expected results from multi index with auto-trained IVF", qi)
		}
	}
}

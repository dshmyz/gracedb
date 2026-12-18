package store

import (
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

func TestVectorSearch_IndexRespectsThreshold(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	ids, err := s.UpsertBatch("c", [][]float32{{1, 0, 0}, {0, 1, 0}},
		[]string{"match", "orthogonal"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the in-memory index branch (not the flat-scan fallback).
	if err := s.LoadIndex("c"); err != nil {
		t.Fatal(err)
	}

	results, err := s.Search("c", []float32{1, 0, 0}, types.SearchOptions{
		TopK:            2,
		Threshold:       0.9,
		UseVectorSearch: true,
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected threshold to drop low-score results, got %d: %+v", len(results), results)
	}
	if results[0].ID != ids[0] {
		t.Fatalf("expected match %s, got %s", ids[0], results[0].ID)
	}
}

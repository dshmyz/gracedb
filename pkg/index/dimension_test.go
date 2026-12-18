package index

import "testing"

func TestHNSWInsert_DimensionMoreDoesNotPanic(t *testing.T) {
	idx := NewHNSW(16, 64, 50)
	idx.Insert([]float32{1, 0, 0}, "old")

	// Must not panic when the new vector has a larger dimension.
	idx.Insert([]float32{1, 0, 0, 0, 0}, "new")

	if idx.Len() != 2 {
		t.Fatalf("expected 2 vectors, got %d", idx.Len())
	}
	if _, err := idx.Search([]float32{1, 0, 0, 0, 0}, 1); err != nil {
		t.Fatalf("search: %v", err)
	}
}

func TestHNSWInsert_DimensionLessDoesNotPanic(t *testing.T) {
	idx := NewHNSW(16, 64, 50)
	idx.Insert([]float32{1, 0, 0, 0, 0}, "old")

	idx.Insert([]float32{1, 0, 0}, "new")

	if idx.Len() != 2 {
		t.Fatalf("expected 2 vectors, got %d", idx.Len())
	}
}

func TestLSHIndex_AutoBuildsOnFirstInsert(t *testing.T) {
	idx := NewLSHIndex(8, 4)
	// No explicit Build call: Insert must initialize hyperplanes from the
	// first vector's dimension instead of panicking on nil hyperplanes.
	idx.Insert([]float32{1, 0, 0}, "a")

	results, err := idx.Search([]float32{1, 0, 0}, 1)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(results) != 1 || results[0].ID != "a" {
		t.Fatalf("expected vector a, got %+v", results)
	}
}

func TestLSHIndex_DimensionChangeDoesNotPanic(t *testing.T) {
	idx := NewLSHIndex(8, 4)
	idx.Build(3)
	idx.Insert([]float32{1, 0, 0}, "a")

	// Must not panic when dimensions differ, in either direction.
	idx.Insert([]float32{1, 0, 0, 0, 0}, "b")
	if idx.Len() != 2 {
		t.Fatalf("expected 2 vectors, got %d", idx.Len())
	}
	if _, err := idx.Search([]float32{1, 0, 0}, 2); err != nil {
		t.Fatalf("search old dim: %v", err)
	}
	if _, err := idx.Search([]float32{1, 0, 0, 0, 0}, 2); err != nil {
		t.Fatalf("search new dim: %v", err)
	}
}

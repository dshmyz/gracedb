package index

import "testing"

func TestIVFIndex_MarshalRoundTrip(t *testing.T) {
	idx := NewIVFIndex(2, 1)
	vectors := [][]float32{
		{1, 0, 0},
		{0.9, 0.1, 0},
		{0, 1, 0},
		{0, 0.9, 0.1},
	}
	ids := []string{"a", "b", "c", "d"}
	for i, v := range vectors {
		idx.Insert(v, ids[i])
	}
	if err := idx.Train(); err != nil {
		t.Fatal(err)
	}

	data, err := idx.Marshal()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	restored := NewIVFIndex(2, 1)
	if err := restored.Unmarshal(data); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if restored.Len() != idx.Len() {
		t.Fatalf("expected %d vectors after load, got %d", idx.Len(), restored.Len())
	}
	results, err := restored.Search([]float32{1, 0, 0}, 2)
	if err != nil {
		t.Fatalf("search after load: %v", err)
	}
	if len(results) == 0 || results[0].ID != "a" {
		t.Fatalf("expected vector a first, got %+v", results)
	}
}

func TestLSHIndex_MarshalRoundTrip(t *testing.T) {
	idx := NewLSHIndex(8, 2)
	idx.Build(4)
	vectors := [][]float32{
		{1, 0, 0, 0},
		{0, 1, 0, 0},
		{0, 0, 1, 0},
	}
	ids := []string{"a", "b", "c"}
	for i, v := range vectors {
		idx.Insert(v, ids[i])
	}

	data, err := idx.Marshal()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	restored := NewLSHIndex(8, 2)
	if err := restored.Unmarshal(data); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if restored.Len() != len(vectors) {
		t.Fatalf("expected %d vectors after load, got %d", len(vectors), restored.Len())
	}
	results, err := restored.Search([]float32{1, 0, 0, 0}, 1)
	if err != nil {
		t.Fatalf("search after load: %v", err)
	}
	if len(results) != 1 || results[0].ID != "a" {
		t.Fatalf("expected vector a, got %+v", results)
	}
}

func TestLSHIndex_BuildRebuildsBuckets(t *testing.T) {
	idx := NewLSHIndex(8, 2)
	idx.Build(4)
	vectors := [][]float32{
		{1, 0, 0, 0},
		{0, 1, 0, 0},
		{0, 0, 1, 0},
		{0, 0, 0, 1},
		{1, 1, 0, 0},
	}
	ids := []string{"a", "b", "c", "d", "e"}
	for i, v := range vectors {
		idx.Insert(v, ids[i])
	}

	// Re-build after data exists: bucket membership must follow the new
	// hyperplanes instead of pointing at stale buckets.
	idx.Build(4)
	for i, v := range vectors {
		h := idx.hash(v, 0)
		found := false
		for _, id := range idx.buckets["t0"][h] {
			if id == ids[i] {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("vector %s missing from its current t0 bucket after rebuild", ids[i])
		}
	}
}

func TestMultiIndex_MarshalRoundTrip(t *testing.T) {
	idx := NewMultiIndex([]Index{NewHNSW(16, 64, 50), NewFlat()}, nil)
	vectors := [][]float32{
		{1, 0, 0},
		{0, 1, 0},
		{0, 0, 1},
	}
	ids := []string{"a", "b", "c"}
	for i, v := range vectors {
		idx.Insert(v, ids[i])
	}

	data, err := idx.Marshal()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	restored := NewMultiIndex([]Index{NewHNSW(16, 64, 50), NewFlat()}, nil)
	if err := restored.Unmarshal(data); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if restored.Len() != len(vectors) {
		t.Fatalf("expected %d vectors after load, got %d", len(vectors), restored.Len())
	}
	results, err := restored.Search([]float32{1, 0, 0}, 1)
	if err != nil {
		t.Fatalf("search after load: %v", err)
	}
	if len(results) == 0 || results[0].ID != "a" {
		t.Fatalf("expected vector a, got %+v", results)
	}
}

func TestMultiIndex_UnmarshalRejectsMismatchedIndexCount(t *testing.T) {
	idx := NewMultiIndex([]Index{NewHNSW(16, 64, 50), NewFlat()}, nil)
	idx.Insert([]float32{1, 0, 0}, "a")
	data, err := idx.Marshal()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	restored := NewMultiIndex([]Index{NewHNSW(16, 64, 50)}, nil)
	if err := restored.Unmarshal(data); err == nil {
		t.Fatal("expected error when snapshot index count differs from configuration")
	}
}

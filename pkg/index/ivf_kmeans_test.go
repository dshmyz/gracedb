package index

import (
	"math"
	"testing"
)

// TestIVFTrainConvergesToClusterMeans verifies that Train runs Lloyd iterations
// so centroids become cluster means rather than raw sampled vectors.
func TestIVFTrainConvergesToClusterMeans(t *testing.T) {
	vectors := [][]float32{
		{0.0, 0.0}, {0.2, 0.0}, {0.0, 0.2}, {0.2, 0.2},
		{10.0, 10.0}, {9.8, 10.0}, {10.0, 9.8}, {9.8, 9.8},
	}
	ids := []string{"a0", "a1", "a2", "a3", "b0", "b1", "b2", "b3"}
	meanA := []float32{0.1, 0.1}
	meanB := []float32{9.9, 9.9}

	check := func(order []int) {
		t.Helper()
		ivf := NewIVFIndex(2, 1)
		orderedVectors := make([][]float32, len(order))
		orderedIDs := make([]string, len(order))
		for i, idx := range order {
			orderedVectors[i] = vectors[idx]
			orderedIDs[i] = ids[idx]
		}
		ivf.InsertBatch(orderedVectors, orderedIDs)
		if err := ivf.Train(); err != nil {
			t.Fatalf("train: %v", err)
		}
		c0, c1 := ivf.centroids[0], ivf.centroids[1]
		if c0[0] > c1[0] {
			c0, c1 = c1, c0
		}
		for d := 0; d < 2; d++ {
			if math.Abs(float64(c0[d]-meanA[d])) > 0.01 {
				t.Fatalf("centroid 0 %v not converged to mean %v", c0, meanA)
			}
			if math.Abs(float64(c1[d]-meanB[d])) > 0.01 {
				t.Fatalf("centroid 1 %v not converged to mean %v", c1, meanB)
			}
		}
	}

	check([]int{0, 1, 2, 3, 4, 5, 6, 7})
	check([]int{7, 6, 5, 4, 3, 2, 1, 0})
}

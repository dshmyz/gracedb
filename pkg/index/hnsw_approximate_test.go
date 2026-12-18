package index

import (
	"math"
	"math/rand"
	"sort"
	"testing"
)

func unitVec(rng *rand.Rand, dim int) []float32 {
	for {
		v := make([]float32, dim)
		var norm float64
		for i := range v {
			v[i] = float32(rng.Float64()*2 - 1)
			norm += float64(v[i]) * float64(v[i])
		}
		if norm == 0 {
			continue
		}
		inv := float32(1 / math.Sqrt(norm))
		for i := range v {
			v[i] *= inv
		}
		return v
	}
}

// TestHNSWSearchAboveExactThresholdRecall guards the approximate search path
// (len(vectors) >= hnswExactScanThreshold) against returning only the entry
// node instead of exploring the graph.
func TestHNSWSearchAboveExactThresholdRecall(t *testing.T) {
	const n, dim, nq, topK = 200, 16, 30, 10
	dataRng := rand.New(rand.NewSource(42))
	vectors := make([][]float32, n)
	ids := make([]string, n)
	for i := 0; i < n; i++ {
		vectors[i] = unitVec(dataRng, dim)
		ids[i] = "v" + itoaTest(i)
	}
	h := NewHNSW(16, 64, 50)
	h.InsertBatch(vectors, ids)

	queryRng := rand.New(rand.NewSource(1337))
	var recallSum float64
	for qi := 0; qi < nq; qi++ {
		q := unitVec(queryRng, dim)
		got, err := h.Search(q, topK)
		if err != nil {
			t.Fatalf("search: %v", err)
		}
		if len(got) != topK {
			t.Fatalf("query %d: expected %d results, got %d", qi, topK, len(got))
		}
		type pair struct {
			id    string
			score float32
		}
		truth := make([]pair, n)
		for i, v := range vectors {
			truth[i] = pair{ids[i], cosineSimilarity(q, v)}
		}
		sort.Slice(truth, func(i, j int) bool {
			if truth[i].score != truth[j].score {
				return truth[i].score > truth[j].score
			}
			return truth[i].id < truth[j].id
		})
		want := make(map[string]bool, topK)
		for i := 0; i < topK; i++ {
			want[truth[i].id] = true
		}
		hits := 0
		for _, r := range got {
			if want[r.ID] {
				hits++
			}
		}
		recallSum += float64(hits) / float64(topK)
	}
	mean := recallSum / float64(nq)
	t.Logf("HNSW mean recall@%d = %.4f", topK, mean)
	if mean < 0.9 {
		t.Fatalf("HNSW approximate search recall too low: %.4f (expected >= 0.9)", mean)
	}
}

func itoaTest(i int) string {
	if i == 0 {
		return "0"
	}
	var buf [20]byte
	pos := len(buf)
	for i > 0 {
		pos--
		buf[pos] = byte('0' + i%10)
		i /= 10
	}
	return string(buf[pos:])
}

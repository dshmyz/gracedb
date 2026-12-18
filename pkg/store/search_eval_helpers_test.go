package store

import (
	"math"
	"math/rand"
	"sort"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

// Deterministic parameters for the search evaluation harness. Keeping them
// fixed (and the seeds constant) makes recall numbers reproducible across runs;
// evalN (200) is deliberately above HNSW's 64-vector exact-scan threshold so
// the approximate path is exercised.
const (
	evalDataSeed  = 42
	evalQuerySeed = 1337
	evalN         = 200
	evalDim       = 16
	evalQueries   = 30
	evalTopK      = 10
	evalScoreTol  = 1e-5
)

type evalVector struct {
	LogicalID string
	Vector    []float32
}

func normalizeEvalVector(v []float32) []float32 {
	var norm float64
	for _, x := range v {
		norm += float64(x) * float64(x)
	}
	if norm == 0 {
		return nil
	}
	inv := float32(1 / math.Sqrt(norm))
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = x * inv
	}
	return out
}

// newEvalDataset generates n deterministic unit vectors with stable logical IDs.
func newEvalDataset(seed int64, n, dim int) []evalVector {
	rng := rand.New(rand.NewSource(seed))
	out := make([]evalVector, 0, n)
	for i := 0; i < n; i++ {
		var vec []float32
		for {
			raw := make([]float32, dim)
			for j := range raw {
				raw[j] = float32(rng.Float64()*2 - 1)
			}
			vec = normalizeEvalVector(raw)
			if vec != nil {
				break
			}
		}
		out = append(out, evalVector{
			LogicalID: "eval-" + padEvalIndex(i),
			Vector:    vec,
		})
	}
	return out
}

func padEvalIndex(i int) string {
	digits := []byte(fmtInt(i))
	for len(digits) < 4 {
		digits = append([]byte{'0'}, digits...)
	}
	return string(digits)
}

func fmtInt(i int) string {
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

// newEvalQueries generates count deterministic unit query vectors.
func newEvalQueries(seed int64, count, dim int) [][]float32 {
	rng := rand.New(rand.NewSource(seed))
	out := make([][]float32, 0, count)
	for i := 0; i < count; i++ {
		var vec []float32
		for {
			raw := make([]float32, dim)
			for j := range raw {
				raw[j] = float32(rng.Float64()*2 - 1)
			}
			vec = normalizeEvalVector(raw)
			if vec != nil {
				break
			}
		}
		out = append(out, vec)
	}
	return out
}

// bruteForceTopKScores scores every vector with the production cosine function
// and returns IDs and scores sorted by descending score, breaking ties by
// ascending ID for determinism.
func bruteForceTopKScores(vectors [][]float32, embIDs []string, query []float32, k int) ([]string, []float32) {
	type scored struct {
		id    string
		score float32
	}
	all := make([]scored, len(vectors))
	for i, v := range vectors {
		all[i] = scored{id: embIDs[i], score: CosineSimilarity(query, v)}
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].score != all[j].score {
			return all[i].score > all[j].score
		}
		return all[i].id < all[j].id
	})
	if k > 0 && len(all) > k {
		all = all[:k]
	}
	ids := make([]string, len(all))
	scores := make([]float32, len(all))
	for i, s := range all {
		ids[i] = s.id
		scores[i] = s.score
	}
	return ids, scores
}

func recallAtK(gotIDs, truthIDs []string, k int) float64 {
	denom := k
	if len(truthIDs) < denom {
		denom = len(truthIDs)
	}
	if denom == 0 {
		return 1
	}
	set := make(map[string]struct{}, len(truthIDs))
	for _, id := range truthIDs {
		set[id] = struct{}{}
	}
	hits := 0
	for _, id := range gotIDs {
		if _, ok := set[id]; ok {
			hits++
		}
	}
	return float64(hits) / float64(denom)
}

// ndcgAtK computes NDCG@k for ranked IDs using graded relevance values.
// Documents absent from relevance have relevance 0.
func ndcgAtK(gotIDs []string, relevance map[string]float64, k int) float64 {
	dcg := 0.0
	n := len(gotIDs)
	if k > 0 && n > k {
		n = k
	}
	for i := 0; i < n; i++ {
		rel := relevance[gotIDs[i]]
		if rel > 0 {
			dcg += (math.Pow(2, rel) - 1) / math.Log2(float64(i+2))
		}
	}
	ideal := make([]float64, 0, len(relevance))
	for _, rel := range relevance {
		if rel > 0 {
			ideal = append(ideal, rel)
		}
	}
	sort.Sort(sort.Reverse(sort.Float64Slice(ideal)))
	idcg := 0.0
	if k > 0 && len(ideal) > k {
		ideal = ideal[:k]
	}
	for i, rel := range ideal {
		idcg += (math.Pow(2, rel) - 1) / math.Log2(float64(i+2))
	}
	if idcg == 0 {
		return 1
	}
	return dcg / idcg
}

func evalResultIDs(results []types.ScoredEmbedding) []string {
	ids := make([]string, len(results))
	for i, r := range results {
		ids[i] = r.ID
	}
	return ids
}

// assertTopKEqual checks ID order and scores within evalScoreTol, reporting
// diagnostics with index type and query index on failure.
func assertTopKEqual(t *testing.T, got []types.ScoredEmbedding, wantIDs []string, wantScores []float32, indexType string, queryIdx int) {
	t.Helper()
	gotIDs := evalResultIDs(got)
	if len(gotIDs) != len(wantIDs) {
		t.Fatalf("index=%s query=%d: expected %d results, got %d\nwant IDs: %v\ngot IDs:  %v",
			indexType, queryIdx, len(wantIDs), len(gotIDs), wantIDs, gotIDs)
	}
	for i := range wantIDs {
		if gotIDs[i] != wantIDs[i] {
			t.Fatalf("index=%s query=%d: top-%d mismatch at position %d\nwant IDs: %v\ngot IDs:  %v",
				indexType, queryIdx, evalTopK, i, wantIDs, gotIDs)
		}
		diff := got[i].Score - wantScores[i]
		if diff < 0 {
			diff = -diff
		}
		if diff > evalScoreTol {
			t.Fatalf("index=%s query=%d: score mismatch at position %d (id=%s): want %v, got %v (diff %v > %v)",
				indexType, queryIdx, i, wantIDs[i], wantScores[i], got[i].Score, diff, evalScoreTol)
		}
	}
}

// seedEvalCollection creates a collection and inserts the dataset using the
// dataset's logical IDs as deterministic embedding IDs (via the same
// writeEmbeddingTxn path the public writes use). Deterministic IDs keep index
// construction reproducible for seeded RNGs that depend on ID order (e.g. IVF).
func seedEvalCollection(t *testing.T, s *BadgerStore, name string, dataset []evalVector, contents []string, docIDs []string, metadata []map[string]string, acl [][]string) ([]string, map[string]string) {
	t.Helper()
	coll, err := s.CreateCollection(name)
	if err != nil {
		t.Fatal(err)
	}
	model := s.embedderModel()
	err = s.Update(func(tx KVTxn) error {
		for i, d := range dataset {
			emb := &types.Embedding{
				ID:           d.LogicalID,
				CollectionID: coll.ID,
				Collection:   name,
				Vector:       d.Vector,
			}
			if i < len(contents) {
				emb.Content = contents[i]
			}
			if i < len(docIDs) {
				emb.DocID = docIDs[i]
			}
			if i < len(metadata) {
				emb.Metadata = metadata[i]
			}
			if i < len(acl) {
				emb.ACL = acl[i]
			}
			if err := writeEmbeddingTxn(tx, emb, model); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	embIDs := make([]string, len(dataset))
	rev := make(map[string]string, len(dataset))
	for i, d := range dataset {
		embIDs[i] = d.LogicalID
		rev[d.LogicalID] = d.LogicalID
	}
	return embIDs, rev
}

// loadEvalIndex loads the in-memory index for a collection. Trainable indexes
// (IVF) are trained automatically by LoadIndex.
func loadEvalIndex(t *testing.T, s *BadgerStore, name string) {
	t.Helper()
	if err := s.LoadIndex(name); err != nil {
		t.Fatalf("load index %s: %v", name, err)
	}
}

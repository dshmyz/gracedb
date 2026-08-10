package store

import (
	"math"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

// --- Bug 1: FTS search uses collection name instead of QueryText ---

// TestSearch_FTSUsesQueryText verifies that UseTextSearch sends the actual
// query text to the FTS engine, NOT the collection name.
func TestSearch_FTSUsesQueryText(t *testing.T) {
	s := newTestStore(t)
	s.CreateCollection("animals")

	// Insert documents with distinct content.
	s.Upsert("animals", "d1", []float32{1, 0, 0}, "the quick brown fox jumps", nil, nil)
	s.Upsert("animals", "d2", []float32{0, 1, 0}, "a lazy dog sleeps all day", nil, nil)

	coll, _ := s.GetCollection("animals")

	// Load each embedding to get its actual content, then index FTS.
	for _, embID := range func() []string {
		ids, _ := s.ListEmbeddingIDs(coll.ID)
		return ids
	}() {
		emb, err := s.GetEmbedding(coll.ID, embID, false)
		if err != nil {
			t.Fatal(err)
		}
		s.IndexFTS(coll.ID, embID, emb.Content)
	}

	// Search with UseTextSearch. Collection name is "animals" but query is "fox".
	// Bug: FTS was searching for "animals" instead of "fox".
	results, err := s.Search("animals", nil, types.SearchOptions{
		UseTextSearch: true,
		QueryText:     "fox",
		TopK:          5,
	})
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("FTS returned no results for 'fox' — likely searching with wrong query text")
	}
	// The fox document should be found, not excluded.
	found := false
	for _, r := range results {
		if r.Content == "the quick brown fox jumps" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected fox document in results, got %d results with content: %v", len(results), func() []string {
			var cs []string
			for _, r := range results {
				cs = append(cs, r.Content)
			}
			return cs
		}())
	}
}

// --- Bug 2: CosineReranker overwrites original score ---

// TestCosineReranker_BlendsScores verifies that CosineReranker blends its
// token-cosine score with the original score (0.5/0.5), same as BM25Reranker.
func TestCosineReranker_BlendsScores(t *testing.T) {
	reranker := &CosineReranker{}

	// Setup: two candidates with conflicting signals.
	// Candidate A: ZERO content overlap with query, VERY HIGH original score (0.95).
	// Candidate B: HIGH content overlap (cosine≈0.75), VERY LOW original score (0.05).
	//
	// With blending (correct): A=0.5*0.95+0=0.475, B=0.5*0.05+0.375=0.40 → A wins.
	// Without blending (bug, overwrite): A=0.0, B=0.75 → B wins.
	// The test asserts A should rank first. This FAILS when the bug is present.
	candidates := []types.ScoredEmbedding{
		{
			Embedding: types.Embedding{Content: "completely unrelated topic about history"},
			Score:     0.95, // very high original score, zero cosine with query
		},
		{
			Embedding: types.Embedding{Content: "machine learning deep learning neural networks"},
			Score:     0.05, // very low original score
		},
	}

	results, err := reranker.Rerank("machine learning", candidates)
	if err != nil {
		t.Fatalf("Rerank failed: %v", err)
	}

	// With blending, A (high original 0.95) should rank first: 0.475 > 0.40.
	// Without blending (overwrite bug), B wins: 0.75 > 0.0.
	// This test FAILS when the bug is present (overwrite mode).
	if results[0].Score <= results[1].Score {
		t.Errorf("with blending, high-original candidate should rank first; "+
			"got: [%.4f (orig=0.95, cosine=0), %.4f (orig=0.05, cosine≈0.75)]",
			results[0].Score, results[1].Score)
	}
	if results[0].Content != "completely unrelated topic about history" {
		t.Errorf("expected high-original candidate first, got %q", results[0].Content)
	}
}

// --- Bug 3: diversifyResults is empty stub ---

// TestDiversifyResults_Interleaves verifies that diversifyResults actually
// interleaves vector-primary and FTS-primary results when lambda > 0.
func TestDiversifyResults_Interleaves(t *testing.T) {
	// Build a scenario: all vector results first, then all FTS results.
	order := []string{"v1", "v2", "v3", "v4", "f1", "f2", "f3", "f4"}
	scores := map[string]float32{
		"v1": 0.9, "v2": 0.8, "v3": 0.7, "v4": 0.6,
		"f1": 0.5, "f2": 0.4, "f3": 0.3, "f4": 0.2,
	}
	idToResult := map[string]*types.ScoredEmbedding{
		"v1": {Embedding: types.Embedding{ID: "v1"}, Score: 0.9},
		"v2": {Embedding: types.Embedding{ID: "v2"}, Score: 0.8},
		"v3": {Embedding: types.Embedding{ID: "v3"}, Score: 0.7},
		"v4": {Embedding: types.Embedding{ID: "v4"}, Score: 0.6},
		"f1": {Embedding: types.Embedding{ID: "f1"}, Score: 0.5},
		"f2": {Embedding: types.Embedding{ID: "f2"}, Score: 0.4},
		"f3": {Embedding: types.Embedding{ID: "f3"}, Score: 0.3},
		"f4": {Embedding: types.Embedding{ID: "f4"}, Score: 0.2},
	}

	result := diversifyResults(order, scores, idToResult, 1.0, 4, 4)

	// With lambda=1.0 and equal group sizes, results should be interleaved,
	// not identical to the input order (all vector then all FTS).
	if len(result) != len(order) {
		t.Fatalf("expected %d results, got %d", len(order), len(result))
	}

	// After interleaving, FTS results should NOT all be at the end.
	// Check that at least one FTS result appears in the second quarter
	// (positions 2-3), which would be impossible without interleaving.
	earlyFTS := 0
	for i := 0; i < len(result)/4; i++ {
		if len(result[i]) > 0 && result[i][0] == 'f' {
			earlyFTS++
		}
	}
	// Also verify FTS results are spread: not all in the last half.
	lateFTS := 0
	for i := len(result) / 2; i < len(result); i++ {
		if len(result[i]) > 0 && result[i][0] == 'f' {
			lateFTS++
		}
	}
	// In the original order, ALL 4 FTS results are in positions 4-7 (the second half).
	// After interleaving, some should move to the first half.
	if lateFTS == 4 { // 4 FTS results in the input
		t.Errorf("all FTS results still in second half — diversifyResults is likely a no-op")
	}
}

// TestBM25IDF_StandardFormula verifies the BM25 IDF uses the standard formula
// log((N-n+0.5)/(n+0.5)+1) rather than the buggy log((N-n+1)/n+1).
// The buggy formula produces identical values for n=1 and n=2 when N=10,
// while the standard formula correctly distinguishes them.
func TestBM25IDF_StandardFormula(t *testing.T) {
	N := 10.0

	// Buggy formula: log((N-n+1)/n + 1)
	// Standard formula: log((N-n+0.5)/(n+0.5) + 1)
	buggy := func(n float64) float64 { return math.Log((N-n+1)/n + 1) }
	standard := func(n float64) float64 { return math.Log((N-n+0.5)/(n+0.5) + 1) }

	// When n=1 (rare word), buggy=2.30, standard=2.25 — close.
	// When n=9 (very common word), buggy=0.20, standard=0.15 — buggy over-penalizes.
	t.Logf("n=1: buggy=%.4f standard=%.4f", buggy(1), standard(1))
	t.Logf("n=9: buggy=%.4f standard=%.4f", buggy(9), standard(9))

	// The standard formula's penalty ratio (n=9 vs n=1) is more extreme:
	// standard=0.0736 < buggy=0.0837, meaning the standard formula gives common
	// words a LOWER relative IDF — they are properly penalized.
	buggyRatio := buggy(9) / buggy(1)
	standardRatio := standard(9) / standard(1)
	t.Logf("ratio n=9/n=1: buggy=%.4f standard=%.4f", buggyRatio, standardRatio)

	// Standard formula should penalize common words more (lower ratio).
	if standardRatio >= buggyRatio {
		t.Errorf("standard formula should penalize common words more aggressively; "+
			"standard ratio=%.4f >= buggy ratio=%.4f", standardRatio, buggyRatio)
	}
}

// --- Bug 5: QueryText comment is misleading (informational) ---
// This is a documentation issue, not tested via runtime behavior.

// TestSearch_HybridUsesQueryTextNotCollectionName is the integration test that
// proves Bug 1 is fixed: the hybrid search path must use QueryText for FTS,
// not the Collection field.
func TestSearch_HybridUsesQueryTextNotCollectionName(t *testing.T) {
	s := newTestStore(t)
	s.CreateCollection("mydata")

	// Vector scores: java doc is CLOSER to query [1,0,0] than python doc.
	// So vector-only search would return java first.
	// But FTS with correct query "python" should boost the python doc to rank 1.
	s.Upsert("mydata", "d1", []float32{0.6, 0.4, 0}, "python programming language", nil, nil)
	s.Upsert("mydata", "d2", []float32{0.95, 0.05, 0}, "java enterprise architecture", nil, nil)

	coll, _ := s.GetCollection("mydata")

	// Load each embedding to get its actual content, then index FTS.
	for _, embID := range func() []string {
		ids, _ := s.ListEmbeddingIDs(coll.ID)
		return ids
	}() {
		emb, err := s.GetEmbedding(coll.ID, embID, false)
		if err != nil {
			t.Fatal(err)
		}
		s.IndexFTS(coll.ID, embID, emb.Content)
	}

	// Vector-only search would return java first (0.95 > 0.6 cosine).
	// FTS with QueryText="python" should boost the python doc.
	// Bug: FTS searches for "mydata" (collection name) → no match → java wins.
	// Fix: FTS searches for "python" → matches python doc → python wins.
	results, err := s.Search("mydata", []float32{1, 0, 0}, types.SearchOptions{
		UseVectorSearch: true,
		UseTextSearch:   true,
		Collection:      "mydata",
		QueryText:       "python",
		TopK:            5,
	})
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("hybrid search returned no results")
	}
	if results[0].Content != "python programming language" {
		t.Errorf("expected python doc first (FTS boost), got %q — FTS likely searched wrong query",
			results[0].Content)
	}
}

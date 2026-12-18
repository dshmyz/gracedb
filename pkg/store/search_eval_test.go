package store

import (
	"fmt"
	"testing"

	"github.com/dshmyz/gracedb/pkg/index"
	"github.com/dshmyz/gracedb/pkg/types"
)

type evalIndexCase struct {
	name       string
	indexType  string
	indexTypes []string
	exact      bool
	// fused marks indexes that return RRF-fused scores rather than raw cosine
	// scores, so IDs are still exact but scores cannot be compared to brute force.
	fused bool
}

// evalIndexCases enumerates every supported index configuration. "exact" marks
// configurations whose results must match brute-force cosine search exactly;
// the approximate ones are guarded by an empirical recall floor instead.
func evalIndexCases() []evalIndexCase {
	return []evalIndexCase{
		{name: "flat", indexType: "flat", exact: true},
		{name: "hnsw", indexType: "hnsw", exact: true},
		{name: "ivf", indexType: "ivf", exact: false},
		{name: "lsh", indexType: "lsh", exact: false},
		{name: "multi_hnsw_flat", indexTypes: []string{"hnsw", "flat"}, exact: true, fused: true},
	}
}

func newEvalStore(t *testing.T, tc evalIndexCase) *BadgerStore {
	t.Helper()
	return newTestStoreCfg(t, func(c *types.Config) {
		c.IndexType = tc.indexType
		c.IndexTypes = tc.indexTypes
		c.SlowQueryThreshold = 0
	})
}

// Empirical recall@10 floors, measured with fixed seeds (data 42, queries
// 1337, N=200, dim=16, topK=10) and deterministic embedding IDs:
//   - ivf: mean 0.6933, min 0.3000 (default 10 clusters, nprobe 3, 10 Lloyd
//     k-means iterations; was 0.6433 before Lloyd refinement)
//   - lsh: mean 0.9400, min 0.1000 (default 16 hashes, 4 tables)
//
// Floors guard against regression; raise them only when the measured baseline
// improves.
const (
	evalIVFMinRecall = 0.68
	evalLSHMinRecall = 0.90
)

func TestSearchEval_QualityByIndexType(t *testing.T) {
	dataset := newEvalDataset(evalDataSeed, evalN, evalDim)
	queries := newEvalQueries(evalQuerySeed, evalQueries, evalDim)
	vectors := make([][]float32, len(dataset))
	for i, d := range dataset {
		vectors[i] = d.Vector
	}

	for _, tc := range evalIndexCases() {
		t.Run(tc.name, func(t *testing.T) {
			s := newEvalStore(t, tc)
			embIDs, _ := seedEvalCollection(t, s, "eval", dataset, nil, nil, nil, nil)
			loadEvalIndex(t, s, "eval")

			var totalRecall float64
			minRecall := 1.0
			for qi, q := range queries {
				results, err := s.Search("eval", q, types.SearchOptions{
					TopK:            evalTopK,
					UseVectorSearch: true,
				})
				if err != nil {
					t.Fatalf("index=%s query=%d: search: %v", tc.name, qi, err)
				}
				truthIDs, _ := bruteForceTopKScores(vectors, embIDs, q, evalTopK)
				r := recallAtK(evalResultIDs(results), truthIDs, evalTopK)
				totalRecall += r
				if r < minRecall {
					minRecall = r
				}
				if tc.exact && r != 1.0 {
					t.Fatalf("index=%s query=%d: expected exact recall 1.0, got %.2f\nwant IDs: %v\ngot IDs:  %v",
						tc.name, qi, r, truthIDs, evalResultIDs(results))
				}
			}
			avg := totalRecall / float64(len(queries))
			t.Logf("index=%s mean recall@%d=%.4f min=%.4f", tc.name, evalTopK, avg, minRecall)

			if !tc.exact {
				floor := evalIVFMinRecall
				if tc.name == "lsh" {
					floor = evalLSHMinRecall
				}
				if avg < floor {
					t.Fatalf("index=%s: mean recall@%d %.4f below floor %.2f (min %.4f)",
						tc.name, evalTopK, avg, floor, minRecall)
				}
			}
		})
	}
}

func TestSearchEval_SnapshotRoundTripParity(t *testing.T) {
	dataset := newEvalDataset(evalDataSeed, evalN, evalDim)
	queries := newEvalQueries(evalQuerySeed, evalQueries, evalDim)

	for _, tc := range evalIndexCases() {
		t.Run(tc.name, func(t *testing.T) {
			s := newEvalStore(t, tc)
			seedEvalCollection(t, s, "eval", dataset, nil, nil, nil, nil)
			loadEvalIndex(t, s, "eval")

			before := make([][]types.ScoredEmbedding, len(queries))
			for qi, q := range queries {
				results, err := s.Search("eval", q, types.SearchOptions{
					TopK:            evalTopK,
					UseVectorSearch: true,
				})
				if err != nil {
					t.Fatalf("index=%s query=%d: search before save: %v", tc.name, qi, err)
				}
				before[qi] = results
			}

			if err := s.SaveIndex("eval"); err != nil {
				t.Fatalf("index=%s: save index: %v", tc.name, err)
			}
			coll, err := s.GetCollection("eval")
			if err != nil {
				t.Fatal(err)
			}
			snapDim, err := s.loadIndexSnapshotDim(coll.ID)
			if err != nil {
				t.Fatalf("index=%s: load snapshot dim: %v", tc.name, err)
			}
			if snapDim != evalDim {
				t.Fatalf("index=%s: snapshot dim %d, want %d", tc.name, snapDim, evalDim)
			}

			// Simulate a cold start: drop the in-memory index and search again;
			// the lazy loader must restore from the persisted snapshot.
			s.idxManager.Invalidate(collectionIndexKey(coll.ID))
			for qi, q := range queries {
				results, err := s.Search("eval", q, types.SearchOptions{
					TopK:            evalTopK,
					UseVectorSearch: true,
				})
				if err != nil {
					t.Fatalf("index=%s query=%d: search after reload: %v", tc.name, qi, err)
				}
				wantIDs := evalResultIDs(before[qi])
				wantScores := make([]float32, len(before[qi]))
				for i, r := range before[qi] {
					wantScores[i] = r.Score
				}
				assertTopKEqual(t, results, wantIDs, wantScores, tc.name+"-snapshot", qi)
			}
		})
	}
}

type evalFilterCase struct {
	name  string
	opts  types.SearchOptions
	match func(i int, meta map[string]string) bool
}

func evalFilterCases() []evalFilterCase {
	return []evalFilterCase{
		{
			name: "metadata_exact",
			opts: types.SearchOptions{MetadataFilter: map[string]string{"group": "even"}},
			match: func(_ int, meta map[string]string) bool {
				return meta["group"] == "even"
			},
		},
		{
			name: "metadata_exists",
			opts: types.SearchOptions{MetadataExists: []string{"flag"}},
			match: func(_ int, meta map[string]string) bool {
				_, ok := meta["flag"]
				return ok
			},
		},
		{
			name: "doc_id",
			opts: types.SearchOptions{DocID: "doc-3"},
			match: func(i int, _ map[string]string) bool {
				return i%20 == 3
			},
		},
		{
			name: "acl",
			opts: types.SearchOptions{ACL: []string{"team-1"}},
			match: func(i int, _ map[string]string) bool {
				return i%4 == 1
			},
		},
		{
			// Selective filter with a small TopK: valid matches may rank below
			// the unfiltered TopK, so filtering must happen before truncation.
			name: "selective_metadata_small_topk",
			opts: types.SearchOptions{TopK: 3, MetadataFilter: map[string]string{"rare": "yes"}},
			match: func(i int, meta map[string]string) bool {
				return meta["rare"] == "yes"
			},
		},
	}
}

func TestSearchEval_FilterAndThresholdParity(t *testing.T) {
	dataset := newEvalDataset(evalDataSeed, evalN, evalDim)
	queries := newEvalQueries(evalQuerySeed, evalQueries, evalDim)
	metadata := make([]map[string]string, evalN)
	docIDs := make([]string, evalN)
	acl := make([][]string, evalN)
	idToPos := make(map[string]int, evalN)
	for i := 0; i < evalN; i++ {
		meta := map[string]string{"group": "odd"}
		if i%2 == 0 {
			meta["group"] = "even"
		}
		meta["tier"] = string(rune('a' + i%3))
		if i%5 == 0 {
			meta["flag"] = "yes"
		}
		if i%25 == 0 {
			meta["rare"] = "yes"
		}
		metadata[i] = meta
		docIDs[i] = fmt.Sprintf("doc-%d", i%20)
		acl[i] = []string{fmt.Sprintf("team-%d", i%4)}
		idToPos[dataset[i].LogicalID] = i
	}
	vectors := make([][]float32, len(dataset))
	for i, d := range dataset {
		vectors[i] = d.Vector
	}

	for _, tc := range evalIndexCases() {
		t.Run(tc.name, func(t *testing.T) {
			s := newEvalStore(t, tc)
			embIDs, _ := seedEvalCollection(t, s, "eval", dataset, nil, docIDs, metadata, acl)
			loadEvalIndex(t, s, "eval")

			for _, fc := range evalFilterCases() {
				topK := fc.opts.TopK
				if topK == 0 {
					topK = evalTopK
				}
				cases := []struct {
					name      string
					opts      types.SearchOptions
					match     func(i int, meta map[string]string) bool
					threshold float32
				}{
					{name: fc.name, opts: fc.opts, match: fc.match, threshold: 0},
				}
				// MultiIndex returns RRF-fused scores whose scale is not cosine,
				// so Threshold (documented as a score threshold) is not comparable
				// to the cosine ground truth for fused indexes.
				if fc.name == "metadata_exact" && !tc.fused {
					cases = append(cases, struct {
						name      string
						opts      types.SearchOptions
						match     func(i int, meta map[string]string) bool
						threshold float32
					}{name: "threshold", opts: fc.opts, match: fc.match, threshold: 0.25})
				}

				for _, c := range cases {
					var recallSum float64
					for qi, q := range queries {
						opts := c.opts
						opts.TopK = topK
						opts.Threshold = c.threshold
						opts.UseVectorSearch = true
						results, err := s.Search("eval", q, opts)
						if err != nil {
							t.Fatalf("index=%s case=%s query=%d: %v", tc.name, c.name, qi, err)
						}

						// Build brute-force ground truth using the same filter/threshold.
						filteredVectors := make([][]float32, 0, len(dataset))
						filteredIDs := make([]string, 0, len(dataset))
						for i := range dataset {
							if c.match(i, metadata[i]) && CosineSimilarity(q, vectors[i]) >= c.threshold {
								filteredVectors = append(filteredVectors, vectors[i])
								filteredIDs = append(filteredIDs, embIDs[i])
							}
						}
						truthIDs, truthScores := bruteForceTopKScores(filteredVectors, filteredIDs, q, topK)

						for _, r := range results {
							pos, ok := idToPos[r.ID]
							if !ok {
								t.Fatalf("index=%s case=%s query=%d: unexpected result ID %s", tc.name, c.name, qi, r.ID)
							}
							if !c.match(pos, metadata[pos]) {
								t.Fatalf("index=%s case=%s query=%d: result %s violates filter", tc.name, c.name, qi, r.ID)
							}
							if r.Score < c.threshold {
								t.Fatalf("index=%s case=%s query=%d: result %s score %.4f below threshold %.4f",
									tc.name, c.name, qi, r.ID, r.Score, c.threshold)
							}
						}

						if tc.exact && !tc.fused {
							if len(truthIDs) == 0 {
								if len(results) != 0 {
									t.Fatalf("index=%s case=%s query=%d: expected no results, got %d", tc.name, c.name, qi, len(results))
								}
								continue
							}
							assertTopKEqual(t, results, truthIDs, truthScores, tc.name+"-"+c.name, qi)
							continue
						}

						recallSum += recallAtK(evalResultIDs(results), truthIDs, topK)

						// For approximate indexes and fused-score indexes (in
						// MultiIndex RRF scores do not compare to cosine), recall
						// against a selective arbitrary filter is dominated by
						// the index's own candidate set, so assert exact
						// filter-before-truncation parity against the unfiltered
						// candidate list for this query (unfiltered quality is
						// guarded separately in TestSearchEval_QualityByIndexType).
						baseOpts := types.SearchOptions{
							TopK:            evalN * 4,
							Threshold:       c.threshold,
							UseVectorSearch: true,
						}
						base, err := s.Search("eval", q, baseOpts)
						if err != nil {
							t.Fatalf("index=%s case=%s query=%d: base search: %v", tc.name, c.name, qi, err)
						}
						expectedIDs := make([]string, 0, topK)
						for _, r := range base {
							pos := idToPos[r.ID]
							if c.match(pos, metadata[pos]) {
								expectedIDs = append(expectedIDs, r.ID)
								if len(expectedIDs) == topK {
									break
								}
							}
						}
						gotIDs := evalResultIDs(results)
						if len(gotIDs) != len(expectedIDs) {
							t.Fatalf("index=%s case=%s query=%d: expected %d results, got %d\nexpected IDs: %v\ngot IDs:      %v",
								tc.name, c.name, qi, len(expectedIDs), len(gotIDs), expectedIDs, gotIDs)
						}
						for i := range expectedIDs {
							if gotIDs[i] != expectedIDs[i] {
								t.Fatalf("index=%s case=%s query=%d: ID mismatch at %d\nexpected IDs: %v\ngot IDs:      %v",
									tc.name, c.name, qi, i, expectedIDs, gotIDs)
							}
						}
					}
					if tc.exact && !tc.fused {
						continue
					}
					mean := recallSum / float64(len(queries))
					t.Logf("index=%s case=%s mean filtered recall@%d=%.4f", tc.name, c.name, topK, mean)
				}
			}
		})
	}
}

func TestSearchEval_FlatFallbackParity(t *testing.T) {
	dataset := newEvalDataset(evalDataSeed, evalN, evalDim)
	queries := newEvalQueries(evalQuerySeed, evalQueries, evalDim)
	s := newTestStoreCfg(t, func(c *types.Config) {
		c.IndexType = "flat"
		c.SlowQueryThreshold = 0
	})
	seedEvalCollection(t, s, "eval", dataset, nil, nil, nil, nil)
	loadEvalIndex(t, s, "eval")
	coll, err := s.GetCollection("eval")
	if err != nil {
		t.Fatal(err)
	}

	indexed := make([][]types.ScoredEmbedding, len(queries))
	for qi, q := range queries {
		results, err := s.Search("eval", q, types.SearchOptions{
			TopK:            evalTopK,
			UseVectorSearch: true,
		})
		if err != nil {
			t.Fatalf("query=%d: indexed search: %v", qi, err)
		}
		indexed[qi] = results
	}

	// Replace the resident index with an empty Flat index: searchLoadedIndex
	// reports "not usable" (Len == 0), so vectorSearch falls through to the
	// flat-scan fallback.
	key := collectionIndexKey(coll.ID)
	entry := s.idxManager.getOrCreate(key)
	entry.mu.Lock()
	entry.idx = index.NewFlat()
	entry.state = indexReady
	entry.mu.Unlock()
	t.Cleanup(func() {
		s.idxManager.Delete(key)
	})

	for qi, q := range queries {
		results, err := s.Search("eval", q, types.SearchOptions{
			TopK:            evalTopK,
			UseVectorSearch: true,
		})
		if err != nil {
			t.Fatalf("query=%d: fallback search: %v", qi, err)
		}
		wantIDs := evalResultIDs(indexed[qi])
		wantScores := make([]float32, len(indexed[qi]))
		for i, r := range indexed[qi] {
			wantScores[i] = r.Score
		}
		assertTopKEqual(t, results, wantIDs, wantScores, "flat-fallback", qi)
	}
}

func TestSearchEval_HybridStable(t *testing.T) {
	dataset := newEvalDataset(evalDataSeed, 16, 4)
	corpus := []string{
		"alpha beta gamma",
		"beta gamma delta",
		"gamma delta epsilon",
		"delta epsilon zeta",
		"epsilon zeta eta",
		"zeta eta theta",
		"eta theta iota",
		"theta iota kappa",
		"alpha theta lambda",
		"beta iota mu",
		"gamma kappa nu",
		"delta lambda xi",
		"epsilon mu omicron",
		"zeta nu pi",
		"eta xi rho",
		"alpha beta gamma delta epsilon",
	}
	queryTexts := []string{"alpha beta", "gamma delta", "epsilon zeta", "theta iota", "alpha gamma", "beta delta", "eta theta", "kappa lambda"}

	s := newEvalStore(t, evalIndexCase{name: "flat", indexType: "flat", exact: true})
	seedEvalCollection(t, s, "eval", dataset, corpus, nil, nil, nil)
	if err := s.RebuildFTSIndex("eval"); err != nil {
		t.Fatalf("rebuild fts: %v", err)
	}
	loadEvalIndex(t, s, "eval")
	coll, err := s.GetCollection("eval")
	if err != nil {
		t.Fatal(err)
	}

	runHybrid := func() [][]string {
		out := make([][]string, len(queryTexts))
		for qi, text := range queryTexts {
			q := dataset[qi%len(dataset)].Vector
			results, err := s.Search("eval", q, types.SearchOptions{
				TopK:            8,
				UseVectorSearch: true,
				UseTextSearch:   true,
				QueryText:       text,
			})
			if err != nil {
				t.Fatalf("query=%d: hybrid search: %v", qi, err)
			}
			out[qi] = evalResultIDs(results)
		}
		return out
	}

	first := runHybrid()

	// Cold reload must yield identical hybrid results.
	s.idxManager.Invalidate(collectionIndexKey(coll.ID))
	second := runHybrid()

	for qi := range first {
		if len(first[qi]) != len(second[qi]) {
			t.Fatalf("query=%d: hybrid result count changed: %d vs %d", qi, len(first[qi]), len(second[qi]))
		}
		for i := range first[qi] {
			if first[qi][i] != second[qi][i] {
				t.Fatalf("query=%d: hybrid Top-K unstable at position %d: %v vs %v", qi, i, first[qi], second[qi])
			}
		}
	}
}

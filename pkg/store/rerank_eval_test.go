package store

import (
	"fmt"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

func TestSearchEval_RerankImprovesNDCG(t *testing.T) {
	s := newTestStoreCfg(t, func(c *types.Config) {
		c.IndexType = "flat"
		c.SlowQueryThreshold = 0
	})
	const n = 20
	dataset := make([]evalVector, 0, n)
	contents := make([]string, n)
	relevance := make(map[string]float64)
	relevantVectors := [][]float32{
		{0, 1, 0, 0},
		{0, 0, 1, 0},
		{0, 0, 0, 1},
		{0, 0.6, 0.8, 0},
	}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("eval-%04d", i)
		if i < len(relevantVectors) {
			dataset = append(dataset, evalVector{LogicalID: id, Vector: relevantVectors[i]})
			contents[i] = fmt.Sprintf("needle target %d", i)
			relevance[id] = 1
		} else {
			dataset = append(dataset, evalVector{LogicalID: id, Vector: normalizeEvalVector([]float32{1, float32(i) / 100, 0, 0})})
			contents[i] = "haystack filler"
		}
	}
	seedEvalCollection(t, s, "docs", dataset, contents, nil, nil, nil)
	query := []float32{1, 0, 0, 0}

	base, err := s.Search("docs", query, types.SearchOptions{
		TopK:            5,
		UseVectorSearch: true,
	})
	if err != nil {
		t.Fatalf("base search: %v", err)
	}
	baseNDCG := ndcgAtK(evalResultIDs(base), relevance, 5)

	reranked, err := s.Search("docs", query, types.SearchOptions{
		TopK:             5,
		UseVectorSearch:  true,
		QueryText:        "needle",
		Reranker:         keywordReranker{keyword: "needle"},
		RerankCandidates: n,
	})
	if err != nil {
		t.Fatalf("reranked search: %v", err)
	}
	rerankNDCG := ndcgAtK(evalResultIDs(reranked), relevance, 5)

	t.Logf("NDCG@5 base=%.4f rerank=%.4f", baseNDCG, rerankNDCG)
	if rerankNDCG <= baseNDCG {
		t.Fatalf("expected rerank to improve NDCG@5: base=%.4f rerank=%.4f", baseNDCG, rerankNDCG)
	}
	if rerankNDCG != 1.0 {
		t.Fatalf("expected ideal reranked NDCG@5=1.0, got %.4f (IDs=%v)", rerankNDCG, evalResultIDs(reranked))
	}
}

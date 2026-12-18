package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

type keywordReranker struct {
	keyword string
}

func (r keywordReranker) Rerank(_ string, candidates []types.ScoredEmbedding) ([]types.ScoredEmbedding, error) {
	out := make([]types.ScoredEmbedding, len(candidates))
	copy(out, candidates)
	kw := strings.ToLower(r.keyword)
	sort.SliceStable(out, func(i, j int) bool {
		mi := strings.Contains(strings.ToLower(out[i].Content), kw)
		mj := strings.Contains(strings.ToLower(out[j].Content), kw)
		if mi != mj {
			return mi
		}
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

type failingReranker struct{}

func (failingReranker) Rerank(_ string, _ []types.ScoredEmbedding) ([]types.ScoredEmbedding, error) {
	return nil, errors.New("rerank backend unavailable")
}

func newRerankStore(t *testing.T, n int, targetContent string) (*BadgerStore, []string) {
	t.Helper()
	s := newTestStoreCfg(t, func(c *types.Config) {
		c.IndexType = "flat"
		c.SlowQueryThreshold = 0
	})
	dataset := make([]evalVector, 0, n)
	// eval-0000 is orthogonal to the query [1,0,0,0] so it ranks last by vector.
	dataset = append(dataset, evalVector{LogicalID: "eval-0000", Vector: []float32{0, 1, 0, 0}})
	for i := 1; i < n; i++ {
		vec := normalizeEvalVector([]float32{1, float32(i) / 100, 0, 0})
		dataset = append(dataset, evalVector{LogicalID: fmt.Sprintf("eval-%04d", i), Vector: vec})
	}
	contents := make([]string, n)
	contents[0] = targetContent
	for i := 1; i < n; i++ {
		contents[i] = "haystack filler"
	}
	embIDs, _ := seedEvalCollection(t, s, "docs", dataset, contents, nil, nil, nil)
	if err := s.RebuildFTSIndex("docs"); err != nil {
		t.Fatalf("rebuild fts: %v", err)
	}
	return s, embIDs
}

func TestSearch_RerankCandidatesOverfetchAndTruncate(t *testing.T) {
	s, _ := newRerankStore(t, 20, "needle in haystack")
	query := []float32{1, 0, 0, 0}

	// Without over-fetching, reranking only sees the TopK candidates, so the
	// keyword-matching doc (ranked last by vector) cannot surface.
	noOverfetch, err := s.Search("docs", query, types.SearchOptions{
		TopK:            3,
		UseVectorSearch: true,
		QueryText:       "needle",
		Reranker:        keywordReranker{keyword: "needle"},
	})
	if err != nil {
		t.Fatalf("search without overfetch: %v", err)
	}
	if len(noOverfetch) != 3 {
		t.Fatalf("expected 3 results, got %d", len(noOverfetch))
	}
	for _, r := range noOverfetch {
		if r.ID == "eval-0000" {
			t.Fatalf("eval-0000 unexpectedly present without candidate over-fetching: %+v", evalResultIDs(noOverfetch))
		}
	}

	// With RerankCandidates, the candidate pool expands, rerank promotes the
	// match, and output is truncated back to TopK.
	withOverfetch, err := s.Search("docs", query, types.SearchOptions{
		TopK:             3,
		UseVectorSearch:  true,
		QueryText:        "needle",
		Reranker:         keywordReranker{keyword: "needle"},
		RerankCandidates: 20,
	})
	if err != nil {
		t.Fatalf("search with overfetch: %v", err)
	}
	if len(withOverfetch) != 3 {
		t.Fatalf("expected truncation to TopK=3, got %d", len(withOverfetch))
	}
	if withOverfetch[0].ID != "eval-0000" {
		t.Fatalf("expected reranked top result eval-0000, got %v", evalResultIDs(withOverfetch))
	}

	// RerankCandidates without a Reranker must not change results.
	noReranker, err := s.Search("docs", query, types.SearchOptions{
		TopK:             3,
		UseVectorSearch:  true,
		RerankCandidates: 20,
	})
	if err != nil {
		t.Fatalf("search without reranker: %v", err)
	}
	if len(noReranker) != 3 {
		t.Fatalf("expected 3 results without reranker, got %d", len(noReranker))
	}
	if noReranker[0].ID == "eval-0000" {
		t.Fatal("RerankCandidates must not affect ordering without a Reranker")
	}
}

func TestSearch_RerankCandidatesAppliedToFTS(t *testing.T) {
	s, _ := newRerankStore(t, 20, "needle haystack")
	// Give the other docs a stronger "haystack" TF so eval-0000 falls outside
	// the initial FTS TopK.
	coll, err := s.GetCollection("docs")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(tx KVTxn) error {
		for i := 1; i < 20; i++ {
			id := fmt.Sprintf("eval-%04d", i)
			if err := tx.Set([]byte(fmt.Sprintf("%s%s:%s", embContPrefix, coll.ID, id)), []byte("haystack haystack haystack")); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.RebuildFTSIndex("docs"); err != nil {
		t.Fatalf("rebuild fts: %v", err)
	}

	without, err := s.Search("docs", nil, types.SearchOptions{
		TopK:          3,
		UseTextSearch: true,
		QueryText:     "haystack",
		Reranker:      keywordReranker{keyword: "needle"},
	})
	if err != nil {
		t.Fatalf("fts search without overfetch: %v", err)
	}
	for _, r := range without {
		if r.ID == "eval-0000" {
			t.Fatalf("eval-0000 unexpectedly present without candidate over-fetching: %v", evalResultIDs(without))
		}
	}

	with, err := s.Search("docs", nil, types.SearchOptions{
		TopK:             3,
		UseTextSearch:    true,
		QueryText:        "haystack",
		Reranker:         keywordReranker{keyword: "needle"},
		RerankCandidates: 20,
	})
	if err != nil {
		t.Fatalf("fts search with overfetch: %v", err)
	}
	if len(with) != 3 {
		t.Fatalf("expected 3 results, got %d", len(with))
	}
	if with[0].ID != "eval-0000" {
		t.Fatalf("expected reranked top result eval-0000, got %v", evalResultIDs(with))
	}
}

func TestSearch_RerankerErrorPropagates(t *testing.T) {
	s, _ := newRerankStore(t, 10, "needle in haystack")
	for _, useText := range []bool{false, true} {
		opts := types.SearchOptions{
			TopK:             3,
			UseVectorSearch:  !useText,
			UseTextSearch:    useText,
			QueryText:        "haystack",
			Reranker:         failingReranker{},
			RerankCandidates: 10,
		}
		if _, err := s.Search("docs", []float32{1, 0, 0, 0}, opts); err == nil || !strings.Contains(err.Error(), "rerank backend unavailable") {
			t.Fatalf("useText=%v: expected reranker error, got %v", useText, err)
		}
	}
}

type ctxKey string

type contextReranker struct {
	called bool
	ctx    context.Context
}

func (r *contextReranker) Rerank(_ string, _ []types.ScoredEmbedding) ([]types.ScoredEmbedding, error) {
	return nil, errors.New("Rerank must not be called when RerankContext is implemented")
}

func (r *contextReranker) RerankContext(ctx context.Context, _ string, candidates []types.ScoredEmbedding) ([]types.ScoredEmbedding, error) {
	r.called = true
	r.ctx = ctx
	return candidates, nil
}

func TestSearch_PassesContextToContextReranker(t *testing.T) {
	s, _ := newRerankStore(t, 5, "needle in haystack")
	want := context.WithValue(context.Background(), ctxKey("trace"), "abc")
	reranker := &contextReranker{}
	_, err := s.Search("docs", []float32{1, 0, 0, 0}, types.SearchOptions{
		TopK:            2,
		UseVectorSearch: true,
		QueryText:       "needle",
		Reranker:        reranker,
		Context:         want,
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if !reranker.called {
		t.Fatal("expected Search to call RerankContext")
	}
	if reranker.ctx == nil || reranker.ctx.Value(ctxKey("trace")) != "abc" {
		t.Fatalf("expected Search context to be forwarded, got %v", reranker.ctx)
	}
}

package store

import (
	"errors"
	"os"
	"testing"

	"github.com/dshmyz/gracedb/pkg/index"
	"github.com/dshmyz/gracedb/pkg/types"
)

func TestIVFConfig_NProbeAllClustersGivesExactRecall(t *testing.T) {
	dataset := newEvalDataset(evalDataSeed, evalN, evalDim)
	queries := newEvalQueries(evalQuerySeed, evalQueries, evalDim)
	vectors := make([][]float32, len(dataset))
	for i, d := range dataset {
		vectors[i] = d.Vector
	}

	s := newTestStoreCfg(t, func(c *types.Config) {
		c.IndexType = "ivf"
		c.IVFConfig = &types.IVFConfig{NClusters: 10, NProbe: 10}
		c.SlowQueryThreshold = 0
	})
	embIDs, _ := seedEvalCollection(t, s, "eval", dataset, nil, nil, nil, nil)
	if err := s.LoadIndex("eval"); err != nil {
		t.Fatalf("load index: %v", err)
	}
	coll, _ := s.GetCollection("eval")
	s.mu.RLock()
	idx := s.indexes[coll.ID]
	s.mu.RUnlock()
	if !index.MatchIVFParams(idx, 10, 10, 10) {
		t.Fatalf("expected IVF index configured with 10 clusters / nprobe 10")
	}

	for qi, q := range queries {
		results, err := s.Search("eval", q, types.SearchOptions{
			TopK:            evalTopK,
			UseVectorSearch: true,
		})
		if err != nil {
			t.Fatalf("query=%d: %v", qi, err)
		}
		truthIDs, _ := bruteForceTopKScores(vectors, embIDs, q, evalTopK)
		if r := recallAtK(evalResultIDs(results), truthIDs, evalTopK); r != 1.0 {
			t.Fatalf("query=%d: nprobe == nclusters must be exact, recall %.2f", qi, r)
		}
	}
}

func TestIVFConfig_Validation(t *testing.T) {
	cases := []struct {
		name string
		cfg  *types.IVFConfig
	}{
		{"zero_clusters", &types.IVFConfig{NClusters: 0, NProbe: 1}},
		{"negative_clusters", &types.IVFConfig{NClusters: -1, NProbe: 1}},
		{"zero_nprobe", &types.IVFConfig{NClusters: 10, NProbe: 0}},
		{"negative_nprobe", &types.IVFConfig{NClusters: 10, NProbe: -2}},
		{"nprobe_gt_clusters", &types.IVFConfig{NClusters: 5, NProbe: 6}},
		{"negative_iterations", &types.IVFConfig{NClusters: 10, NProbe: 3, Iterations: -1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := types.DefaultConfig()
			cfg.Path = ""
			cfg.IVFConfig = tc.cfg
			s, err := New(cfg)
			if err == nil {
				s.Close()
				t.Fatal("expected validation error")
			}
			if !errors.Is(err, types.ErrInvalidConfig) {
				t.Fatalf("expected ErrInvalidConfig, got %v", err)
			}
		})
	}

	cfg := types.DefaultConfig()
	cfg.Path = ""
	cfg.IVFConfig = &types.IVFConfig{NClusters: 5, NProbe: 5}
	s, err := New(cfg)
	if err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	s.Close()
}

func TestIVFConfig_SnapshotWithDifferentParamsIsRebuilt(t *testing.T) {
	dir, err := os.MkdirTemp("", "gracedb-ivfcfg-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	cfg1 := types.DefaultConfig()
	cfg1.Path = dir
	cfg1.IndexType = "ivf"
	cfg1.IVFConfig = &types.IVFConfig{NClusters: 10, NProbe: 3}
	cfg1.SlowQueryThreshold = 0
	s1, err := New(cfg1)
	if err != nil {
		t.Fatal(err)
	}
	dataset := newEvalDataset(evalDataSeed, evalN, evalDim)
	seedEvalCollection(t, s1, "eval", dataset, nil, nil, nil, nil)
	if err := s1.LoadIndex("eval"); err != nil {
		t.Fatal(err)
	}
	if err := s1.SaveIndex("eval"); err != nil {
		t.Fatal(err)
	}
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}

	cfg2 := types.DefaultConfig()
	cfg2.Path = dir
	cfg2.IndexType = "ivf"
	cfg2.IVFConfig = &types.IVFConfig{NClusters: 5, NProbe: 2}
	cfg2.SlowQueryThreshold = 0
	s2, err := New(cfg2)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if err := s2.LoadIndex("eval"); err != nil {
		t.Fatal(err)
	}
	coll, err := s2.GetCollection("eval")
	if err != nil {
		t.Fatal(err)
	}
	s2.mu.RLock()
	idx := s2.indexes[coll.ID]
	s2.mu.RUnlock()
	if !index.MatchIVFParams(idx, 5, 2, 10) {
		t.Fatal("snapshot with old IVF params must be discarded and index rebuilt with new params")
	}
}

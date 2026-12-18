package store

import (
	"errors"
	"os"
	"testing"

	"github.com/dshmyz/gracedb/pkg/index"
	"github.com/dshmyz/gracedb/pkg/types"
)

func TestHNSWConfig_AppliedToIndex(t *testing.T) {
	s := newTestStoreCfg(t, func(c *types.Config) {
		c.IndexType = "hnsw"
		c.HNSWConfig = &types.HNSWConfig{M: 24, EfConstruction: 100, EfSearch: 80}
		c.SlowQueryThreshold = 0
	})
	dataset := newEvalDataset(evalDataSeed, 80, evalDim)
	seedEvalCollection(t, s, "eval", dataset, nil, nil, nil, nil)
	if err := s.LoadIndex("eval"); err != nil {
		t.Fatalf("load index: %v", err)
	}
	coll, _ := s.GetCollection("eval")
	s.mu.RLock()
	idx := s.indexes[coll.ID]
	s.mu.RUnlock()
	if !index.MatchHNSWParams(idx, 24, 100, 80) {
		t.Fatal("expected HNSW index configured with M=24 EfConstruction=100 EfSearch=80")
	}
}

func TestHNSWConfig_ZeroFieldsUseDefaults(t *testing.T) {
	s := newTestStoreCfg(t, func(c *types.Config) {
		c.IndexType = "hnsw"
		c.HNSWConfig = &types.HNSWConfig{M: 32} // other fields zero -> defaults
		c.SlowQueryThreshold = 0
	})
	dataset := newEvalDataset(evalDataSeed, 20, evalDim)
	seedEvalCollection(t, s, "eval", dataset, nil, nil, nil, nil)
	if err := s.LoadIndex("eval"); err != nil {
		t.Fatalf("load index: %v", err)
	}
	coll, _ := s.GetCollection("eval")
	s.mu.RLock()
	idx := s.indexes[coll.ID]
	s.mu.RUnlock()
	if !index.MatchHNSWParams(idx, 32, 64, 50) {
		t.Fatal("expected zero EfConstruction/EfSearch to use defaults 64/50")
	}
}

func TestHNSWConfig_Validation(t *testing.T) {
	cases := []struct {
		name string
		cfg  *types.HNSWConfig
	}{
		{"negative_m", &types.HNSWConfig{M: -1}},
		{"negative_ef_construction", &types.HNSWConfig{EfConstruction: -1}},
		{"negative_ef_search", &types.HNSWConfig{EfSearch: -1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := types.DefaultConfig()
			cfg.Path = ""
			cfg.HNSWConfig = tc.cfg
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
}

func TestHNSWConfig_SnapshotWithDifferentParamsIsRebuilt(t *testing.T) {
	dir, err := os.MkdirTemp("", "gracedb-hnswcfg-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	cfg1 := types.DefaultConfig()
	cfg1.Path = dir
	cfg1.IndexType = "hnsw"
	cfg1.HNSWConfig = &types.HNSWConfig{M: 16, EfConstruction: 64, EfSearch: 50}
	cfg1.SlowQueryThreshold = 0
	s1, err := New(cfg1)
	if err != nil {
		t.Fatal(err)
	}
	dataset := newEvalDataset(evalDataSeed, 80, evalDim)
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
	cfg2.IndexType = "hnsw"
	cfg2.HNSWConfig = &types.HNSWConfig{M: 32, EfConstruction: 128, EfSearch: 100}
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
	if !index.MatchHNSWParams(idx, 32, 128, 100) {
		t.Fatal("snapshot with old HNSW params must be discarded and index rebuilt with new params")
	}
}

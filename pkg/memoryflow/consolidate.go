package memoryflow

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/dshmyz/gracedb/pkg/types"
)

// ConsolidateOptions controls memory consolidation (merging similar memories).
type ConsolidateOptions struct {
	// SimilarityThreshold: two memories join a cluster when their cosine
	// similarity is >= this. Default 0.8.
	SimilarityThreshold float64
	// MinClusterSize: a cluster must have at least this many memories to be
	// consolidated. Default 2.
	MinClusterSize int
	// ReplaceOriginals: when true, sub-memories are deleted after merge and the
	// main memory absorbs their content. When false (default), sub-memories are
	// kept but linked to the main one via metadata.
	ReplaceOriginals bool
}

// ConsolidateResult reports what a consolidation run did.
type ConsolidateResult struct {
	// Clusters is the number of clusters that met MinClusterSize and were
	// consolidated.
	Clusters int
	// Merged is the number of memories consolidated into a main memory.
	Merged int
	// Removed is the number of memories deleted (only in hard-merge mode).
	Removed int
}

// consolidateDefaults fills zero ConsolidateOptions with defaults.
func consolidateDefaults(opts ConsolidateOptions) ConsolidateOptions {
	if opts.SimilarityThreshold <= 0 {
		opts.SimilarityThreshold = 0.8
	}
	if opts.MinClusterSize <= 0 {
		opts.MinClusterSize = 2
	}
	return opts
}

// ConsolidateMemories finds clusters of similar memories in a user's namespace
// bucket and merges each cluster. The memory with the highest Strength is the
// main memory; the others become sub-memories. In soft mode (default) the
// sub-memories are kept and flagged; in hard mode they are deleted and the main
// memory absorbs their content.
func (s *Service) ConsolidateMemories(ctx context.Context, userID, namespace string, opts ConsolidateOptions) (*ConsolidateResult, error) {
	opts = consolidateDefaults(opts)

	resp, err := s.db.SearchMemory(types.MemorySearchRequest{
		Query:     "",
		UserID:    userID,
		Namespace: namespace,
		TopK:      10000,
	})
	if err != nil {
		return nil, err
	}

	// Keep only memories that carry a vector (needed for cosine clustering).
	type item struct {
		id  string
		rec *types.MemoryRecord
	}
	items := make([]item, 0, len(resp.Results))
	for i := range resp.Results {
		m := &resp.Results[i].Memory
		if len(m.Vector) == 0 {
			continue
		}
		items = append(items, item{id: m.ID, rec: m})
	}
	// Deterministic cluster assignment.
	sort.Slice(items, func(i, j int) bool { return items[i].id < items[j].id })

	used := make(map[string]bool, len(items))
	now := time.Now()
	res := &ConsolidateResult{}

	for i := range items {
		if used[items[i].id] {
			continue
		}
		seed := items[i]
		used[seed.id] = true

		// Greedy single-cluster from the seed: absorb every unused memory whose
		// vector is similar enough to the seed's.
		cluster := []*types.MemoryRecord{seed.rec}
		for j := range items {
			if i == j || used[items[j].id] {
				continue
			}
			cand := items[j]
			cos := types.CosineSimilarity(seed.rec.Vector, cand.rec.Vector)
			if float64(cos) >= opts.SimilarityThreshold {
				cluster = append(cluster, cand.rec)
				used[cand.id] = true
			}
		}

		if len(cluster) < opts.MinClusterSize {
			continue // too small to consolidate; members stay as-is
		}

		res.Clusters++
		// Main = highest strength; remaining = sub-memories.
		sort.Slice(cluster, func(a, b int) bool {
			return cluster[a].Strength(now) > cluster[b].Strength(now)
		})
		main := cluster[0]
		subs := cluster[1:]

		mergedContent := mergeContents(main, subs)
		mergedMeta := mergeMetadata(main, subs)

		contentPtr := mergedContent
		if _, err := s.db.UpdateMemory(types.MemoryUpdateRequest{
			MemoryID: main.ID,
			Content:  &contentPtr,
			Metadata: mergedMeta,
		}); err != nil {
			return nil, err
		}

		for _, sub := range subs {
			if opts.ReplaceOriginals {
				if err := s.db.DeleteMemory(sub.ID); err != nil {
					return nil, err
				}
				res.Removed++
			} else {
				if _, err := s.db.UpdateMemory(types.MemoryUpdateRequest{
					MemoryID: sub.ID,
					Metadata: map[string]any{
						"merged_into":   main.ID,
						"consolidated":  true,
						"merged_at":     now.Format(time.RFC3339),
					},
				}); err != nil {
					return nil, err
				}
			}
		}
		res.Merged += len(subs)
	}

	return res, nil
}

// mergeContents concatenates the main memory's content with each sub-memory's
// content (deduplicated, order-preserving) into a single consolidated string.
func mergeContents(main *types.MemoryRecord, subs []*types.MemoryRecord) string {
	seen := make(map[string]bool)
	parts := make([]string, 0, 1+len(subs))
	add := func(c string) {
		c = strings.TrimSpace(c)
		if c == "" || seen[c] {
			return
		}
		seen[c] = true
		parts = append(parts, c)
	}
	add(main.Content)
	for _, sub := range subs {
		add(sub.Content)
	}
	return strings.Join(parts, " | ")
}

// mergeMetadata unions the main memory's metadata with each sub-memory's
// metadata; keys already present on the main memory win.
func mergeMetadata(main *types.MemoryRecord, subs []*types.MemoryRecord) map[string]any {
	out := make(map[string]any)
	for k, v := range main.Metadata {
		out[k] = v
	}
	for _, sub := range subs {
		for k, v := range sub.Metadata {
			if _, exists := out[k]; !exists {
				out[k] = v
			}
		}
	}
	out["consolidated"] = true
	return out
}

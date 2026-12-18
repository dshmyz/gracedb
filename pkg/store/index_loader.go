package store

import (
	"context"
	"fmt"

	"github.com/dshmyz/gracedb/pkg/index"
)

// loadManagedIndex builds a complete index snapshot for key from persisted
// state. It runs without holding any indexManager entry lock so concurrent
// readers/writers remain unblocked; generation fencing discards stale builds.
func (s *BadgerStore) loadManagedIndex(ctx context.Context, key indexKey) (index.Index, error) {
	switch key.kind {
	case collectionIndexKind:
		return s.buildCollectionIndex(ctx, key.id)
	case memoryIndexKind:
		return s.buildMemoryIndex(ctx, key.id)
	default:
		return nil, fmt.Errorf("unknown index key kind %d", key.kind)
	}
}

// buildCollectionIndex loads a collection's snapshot when valid, otherwise
// rebuilds the index from all persisted vectors matching the collection's
// recorded dimension.
func (s *BadgerStore) buildCollectionIndex(ctx context.Context, collectionID string) (index.Index, error) {
	idx := s.newIndex()
	if idx == nil {
		return nil, nil
	}

	dim, err := s.collectionDim(collectionID)
	if err != nil {
		return nil, err
	}

	ivfClusters, ivfProbe, ivfIterations := s.ivfParams()
	hnswM, hnswEfConstruction, hnswEfSearch := s.hnswParams()
	snap, err := s.loadIndexSnapshotState(collectionID)
	if err != nil {
		return nil, err
	}
	if snap.exists {
		valid := len(snap.data) > 0 &&
			snap.hasDim && snap.dim > 0 && snap.dim == dim &&
			snap.hasEpoch && snap.epoch == snap.currentEpoch &&
			idx.Unmarshal(snap.data) == nil &&
			index.MatchIVFParams(idx, ivfClusters, ivfProbe, ivfIterations) &&
			index.MatchHNSWParams(idx, hnswM, hnswEfConstruction, hnswEfSearch)
		if valid {
			ensureTrainedIndex(idx)
			return idx, nil
		}
		// Stale, legacy, or corrupt snapshot (vector epoch, dimension, or
		// index parameters mismatch): remove it so a cold load does not retry,
		// and rebuild fresh.
		_ = s.deleteIndexSnapshot(collectionID)
		idx = s.newIndex()
		if idx == nil {
			return nil, nil
		}
	}

	vectors, err := s.ReadVectors(collectionID)
	if err != nil {
		return nil, err
	}
	for embID, vec := range vectors {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if dim > 0 && len(vec) != dim {
			continue
		}
		idx.Insert(vec, embID)
	}
	ensureTrainedIndex(idx)
	return idx, nil
}

// buildMemoryIndex rebuilds a memory bucket index from all persisted bucket
// vectors matching its recorded dimension.
func (s *BadgerStore) buildMemoryIndex(ctx context.Context, bucketID string) (index.Index, error) {
	idx := s.newIndex()
	if idx == nil {
		return nil, nil
	}
	dim, err := s.memoryBucketDim(bucketID)
	if err != nil {
		return nil, err
	}
	vectors, err := s.readMemoryVectors(ctx, bucketID)
	if err != nil {
		return nil, err
	}
	for memoryID, vec := range vectors {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(vec) == 0 {
			continue
		}
		if dim > 0 && len(vec) != dim {
			continue
		}
		idx.Insert(vec, memoryID)
	}
	ensureTrainedIndex(idx)
	return idx, nil
}

package store

import (
	"context"
	"fmt"
	"log/slog"
	"sort"

	"github.com/dshmyz/gracedb/pkg/types"
)

const reembedBatchSize = 64

// ReembedCollection regenerates the vectors of every embedding that has stored
// content in a collection using the default options. See
// ReembedCollectionWithOptions for cancellation, batching and progress control.
func (s *BadgerStore) ReembedCollection(collectionName string, embedBatch func(context.Context, []string) ([][]float32, error)) (*types.ReembedResult, error) {
	return s.ReembedCollectionWithOptions(collectionName, embedBatch, nil)
}

// ReembedCollectionWithOptions regenerates the vectors of every embedding that
// has stored content in a collection using embedBatch. It updates the stored
// vectors, the collection's recorded dimension, and rebuilds the in-memory
// index. Embeddings without content cannot be re-embedded and are counted as
// skipped.
func (s *BadgerStore) ReembedCollectionWithOptions(collectionName string, embedBatch func(context.Context, []string) ([][]float32, error), opts *types.ReembedOptions) (*types.ReembedResult, error) {
	if embedBatch == nil {
		return nil, types.ErrEmbedderNotConfigured
	}
	cfg := resolveReembedOptions(opts)
	if err := cfg.ctx.Err(); err != nil {
		return nil, err
	}
	coll, err := s.GetCollection(collectionName)
	if err != nil {
		return nil, err
	}

	ids, err := s.ListEmbeddingIDs(coll.ID)
	if err != nil {
		return nil, err
	}
	contents, err := s.readEmbeddingContents(coll.ID)
	if err != nil {
		return nil, err
	}

	type item struct {
		id      string
		content string
	}
	items := make([]item, 0, len(ids))
	for _, id := range ids {
		if content := contents[id]; content != "" {
			items = append(items, item{id: id, content: content})
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].id < items[j].id })

	result := &types.ReembedResult{Total: len(ids), Skipped: len(ids) - len(items)}
	if result.Skipped > 0 {
		slog.Warn("reembed skipped embeddings without content; their old-dimension vectors are excluded from the vector index",
			"collection", collectionName, "skipped", result.Skipped)
	}
	if len(items) == 0 {
		return result, nil
	}

	texts := make([]string, len(items))
	for i, it := range items {
		texts[i] = it.content
	}
	vectors, dim, err := embedInBatches(cfg, "collection:"+collectionName, embedBatch, texts)
	if err != nil {
		return nil, err
	}

	updates := make(map[string][]float32, len(items))
	for i, it := range items {
		updates[it.id] = vectors[i]
	}
	model := s.embedderModel()
	if err := s.replaceCollectionVectors(coll.ID, updates, dim, model); err != nil {
		return nil, err
	}

	result.Migrated = len(items)
	result.Dimension = dim
	result.Model = model
	return result, nil
}

// ReembedMemoryBucket regenerates the vectors of every memory with stored
// content in a memory bucket using the default options. See
// ReembedMemoryBucketWithOptions for cancellation, batching and progress
// control.
func (s *BadgerStore) ReembedMemoryBucket(bucketID string, embedBatch func(context.Context, []string) ([][]float32, error)) (*types.ReembedResult, error) {
	return s.ReembedMemoryBucketWithOptions(bucketID, embedBatch, nil)
}

// ReembedMemoryBucketWithOptions regenerates the vectors of every memory with
// stored content in a memory bucket using embedBatch. It updates the stored
// vectors, the bucket's recorded dimension and rebuilds the in-memory bucket
// index.
func (s *BadgerStore) ReembedMemoryBucketWithOptions(bucketID string, embedBatch func(context.Context, []string) ([][]float32, error), opts *types.ReembedOptions) (*types.ReembedResult, error) {
	if embedBatch == nil {
		return nil, types.ErrEmbedderNotConfigured
	}
	cfg := resolveReembedOptions(opts)
	if err := cfg.ctx.Err(); err != nil {
		return nil, err
	}

	ids, err := s.scanBucketMemoryIDs(bucketID)
	if err != nil {
		return nil, err
	}
	contents, err := s.readMemoryContents(bucketID)
	if err != nil {
		return nil, err
	}

	type item struct {
		id      string
		content string
	}
	items := make([]item, 0, len(ids))
	for _, id := range ids {
		if content := contents[id]; content != "" {
			items = append(items, item{id: id, content: content})
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].id < items[j].id })

	result := &types.ReembedResult{Total: len(ids), Skipped: len(ids) - len(items)}
	if result.Skipped > 0 {
		slog.Warn("reembed skipped memories without content; their old-dimension vectors are excluded from the vector index",
			"bucket", bucketID, "skipped", result.Skipped)
	}
	if len(items) == 0 {
		return result, nil
	}

	texts := make([]string, len(items))
	for i, it := range items {
		texts[i] = it.content
	}
	vectors, dim, err := embedInBatches(cfg, bucketID, embedBatch, texts)
	if err != nil {
		return nil, err
	}

	updates := make(map[string][]float32, len(items))
	for i, it := range items {
		updates[it.id] = vectors[i]
	}
	model := s.embedderModel()
	if err := s.replaceMemoryVectors(bucketID, updates, dim, model); err != nil {
		return nil, err
	}

	result.Migrated = len(items)
	result.Dimension = dim
	result.Model = model
	return result, nil
}

// reembedConfig is the resolved form of types.ReembedOptions.
type reembedConfig struct {
	ctx        context.Context
	batchSize  int
	onProgress func(types.ReembedProgress)
}

func resolveReembedOptions(opts *types.ReembedOptions) reembedConfig {
	cfg := reembedConfig{ctx: context.Background(), batchSize: reembedBatchSize}
	if opts == nil {
		return cfg
	}
	if opts.Context != nil {
		cfg.ctx = opts.Context
	}
	if opts.BatchSize > 0 {
		cfg.batchSize = opts.BatchSize
	}
	cfg.onProgress = opts.OnProgress
	return cfg
}

func embedInBatches(cfg reembedConfig, scope string, embedBatch func(context.Context, []string) ([][]float32, error), texts []string) ([][]float32, int, error) {
	vectors := make([][]float32, 0, len(texts))
	dim := 0
	for start := 0; start < len(texts); start += cfg.batchSize {
		if err := cfg.ctx.Err(); err != nil {
			return nil, 0, err
		}
		end := start + cfg.batchSize
		if end > len(texts) {
			end = len(texts)
		}
		batch, err := embedBatch(cfg.ctx, texts[start:end])
		if err != nil {
			return nil, 0, err
		}
		if len(batch) != end-start {
			return nil, 0, fmt.Errorf("embedder returned %d vectors for %d texts", len(batch), end-start)
		}
		for _, v := range batch {
			if len(v) == 0 {
				return nil, 0, types.ErrInvalidVector
			}
			if dim == 0 {
				dim = len(v)
			} else if len(v) != dim {
				return nil, 0, fmt.Errorf("%w: expected %d, got %d", types.ErrDimensionMismatch, dim, len(v))
			}
		}
		vectors = append(vectors, batch...)
		if cfg.onProgress != nil {
			cfg.onProgress(types.ReembedProgress{Scope: scope, Done: end, Total: len(texts)})
		}
	}
	// Do not apply a partial migration if cancellation raced with the last batch.
	if err := cfg.ctx.Err(); err != nil {
		return nil, 0, err
	}
	return vectors, dim, nil
}

func (s *BadgerStore) readEmbeddingContents(collectionID string) (map[string]string, error) {
	contents := make(map[string]string)
	prefix := []byte(fmt.Sprintf("%s%s:", embContPrefix, collectionID))
	err := s.View(func(tx KVTxn) error {
		it := tx.NewIterator(prefix)
		defer it.Close()
		for ; it.Valid(); it.Next() {
			key := it.Key()
			contents[string(key[len(prefix):])] = string(it.Value())
		}
		return nil
	})
	return contents, err
}

func (s *BadgerStore) readMemoryContents(bucketID string) (map[string]string, error) {
	contents := make(map[string]string)
	prefix := []byte(fmt.Sprintf("%s%s:", memContPrefix, bucketID))
	err := s.View(func(tx KVTxn) error {
		it := tx.NewIterator(prefix)
		defer it.Close()
		for ; it.Valid(); it.Next() {
			key := it.Key()
			contents[string(key[len(prefix):])] = string(it.Value())
		}
		return nil
	})
	return contents, err
}

func (s *BadgerStore) replaceCollectionVectors(collectionID string, vectors map[string][]float32, dim int, model string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	err := s.Update(func(tx KVTxn) error {
		for id, vec := range vectors {
			key := []byte(fmt.Sprintf("%s%s:%s", embVecPrefix, collectionID, id))
			if err := tx.Set(key, vectorToBytes(vec)); err != nil {
				return err
			}
		}
		if err := setDimTxn(tx, embeddingDimKey(collectionID), dim); err != nil {
			return err
		}
		if err := setModelTxn(tx, embeddingModelKey(collectionID), model); err != nil {
			return err
		}
		if err := tx.Delete([]byte(idxSnapshotPrefix + collectionID)); err != nil {
			return err
		}
		return tx.Delete(idxSnapshotDimKey(collectionID))
	})
	if err != nil {
		return err
	}
	return s.rebuildCollectionIndexLocked(collectionID, dim)
}

func (s *BadgerStore) replaceMemoryVectors(bucketID string, vectors map[string][]float32, dim int, model string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	err := s.Update(func(tx KVTxn) error {
		for id, vec := range vectors {
			key := []byte(fmt.Sprintf("%s%s:%s", memVecPrefix, bucketID, id))
			if err := tx.Set(key, vectorToBytes(vec)); err != nil {
				return err
			}
		}
		if err := setDimTxn(tx, memoryDimKey(bucketID), dim); err != nil {
			return err
		}
		return setModelTxn(tx, memoryModelKey(bucketID), model)
	})
	if err != nil {
		return err
	}
	return s.rebuildMemoryIndexLocked(bucketID, dim)
}

// rebuildCollectionIndexLocked rebuilds the in-memory index from stored vectors
// matching dim, skipping any left over from a previous dimension. The caller
// must hold s.mu.
func (s *BadgerStore) rebuildCollectionIndexLocked(collectionID string, dim int) error {
	delete(s.indexes, collectionID)
	idx := s.newIndex()
	if idx == nil {
		return nil
	}
	vectors, err := s.ReadVectors(collectionID)
	if err != nil {
		return err
	}
	for embID, vec := range vectors {
		if dim > 0 && len(vec) != dim {
			continue
		}
		idx.Insert(vec, embID)
	}
	ensureTrainedIndex(idx)
	s.indexes[collectionID] = idx
	return nil
}

// rebuildMemoryIndexLocked rebuilds the in-memory bucket index from stored
// vectors matching dim. The caller must hold s.mu.
func (s *BadgerStore) rebuildMemoryIndexLocked(bucketID string, dim int) error {
	delete(s.memoryIndexes, bucketID)
	idx := s.newIndex()
	if idx == nil {
		return nil
	}
	vectors, err := s.readMemoryVectors(context.Background(), bucketID)
	if err != nil {
		return err
	}
	indexed := 0
	for id, vec := range vectors {
		if dim > 0 && len(vec) != dim {
			continue
		}
		idx.Insert(vec, id)
		indexed++
	}
	if indexed == 0 {
		return nil
	}
	ensureTrainedIndex(idx)
	s.memoryIndexes[bucketID] = idx
	return nil
}

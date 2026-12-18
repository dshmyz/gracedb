package gracedb

import (
	"context"

	"github.com/dshmyz/gracedb/pkg/types"
)

// ReembedCollection regenerates vectors for every embedding with stored content
// in the named collection using the configured embedder, updates the
// collection's recorded dimension and rebuilds its vector index. Embeddings
// without content are skipped and reported in the result.
func (db *DB) ReembedCollection(collectionName string) (*types.ReembedResult, error) {
	return db.ReembedCollectionWithOptions(collectionName, nil)
}

// ReembedCollectionWithOptions is ReembedCollection with cancellation, batch
// size and progress control. A nil opts uses the defaults.
func (db *DB) ReembedCollectionWithOptions(collectionName string, opts *types.ReembedOptions) (*types.ReembedResult, error) {
	if db.getEmbedder() == nil {
		return nil, types.ErrEmbedderNotConfigured
	}
	return db.store_.ReembedCollectionWithOptions(collectionName, db.embedBatchChecked, opts)
}

// ReembedMemoryBucket regenerates vectors for every memory with stored content
// in the given bucket ID (e.g. "memory:user:u1:default") using the configured
// embedder, updates the bucket's recorded dimension and rebuilds its in-memory
// vector index.
func (db *DB) ReembedMemoryBucket(bucketID string) (*types.ReembedResult, error) {
	return db.ReembedMemoryBucketWithOptions(bucketID, nil)
}

// ReembedMemoryBucketWithOptions is ReembedMemoryBucket with cancellation,
// batch size and progress control. A nil opts uses the defaults.
func (db *DB) ReembedMemoryBucketWithOptions(bucketID string, opts *types.ReembedOptions) (*types.ReembedResult, error) {
	if db.getEmbedder() == nil {
		return nil, types.ErrEmbedderNotConfigured
	}
	return db.store_.ReembedMemoryBucketWithOptions(bucketID, db.embedBatchChecked, opts)
}

// ReembedAll re-embeds all collections and all memory buckets that have stored
// content using the configured embedder. It returns the summed counts.
func (db *DB) ReembedAll() (*types.ReembedResult, error) {
	return db.ReembedAllWithOptions(nil)
}

// ReembedAllWithOptions is ReembedAll with cancellation, batch size and
// progress control. Progress is reported per scope ("collection:<name>" or a
// memory bucket ID). A nil opts uses the defaults.
func (db *DB) ReembedAllWithOptions(opts *types.ReembedOptions) (*types.ReembedResult, error) {
	if db.getEmbedder() == nil {
		return nil, types.ErrEmbedderNotConfigured
	}
	if opts != nil && opts.Context != nil && opts.Context.Err() != nil {
		return nil, opts.Context.Err()
	}

	total := &types.ReembedResult{}
	add := func(res *types.ReembedResult) {
		total.Total += res.Total
		total.Migrated += res.Migrated
		total.Skipped += res.Skipped
		if res.Dimension != 0 {
			total.Dimension = res.Dimension
		}
		if res.Model != "" {
			total.Model = res.Model
		}
	}
	ctx := context.Background()
	if opts != nil && opts.Context != nil {
		ctx = opts.Context
	}

	collections, err := db.store_.ListCollections()
	if err != nil {
		return nil, err
	}
	for _, coll := range collections {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		res, err := db.store_.ReembedCollectionWithOptions(coll.Name, db.embedBatchChecked, opts)
		if err != nil {
			return nil, err
		}
		add(res)
	}

	buckets, err := db.store_.EnumMemoryBuckets()
	if err != nil {
		return nil, err
	}
	for _, bucket := range buckets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		res, err := db.store_.ReembedMemoryBucketWithOptions(bucket, db.embedBatchChecked, opts)
		if err != nil {
			return nil, err
		}
		add(res)
	}

	if total.Migrated == 0 {
		total.Dimension = 0
		total.Model = ""
	}
	return total, nil
}

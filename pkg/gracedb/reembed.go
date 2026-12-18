package gracedb

import "github.com/dshmyz/gracedb/pkg/types"

// ReembedCollection regenerates vectors for every embedding with stored content
// in the named collection using the configured embedder, updates the
// collection's recorded dimension and rebuilds its vector index. Embeddings
// without content are skipped and reported in the result.
func (db *DB) ReembedCollection(collectionName string) (*types.ReembedResult, error) {
	if db.getEmbedder() == nil {
		return nil, types.ErrEmbedderNotConfigured
	}
	return db.store_.ReembedCollection(collectionName, db.embedBatchChecked)
}

// ReembedMemoryBucket regenerates vectors for every memory with stored content
// in the given bucket ID (e.g. "memory:user:u1:default") using the configured
// embedder, updates the bucket's recorded dimension and rebuilds its in-memory
// vector index.
func (db *DB) ReembedMemoryBucket(bucketID string) (*types.ReembedResult, error) {
	if db.getEmbedder() == nil {
		return nil, types.ErrEmbedderNotConfigured
	}
	return db.store_.ReembedMemoryBucket(bucketID, db.embedBatchChecked)
}

// ReembedAll re-embeds all collections and all memory buckets that have stored
// content using the configured embedder. It returns the summed counts.
func (db *DB) ReembedAll() (*types.ReembedResult, error) {
	if db.getEmbedder() == nil {
		return nil, types.ErrEmbedderNotConfigured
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

	collections, err := db.store_.ListCollections()
	if err != nil {
		return nil, err
	}
	for _, coll := range collections {
		res, err := db.store_.ReembedCollection(coll.Name, db.embedBatchChecked)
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
		res, err := db.store_.ReembedMemoryBucket(bucket, db.embedBatchChecked)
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

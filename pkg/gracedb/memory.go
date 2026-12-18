package gracedb

import (
	"context"
	"fmt"

	"github.com/dshmyz/gracedb/pkg/store"
	"github.com/dshmyz/gracedb/pkg/types"
)

// SaveMemory stores a memory record with scope/namespace bucketing.
func (db *DB) SaveMemory(req types.MemorySaveRequest) (*types.MemoryRecord, error) {
	if e := db.getEmbedder(); e != nil {
		vec, err := e.Embed(context.Background(), req.Content)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", types.ErrEmbedderNotConfigured, err)
		}
		if err := db.checkEmbedding(vec); err != nil {
			return nil, err
		}
		req.Vector = vec
	}
	return db.store_.SaveMemory(req)
}

// GetMemory fetches a memory record by ID.
func (db *DB) GetMemory(memoryID string) (*types.MemoryRecord, error) {
	return db.store_.GetMemory(memoryID)
}

// UpdateMemory updates a memory record.
func (db *DB) UpdateMemory(req types.MemoryUpdateRequest) (*types.MemoryRecord, error) {
	if e := db.getEmbedder(); e != nil && req.Content != nil {
		vec, err := e.Embed(context.Background(), *req.Content)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", types.ErrEmbedderNotConfigured, err)
		}
		if err := db.checkEmbedding(vec); err != nil {
			return nil, err
		}
		req.Vector = vec
	}
	return db.store_.UpdateMemory(req)
}

// DeleteMemory removes a memory record by ID.
func (db *DB) DeleteMemory(memoryID string) error {
	return db.store_.DeleteMemory(memoryID)
}

// SearchMemory searches memories in a resolved bucket.
func (db *DB) SearchMemory(req types.MemorySearchRequest) (*types.MemorySearchResponse, error) {
	if e := db.getEmbedder(); e != nil && req.Query != "" {
		vec, err := e.Embed(context.Background(), req.Query)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", types.ErrEmbedderNotConfigured, err)
		}
		if err := db.checkEmbedding(vec); err != nil {
			return nil, err
		}
		req.QueryVector = vec
	}
	return db.store_.SearchMemory(req)
}

// SetMemoryStrengthConfig re-tunes the memory strength (forgetting) curve on the
// live database, taking effect immediately for all subsequent memory scoring.
// A nil cfg restores the default curve. Safe to call concurrently with reads.
func (db *DB) SetMemoryStrengthConfig(sc *types.StrengthConfig) {
	db.store_.SetMemoryStrengthConfig(sc)
}

// ArchiveWeakMemoriesUser archives weak, long-idle memories in a user
// scope:namespace bucket. It marks candidates Archived (soft delete) so they no
// longer surface in normal retrieval unless IncludeArchived is set. Returns the
// number of memories whose archival state changed. It is idempotent. Options:
//   - StrengthThreshold: memories with Strength strictly below this are weak.
//     Zero uses the store-side default (0.4).
//   - MaxIdle: memories idle longer than this qualify. Zero means any positive
//     idle qualifies.
func (db *DB) ArchiveWeakMemoriesUser(userID, namespace string, opts store.ArchiveOptions) (int, error) {
	bucketID := "memory:user:" + userID + ":" + namespace
	return db.store_.ArchiveWeakMemories(bucketID, opts)
}

// EnumMemoryBuckets returns every memory bucket that currently holds at least
// one memory (deduplicated, across all scopes/users/namespaces). Together with
// ArchiveWeakMemoriesUser / the store-level archive primitive this lets a caller
// enumerate what exists and maintain it, e.g. loop over the returned bucket IDs
// to archive each one. Order is unspecified.
func (db *DB) EnumMemoryBuckets() ([]string, error) {
	return db.store_.EnumMemoryBuckets()
}

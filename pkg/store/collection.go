package store

import (
	"fmt"
	"time"

	"github.com/dshmyz/gracedb/pkg/types"
	"github.com/google/uuid"
)

const (
	colPrefix    = "col:"
	colIdxPrefix = "col:_idx:"
)

// CreateCollection creates a new collection.
func (s *BadgerStore) CreateCollection(name string) (*types.Collection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Check if already exists.
	existing, _ := s.GetCollection(name)
	if existing != nil {
		return nil, types.ErrCollectionExists
	}

	now := time.Now()
	coll := &types.Collection{
		ID:        uuid.New().String(),
		Name:      name,
		CreatedAt: now,
	}

	err := s.Update(func(tx KVTxn) error {
		data, err := marshal(coll)
		if err != nil {
			return err
		}
		if err := tx.Set([]byte(colPrefix+name), data); err != nil {
			return err
		}
		return tx.Set([]byte(colIdxPrefix+coll.ID), []byte(name))
	})
	if err != nil {
		return nil, err
	}
	return coll, nil
}

// GetCollection retrieves a collection by name.
func (s *BadgerStore) GetCollection(name string) (*types.Collection, error) {
	var coll *types.Collection
	err := s.View(func(tx KVTxn) error {
		val, err := tx.Get([]byte(colPrefix + name))
		if err != nil {
			return toNotFound(err)
		}
		coll = &types.Collection{}
		return unmarshal(val, coll)
	})
	return coll, err
}

// GetCollectionByID retrieves a collection by its ID.
func (s *BadgerStore) GetCollectionByID(id string) (*types.Collection, error) {
	var name string
	err := s.View(func(tx KVTxn) error {
		val, err := tx.Get([]byte(colIdxPrefix + id))
		if err != nil {
			return toNotFound(err)
		}
		name = string(val)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetCollection(name)
}

// ListCollections returns all collections.
func (s *BadgerStore) ListCollections() ([]*types.Collection, error) {
	var result []*types.Collection
	err := s.View(func(tx KVTxn) error {
		it := tx.NewIterator([]byte(colPrefix))
		defer it.Close()
		idxPrefix := []byte(colIdxPrefix)
		for ; it.Valid(); it.Next() {
			key := it.Key()
			// Skip col:_idx:* entries.
			if len(key) >= len(idxPrefix) && string(key[:len(idxPrefix)]) == colIdxPrefix {
				continue
			}
			coll := &types.Collection{}
			if err := unmarshal(it.Value(), coll); err != nil {
				return err
			}
			result = append(result, coll)
		}
		return nil
	})
	return result, err
}

// DeleteCollection deletes a collection and all associated data.
func (s *BadgerStore) DeleteCollection(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	coll, err := s.GetCollection(name)
	if err != nil {
		return err
	}

	if err := s.Update(func(tx KVTxn) error {
		prefixes := [][]byte{
			[]byte(fmt.Sprintf("emb:%s:", coll.ID)),
			[]byte(fmt.Sprintf("emb:vec:%s:", coll.ID)),
			[]byte(fmt.Sprintf("emb:content:%s:", coll.ID)),
			[]byte(fmt.Sprintf("idx:snapshot:%s", coll.ID)),
			[]byte(knowPrefix + coll.ID + ":"),
			[]byte(knowChunkPrefix + coll.ID + ":"),
		}

		for _, prefix := range prefixes {
			it := tx.NewIterator(prefix)
			defer it.Close()
			for ; it.Valid(); it.Next() {
				key := it.Key()
				if err := tx.Delete(key); err != nil {
					return err
				}
			}
		}

		// FTS keys are fts:{token}:{collectionID}:{embID}, scan fts: prefix and filter by collectionID.
		if err := deleteFTSCollection(tx, coll.ID); err != nil {
			return err
		}
		if err := deleteKnowledgeCollectionFTSTxn(tx, coll.ID); err != nil {
			return err
		}

		tx.Delete([]byte(colPrefix + name))
		tx.Delete(embeddingDimKey(coll.ID))
		tx.Delete(embeddingModelKey(coll.ID))
		tx.Delete(idxSnapshotDimKey(coll.ID))
		tx.Delete(idxSnapshotEpochKey(coll.ID))
		tx.Delete(collectionIndexEpochKey(coll.ID))
		return tx.Delete([]byte(colIdxPrefix + coll.ID))
	}); err != nil {
		return err
	}
	s.idxManager.Delete(collectionIndexKey(coll.ID))
	return nil
}

func toNotFound(err error) error {
	if err == ErrKVNotFound {
		return types.ErrNotFound
	}
	return err
}

// deleteFTSCollection removes all FTS entries for a given collectionID.
// FTS keys are fts:{token}:{collectionID}:{embID}, so we scan fts: prefix and match.
func deleteFTSCollection(tx KVTxn, collectionID string) error {
	it := tx.NewIterator([]byte(ftsPrefix))
	defer it.Close()
	collector := ":" + collectionID + ":"
	for ; it.Valid(); it.Next() {
		key := it.Key()
		// Key format: fts:{token}:{collectionID}:{embID}
		// Check if key contains :collectionID: after the fts:{token} part.
		// Legacy knowledge keys (with a second suffix segment) are removed by
		// deleteKnowledgeCollectionFTSTxn instead.
		keyStr := string(key)
		if idx := indexAfterPrefix(key, collector); idx >= 0 && !isLegacyKnowledgeFTSKey(keyStr, collector) {
			k := make([]byte, len(key))
			copy(k, key)
			tx.Delete(k)
		}
	}
	return nil
}

// indexAfterPrefix checks if the key contains collector pattern after ftsPrefix.
func indexAfterPrefix(key []byte, collector string) int {
	if len(key) <= len(ftsPrefix) {
		return -1
	}
	// Skip ftsPrefix, find collector in remaining bytes.
	remaining := key[len(ftsPrefix):]
	idx := findBytes(remaining, collector)
	if idx < 0 {
		return -1
	}
	return idx + len(ftsPrefix)
}

func findBytes(haystack []byte, needle string) int {
	n := len(needle)
	for i := 0; i <= len(haystack)-n; i++ {
		if string(haystack[i:i+n]) == needle {
			return i
		}
	}
	return -1
}

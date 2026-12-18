package store

import (
	"encoding/binary"
	"fmt"

	"github.com/dshmyz/gracedb/pkg/types"
)

const (
	embDimPrefix   = "dim:emb:"
	memDimPrefix   = "dim:mem:"
	embModelPrefix = "model:emb:"
	memModelPrefix = "model:mem:"
)

// embeddingDimKey is the KV key that records the vector dimension of a
// collection's embeddings.
func embeddingDimKey(collectionID string) []byte {
	return []byte(embDimPrefix + collectionID)
}

// memoryDimKey is the KV key that records the vector dimension of a memory
// bucket's vectors.
func memoryDimKey(bucketID string) []byte {
	return []byte(memDimPrefix + bucketID)
}

// embeddingModelKey is the KV key that records the embedding model identifier
// of a collection's vectors.
func embeddingModelKey(collectionID string) []byte {
	return []byte(embModelPrefix + collectionID)
}

// memoryModelKey is the KV key that records the embedding model identifier of
// a memory bucket's vectors.
func memoryModelKey(bucketID string) []byte {
	return []byte(memModelPrefix + bucketID)
}

func encodeDim(dim int) []byte {
	buf := make([]byte, 4)
	binary.BigEndian.PutUint32(buf, uint32(dim))
	return buf
}

func decodeDim(data []byte) int {
	if len(data) < 4 {
		return 0
	}
	return int(binary.BigEndian.Uint32(data[:4]))
}

// getDimTxn returns the recorded dimension for key, or 0 when none is recorded.
func getDimTxn(tx KVTxn, key []byte) (int, error) {
	val, err := tx.Get(key)
	if err != nil {
		if err == ErrKVNotFound {
			return 0, nil
		}
		return 0, err
	}
	return decodeDim(val), nil
}

func checkDimMatch(recorded, got int) error {
	if recorded != 0 && recorded != got {
		return fmt.Errorf("%w: expected %d, got %d", types.ErrDimensionMismatch, recorded, got)
	}
	return nil
}

// storedVectorLen returns the vector length encoded in a stored vector value.
// Malformed values, including legacy zero-length vectors left by older update
// paths, report 0 so they are treated as absent.
func storedVectorLen(data []byte) int {
	if len(data) < 4 {
		return 0
	}
	n := int(binary.LittleEndian.Uint32(data[:4]))
	if n <= 0 || len(data) < 4+n*4 {
		return 0
	}
	return n
}

// inferVectorDimTxn returns the dimension of the first stored non-empty vector
// under prefix (e.g. "emb:vec:<collectionID>:"), or 0 when none exists. It lets
// databases written before dimension tracking existed detect mismatches from
// their stored vectors instead of silently mixing dimensions.
func inferVectorDimTxn(tx KVTxn, prefix []byte) (int, error) {
	it := tx.NewIterator(prefix)
	defer it.Close()
	for ; it.Valid(); it.Next() {
		if n := storedVectorLen(it.Value()); n > 0 {
			return n, nil
		}
	}
	return 0, nil
}

// collectionDim returns the recorded dimension for a collection, falling back
// to the dimension of its first stored vector, or 0 when the collection holds
// no vectors.
func (s *BadgerStore) collectionDim(collectionID string) (int, error) {
	var dim int
	err := s.View(func(tx KVTxn) error {
		recorded, err := getDimTxn(tx, embeddingDimKey(collectionID))
		if err != nil {
			return err
		}
		if recorded == 0 {
			recorded, err = inferVectorDimTxn(tx, []byte(fmt.Sprintf("%s%s:", embVecPrefix, collectionID)))
			if err != nil {
				return err
			}
		}
		dim = recorded
		return nil
	})
	return dim, err
}

// memoryBucketDim returns the recorded dimension for a memory bucket, falling
// back to the dimension of its first stored vector, or 0 when the bucket holds
// no vectors.
func (s *BadgerStore) memoryBucketDim(bucketID string) (int, error) {
	var dim int
	err := s.View(func(tx KVTxn) error {
		recorded, err := getDimTxn(tx, memoryDimKey(bucketID))
		if err != nil {
			return err
		}
		if recorded == 0 {
			recorded, err = inferVectorDimTxn(tx, []byte(fmt.Sprintf("%s%s:", memVecPrefix, bucketID)))
			if err != nil {
				return err
			}
		}
		dim = recorded
		return nil
	})
	return dim, err
}

// getModelTxn returns the recorded model identifier for key, or "" when none
// is recorded.
func getModelTxn(tx KVTxn, key []byte) (string, error) {
	val, err := tx.Get(key)
	if err != nil {
		if err == ErrKVNotFound {
			return "", nil
		}
		return "", err
	}
	return string(val), nil
}

// hasVectorsTxn reports whether any non-empty vector exists under prefix.
// Zero-length legacy vector values are ignored so they cannot make an empty
// vector space look populated.
func hasVectorsTxn(tx KVTxn, prefix []byte) bool {
	it := tx.NewIterator(prefix)
	defer it.Close()
	for ; it.Valid(); it.Next() {
		if storedVectorLen(it.Value()) > 0 {
			return true
		}
	}
	return false
}

func modelMismatch(recorded, got string) error {
	return fmt.Errorf("%w: expected %q, got %q", types.ErrModelMismatch, recorded, got)
}

// checkModelWriteTxn validates model against the model recorded at key and
// records it on first use. When model is empty, model tracking is disabled.
// Legacy data (vectors present but no recorded model) is rejected until it is
// migrated with the Reembed* APIs.
func checkModelWriteTxn(tx KVTxn, key []byte, model string, hasExistingVectors bool) error {
	if model == "" {
		return nil
	}
	recorded, err := getModelTxn(tx, key)
	if err != nil {
		return err
	}
	if recorded == "" {
		if hasExistingVectors {
			return fmt.Errorf("%w: existing vectors have no recorded model, current model %q; re-embed to migrate",
				types.ErrModelMismatch, model)
		}
		return tx.Set(key, []byte(model))
	}
	if recorded != model {
		return modelMismatch(recorded, model)
	}
	return nil
}

// validateModelTxn is the read-only counterpart of checkModelWriteTxn.
func validateModelTxn(tx KVTxn, key []byte, model string, hasExistingVectors bool) error {
	if model == "" {
		return nil
	}
	recorded, err := getModelTxn(tx, key)
	if err != nil {
		return err
	}
	if recorded == "" {
		if hasExistingVectors {
			return fmt.Errorf("%w: existing vectors have no recorded model, current model %q; re-embed to migrate",
				types.ErrModelMismatch, model)
		}
		return nil
	}
	if recorded != model {
		return modelMismatch(recorded, model)
	}
	return nil
}

// setModelTxn overwrites the recorded model identifier; an empty model removes
// the record. Used by re-embedding migrations.
func setModelTxn(tx KVTxn, key []byte, model string) error {
	if model == "" {
		return tx.Delete(key)
	}
	return tx.Set(key, []byte(model))
}

// checkDimTxn validates dim and model against the vector space recorded for a
// collection/bucket, recording them on first use. When no dimension is
// recorded yet but vectors already exist under inferPrefix, the dimension is
// inferred from them (covering data written before dimension tracking).
// Mismatches return types.ErrDimensionMismatch or types.ErrModelMismatch
// instead of silently mixing incompatible vectors.
func checkDimTxn(tx KVTxn, dimKey, modelKey, inferPrefix []byte, dim int, model string) error {
	recorded, err := getDimTxn(tx, dimKey)
	if err != nil {
		return err
	}
	if recorded == 0 {
		recorded, err = inferVectorDimTxn(tx, inferPrefix)
		if err != nil {
			return err
		}
		if recorded == 0 {
			if err := tx.Set(dimKey, encodeDim(dim)); err != nil {
				return err
			}
			return checkModelWriteTxn(tx, modelKey, model, false)
		}
		if err := tx.Set(dimKey, encodeDim(recorded)); err != nil {
			return err
		}
	}
	if err := checkDimMatch(recorded, dim); err != nil {
		return err
	}
	return checkModelWriteTxn(tx, modelKey, model, hasVectorsTxn(tx, inferPrefix))
}

// setDimTxn unconditionally overwrites the recorded dimension. It is used by
// re-embedding migrations, which intentionally change the dimension.
func setDimTxn(tx KVTxn, key []byte, dim int) error {
	return tx.Set(key, encodeDim(dim))
}

// validateDim checks a query vector's dimension and model against the vector
// space recorded at dimKey/modelKey, falling back to the dimension of the first
// stored vector under inferPrefix when nothing is recorded. Collections/buckets
// with no vectors accept any dimension/model.
func (s *BadgerStore) validateDim(dimKey, modelKey, inferPrefix []byte, dim int, model string) error {
	var recordedDim int
	var hasVectors bool
	var recordedModel string
	err := s.View(func(tx KVTxn) error {
		var err error
		recordedDim, err = getDimTxn(tx, dimKey)
		if err != nil {
			return err
		}
		if recordedDim == 0 {
			recordedDim, err = inferVectorDimTxn(tx, inferPrefix)
			if err != nil {
				return err
			}
		}
		hasVectors = hasVectorsTxn(tx, inferPrefix)
		recordedModel, err = getModelTxn(tx, modelKey)
		return err
	})
	if err != nil {
		return err
	}
	if err := checkDimMatch(recordedDim, dim); err != nil {
		return err
	}
	if model == "" {
		return nil
	}
	if recordedModel == "" {
		if hasVectors {
			return fmt.Errorf("%w: existing vectors have no recorded model, current model %q; re-embed to migrate",
				types.ErrModelMismatch, model)
		}
		return nil
	}
	if recordedModel != model {
		return modelMismatch(recordedModel, model)
	}
	return nil
}

// clearCollectionDimIfEmptyTxn removes the collection's dimension record once
// no embeddings remain, so an emptied collection can start fresh with a new
// model dimension.
func clearCollectionDimIfEmptyTxn(tx KVTxn, collectionID string) error {
	prefix := []byte(fmt.Sprintf("%s%s:", embPrefix, collectionID))
	it := tx.NewIterator(prefix)
	defer it.Close()
	if it.Valid() {
		return nil
	}
	if err := tx.Delete(embeddingDimKey(collectionID)); err != nil {
		return err
	}
	return tx.Delete(embeddingModelKey(collectionID))
}

// clearMemoryDimIfEmptyTxn removes the memory bucket's dimension and model
// records once no memories remain in the bucket.
func clearMemoryDimIfEmptyTxn(tx KVTxn, bucketID string) error {
	prefix := []byte(fmt.Sprintf("%s%s:", memPrefix, bucketID))
	it := tx.NewIterator(prefix)
	defer it.Close()
	if it.Valid() {
		return nil
	}
	return clearMemoryVectorSpaceTxn(tx, bucketID)
}

// clearMemoryDimIfNoVectorsTxn removes the memory bucket's dimension and model
// records once no non-empty vectors remain, even if vectorless memories are
// still stored in the bucket.
func clearMemoryDimIfNoVectorsTxn(tx KVTxn, bucketID string) error {
	prefix := []byte(fmt.Sprintf("%s%s:", memVecPrefix, bucketID))
	if hasVectorsTxn(tx, prefix) {
		return nil
	}
	return clearMemoryVectorSpaceTxn(tx, bucketID)
}

func clearMemoryVectorSpaceTxn(tx KVTxn, bucketID string) error {
	if err := tx.Delete(memoryDimKey(bucketID)); err != nil {
		return err
	}
	return tx.Delete(memoryModelKey(bucketID))
}

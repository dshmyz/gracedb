package store

import (
	"encoding/binary"
	"fmt"

	"github.com/dshmyz/gracedb/pkg/types"
)

const (
	embDimPrefix = "dim:emb:"
	memDimPrefix = "dim:mem:"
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

// inferVectorDimTxn returns the dimension of the first stored vector under
// prefix (e.g. "emb:vec:<collectionID>:"), or 0 when none exists. It lets
// databases written before dimension tracking existed detect mismatches from
// their stored vectors instead of silently mixing dimensions.
func inferVectorDimTxn(tx KVTxn, prefix []byte) (int, error) {
	it := tx.NewIterator(prefix)
	defer it.Close()
	if !it.Valid() {
		return 0, nil
	}
	return len(bytesToVector(it.Value())), nil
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

// checkDimTxn validates dim against the dimension recorded at key, recording it
// on first use. When no dimension is recorded yet but vectors already exist
// under inferPrefix, the dimension is inferred from them (covering data written
// before dimension tracking). Mismatches return types.ErrDimensionMismatch
// instead of silently mixing incompatible vectors.
func checkDimTxn(tx KVTxn, key []byte, dim int, inferPrefix []byte) error {
	recorded, err := getDimTxn(tx, key)
	if err != nil {
		return err
	}
	if recorded == 0 {
		recorded, err = inferVectorDimTxn(tx, inferPrefix)
		if err != nil {
			return err
		}
		if recorded == 0 {
			return tx.Set(key, encodeDim(dim))
		}
		if err := tx.Set(key, encodeDim(recorded)); err != nil {
			return err
		}
	}
	return checkDimMatch(recorded, dim)
}

// setDimTxn unconditionally overwrites the recorded dimension. It is used by
// re-embedding migrations, which intentionally change the dimension.
func setDimTxn(tx KVTxn, key []byte, dim int) error {
	return tx.Set(key, encodeDim(dim))
}

// validateDim checks a query vector's dimension against the recorded dimension
// at key, falling back to the dimension of the first stored vector under
// inferPrefix when nothing is recorded. Collections/buckets with no vectors
// accept any dimension.
func (s *BadgerStore) validateDim(key, inferPrefix []byte, dim int) error {
	var recorded int
	err := s.View(func(tx KVTxn) error {
		var err error
		recorded, err = getDimTxn(tx, key)
		if err != nil {
			return err
		}
		if recorded == 0 {
			recorded, err = inferVectorDimTxn(tx, inferPrefix)
		}
		return err
	})
	if err != nil {
		return err
	}
	return checkDimMatch(recorded, dim)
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
	return tx.Delete(embeddingDimKey(collectionID))
}

// clearMemoryDimIfEmptyTxn removes the memory bucket's dimension record once
// no memories remain in the bucket.
func clearMemoryDimIfEmptyTxn(tx KVTxn, bucketID string) error {
	prefix := []byte(fmt.Sprintf("%s%s:", memPrefix, bucketID))
	it := tx.NewIterator(prefix)
	defer it.Close()
	if it.Valid() {
		return nil
	}
	return tx.Delete(memoryDimKey(bucketID))
}

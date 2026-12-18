package store

import (
	"encoding/binary"
	"fmt"
)

// idxEpochPrefix tracks a per-collection vector mutation epoch. Every write or
// delete of a stored vector advances it in the same transaction as the vector
// change. Index snapshots record the epoch they were taken at, so a snapshot
// built before later mutations can be detected and discarded on load.
const idxEpochPrefix = "idx:epoch:"

// idxSnapshotEpochPrefix stores the vector epoch an index snapshot was taken at.
const idxSnapshotEpochPrefix = "idx:snapshot:epoch:"

func collectionIndexEpochKey(collectionID string) []byte {
	return []byte(idxEpochPrefix + collectionID)
}

func idxSnapshotEpochKey(collectionID string) []byte {
	return []byte(idxSnapshotEpochPrefix + collectionID)
}

func encodeEpoch(epoch uint64) []byte {
	buf := make([]byte, 8)
	binary.BigEndian.PutUint64(buf, epoch)
	return buf
}

func decodeEpoch(data []byte) (uint64, error) {
	if len(data) != 8 {
		return 0, fmt.Errorf("invalid epoch length %d", len(data))
	}
	return binary.BigEndian.Uint64(data), nil
}

// collectionIndexEpochTxn returns the current vector epoch for a collection,
// or 0 when no mutation has been recorded yet.
func collectionIndexEpochTxn(tx KVTxn, collectionID string) (uint64, error) {
	val, err := tx.Get(collectionIndexEpochKey(collectionID))
	if err != nil {
		if err == ErrKVNotFound {
			return 0, nil
		}
		return 0, err
	}
	return decodeEpoch(val)
}

// bumpIndexEpochTxn advances the collection's vector epoch by one. It must run
// inside the same transaction as the vector mutation it records.
func bumpIndexEpochTxn(tx KVTxn, collectionID string) error {
	epoch, err := collectionIndexEpochTxn(tx, collectionID)
	if err != nil {
		return err
	}
	return tx.Set(collectionIndexEpochKey(collectionID), encodeEpoch(epoch+1))
}

// indexSnapshotState is a consistent view of a persisted index snapshot and
// the collection's current vector epoch, read in one transaction so a
// concurrent SaveIndex cannot mix old snapshot bytes with a newer epoch.
type indexSnapshotState struct {
	exists       bool
	data         []byte
	dim          int
	hasDim       bool
	epoch        uint64
	hasEpoch     bool
	currentEpoch uint64
}

func (s *BadgerStore) loadIndexSnapshotState(collectionID string) (indexSnapshotState, error) {
	var st indexSnapshotState
	err := s.View(func(tx KVTxn) error {
		curEpoch, err := collectionIndexEpochTxn(tx, collectionID)
		if err != nil {
			return err
		}
		st.currentEpoch = curEpoch

		data, err := tx.Get([]byte(idxSnapshotPrefix + collectionID))
		if err != nil {
			if err == ErrKVNotFound {
				return nil
			}
			return err
		}
		st.exists = true
		st.data = data

		if val, err := tx.Get(idxSnapshotDimKey(collectionID)); err == nil {
			st.dim = decodeDim(val)
			st.hasDim = true
		} else if err != ErrKVNotFound {
			return err
		}
		if val, err := tx.Get(idxSnapshotEpochKey(collectionID)); err == nil {
			epoch, err := decodeEpoch(val)
			if err != nil {
				return err
			}
			st.epoch = epoch
			st.hasEpoch = true
		} else if err != ErrKVNotFound {
			return err
		}
		return nil
	})
	return st, err
}

func (s *BadgerStore) collectionIndexEpoch(collectionID string) (uint64, error) {
	var epoch uint64
	err := s.View(func(tx KVTxn) error {
		var err error
		epoch, err = collectionIndexEpochTxn(tx, collectionID)
		return err
	})
	return epoch, err
}

func (s *BadgerStore) loadIndexSnapshotEpoch(collectionID string) (uint64, error) {
	var epoch uint64
	err := s.View(func(tx KVTxn) error {
		val, err := tx.Get(idxSnapshotEpochKey(collectionID))
		if err != nil {
			return err
		}
		epoch, err = decodeEpoch(val)
		return err
	})
	return epoch, err
}

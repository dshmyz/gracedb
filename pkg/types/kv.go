package types

import (
	"errors"
	"io"
)

// ErrKVNotFound is returned by KVTxn.Get when a key is absent. Backends map
// their native "not found" signal (e.g. badger.ErrKeyNotFound) to this sentinel
// so callers are backend-agnostic.
var ErrKVNotFound = errors.New("kv: key not found")

// KVBackend abstracts an ordered key-value store with transactional semantics.
// It is the seam that lets graph, rdf and the main store run on any backend
// (badger today, a pure in-memory engine for tests and zero-dependency runs, a
// SQL/embedded backend later).
//
// Contract:
//   - Update runs fn inside an atomic read-write transaction; if fn returns an
//     error the whole transaction is rolled back and nothing is persisted.
//   - View runs fn inside a read-only transaction; calling Set/Delete there must
//     return an error. The backend must not persist anything from a View.
//   - Keys are compared in ascending []byte (lexicographic) order, and
//     iterators yield keys in that order.
//   - Close is idempotent and releases backend resources.
type KVBackend interface {
	// Update runs fn inside an atomic read-write transaction.
	Update(fn func(tx KVTxn) error) error
	// View runs fn inside a read-only transaction.
	View(fn func(tx KVTxn) error) error

	// Backup streams a consistent snapshot to w.
	Backup(w io.Writer) error
	// Restore loads a snapshot previously written by Backup, merging into the
	// existing data.
	Restore(r io.Reader) error
	// Sync flushes durable storage. No-op for in-memory backends.
	Sync() error

	// Close releases backend resources. Safe to call multiple times.
	Close() error
}

// KVTxn is a single transactional handle handed to Update/View callbacks.
type KVTxn interface {
	// Get returns the value for key, or ErrKVNotFound if absent.
	Get(key []byte) ([]byte, error)
	// Set writes key/value. In a View (read-only) transaction this must error.
	Set(key, value []byte) error
	// Delete removes key. Deleting an absent key is a no-op (must not error).
	Delete(key []byte) error

	// NewIterator returns an iterator over keys >= start, ascending. The start
	// prefix stands in for a ranged seek: iterate while the key still has the
	// start prefix (or employ the iterator's Prefix options) to scope a scan.
	NewIterator(start []byte) KVIterator
}

// KVIterator iterates keys in ascending order.
type KVIterator interface {
	// Close releases any resources held by the iterator. Callers must Close an
	// iterator before the owning transaction ends; failing to do so is an error
	// on backend implementations that require it (e.g. badger panics).
	Close()
	// Valid reports whether the current position holds an entry.
	Valid() bool
	// Next advances to the following key.
	Next()
	// Key returns the current key (valid only while Valid()).
	Key() []byte
	// Value returns the current value (valid only while Valid()).
	Value() []byte
}

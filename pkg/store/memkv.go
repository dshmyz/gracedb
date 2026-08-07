package store

import (
	"errors"
	"io"
	"sort"
	"strings"
	"sync"
)

// Ensure memkv satisfies KVBackend at compile time.
var _ KVBackend = (*memkv)(nil)

// errReadOnly is returned by Set/Delete inside a read-only (View) transaction.
var errReadOnly = errors.New("kv: cannot write in a read-only transaction")

// memkv is a pure in-memory KVBackend used to prove that the KVBackend
// abstraction fully decouples the storage layer from Badger. It honours the
// same transactional and ordered-iteration contract as badgerKV: Update is
// atomic with rollback on error, View is read-only (Set/Delete error), and
// keys iterate in ascending byte order scoped to a prefix. It intentionally
// has no dependencies beyond the standard library, so it doubles as a
// zero-cost backend for tests and ephemeral runs. Data is lost on Close.
type memkv struct {
	mu        sync.RWMutex
	committed *memStore
}

// memStore is an immutable committed snapshot: a map of key → value plus the
// keys kept in ascending (lexicographic) order for O(log n) prefix positioning
// and stable iteration. Only ever read once published; write transactions build
// a fresh copy and swap it in atomically.
type memStore struct {
	keys   []string
	values map[string][]byte
}

// newMemKV creates an empty in-memory KVBackend.
func newMemKV() *memkv {
	return &memkv{
		committed: &memStore{values: make(map[string][]byte)},
	}
}

// NewMemKV returns a fresh in-memory KVBackend. It implements the same
// transactional and ordered-iteration contract as the default badger backend
// but holds everything in memory (lost on Close), has no persistent footprint,
// and pulls in no extra dependencies. It is useful for ephemeral runs and to
// exercise the full graph/rdf/store stack on a non-badger engine.
func NewMemKV() KVBackend { return newMemKV() }

// Update clones the committed snapshot, runs fn against the working copy, and
// atomically publishes it only if fn succeeds; otherwise the change is rolled
// back and committed is untouched.
func (m *memkv) Update(fn func(tx KVTxn) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	c := m.committed
	w := &memStore{
		keys:   append([]string(nil), c.keys...),
		values: make(map[string][]byte, len(c.values)),
	}
	for k, v := range c.values {
		w.values[k] = v
	}

	if err := fn(memTxn{store: w}); err != nil {
		return err // rollback: working copy discarded, committed unchanged
	}
	m.committed = w
	return nil
}

// View runs fn against the current committed snapshot, read-only.
func (m *memkv) View(fn func(tx KVTxn) error) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return fn(memTxn{store: m.committed, readOnly: true})
}

// Backup streams the committed snapshot in the shared protocol-agnostic format.
func (m *memkv) Backup(w io.Writer) error {
	m.mu.RLock()
	defer m.mu.RUnlock()

	entries := make([]kvEntry, 0, len(m.committed.keys))
	for _, k := range m.committed.keys {
		entries = append(entries, kvEntry{key: []byte(k), value: m.committed.values[k]})
	}
	return writeKVSnapshot(w, entries)
}

// Restore merges a snapshot produced by Backup (same format as badgerKV) into
// the store, replacing existing data with the dumped entries.
func (m *memkv) Restore(r io.Reader) error {
	entries, err := readKVSnapshot(r)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	ns := &memStore{values: make(map[string][]byte, len(entries))}
	for _, e := range entries {
		k := string(e.key)
		if _, ok := ns.values[k]; !ok {
			ns.keys = append(ns.keys, k)
		}
		ns.values[k] = e.value
	}
	// Keys arrive sorted from the snapshot; sort defensively regardless.
	sort.Strings(ns.keys)
	m.committed = ns
	return nil
}

// Sync is a no-op for an in-memory backend (nothing to flush).
func (m *memkv) Sync() error { return nil }

// Close releases held resources; a no-op here (data is already in memory).
func (m *memkv) Close() error { return nil }

// memTxn is a transactional handle over a memStore. readOnly is set for View so
// that Set/Delete are rejected, mirroring badger's read-only behavior.
type memTxn struct {
	store    *memStore
	readOnly bool
}

func (t memTxn) Get(key []byte) ([]byte, error) {
	v, ok := t.store.values[string(key)]
	if !ok {
		return nil, ErrKVNotFound
	}
	return v, nil
}

func (t memTxn) Set(key, value []byte) error {
	if t.readOnly {
		return errReadOnly
	}
	k := string(key)
	if _, ok := t.store.values[k]; !ok {
		// New key: keep the ascending-order invariant (existing insertion via
		// sort.Search).
		i := sort.SearchStrings(t.store.keys, k)
		t.store.keys = append(t.store.keys, "")
		copy(t.store.keys[i+1:], t.store.keys[i:])
		t.store.keys[i] = k
	}
	t.store.values[k] = append([]byte(nil), value...)
	return nil
}

func (t memTxn) Delete(key []byte) error {
	if t.readOnly {
		return errReadOnly
	}
	k := string(key)
	if _, ok := t.store.values[k]; !ok {
		return nil // deleting an absent key is a no-op
	}
	delete(t.store.values, k)
	i := sort.SearchStrings(t.store.keys, k)
	t.store.keys = append(t.store.keys[:i], t.store.keys[i+1:]...)
	return nil
}

// NewIterator returns an iterator positioned at the first key >= start that has
// start as a prefix (empty start = full scan). Callers drive it with
// for ; it.Valid(); it.Next() and stop when the prefix no longer matches.
func (t memTxn) NewIterator(start []byte) KVIterator {
	prefix := string(start)
	idx := 0
	if prefix != "" {
		// Keys sharing the prefix form a contiguous ascending block starting at
		// the first key >= prefix, so binary-search for that position.
		idx = sort.SearchStrings(t.store.keys, prefix)
	}
	return &memIter{keys: t.store.keys, values: t.store.values, prefix: prefix, idx: idx}
}

// memIter iterates the store's keys in ascending order, scoped to a prefix.
type memIter struct {
	keys   []string
	values map[string][]byte
	prefix string
	idx    int
}

func (it *memIter) Close() {}

func (it *memIter) Valid() bool {
	return it.idx < len(it.keys) && strings.HasPrefix(it.keys[it.idx], it.prefix)
}

func (it *memIter) Next() { it.idx++ }

func (it *memIter) Key() []byte { return []byte(it.keys[it.idx]) }

func (it *memIter) Value() []byte { return it.values[it.keys[it.idx]] }

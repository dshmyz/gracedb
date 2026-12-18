package store

import (
	"context"
	"errors"
	"sync"

	"github.com/dshmyz/gracedb/pkg/index"
)

// indexKind distinguishes collection indexes from memory bucket indexes so
// both share one lifecycle manager and key space.
type indexKind uint8

const (
	collectionIndexKind indexKind = iota + 1
	memoryIndexKind
)

type indexKey struct {
	kind indexKind
	id   string
}

func collectionIndexKey(collectionID string) indexKey {
	return indexKey{kind: collectionIndexKind, id: collectionID}
}

func memoryIndexKey(bucketID string) indexKey {
	return indexKey{kind: memoryIndexKind, id: bucketID}
}

type indexState uint8

const (
	indexCold indexState = iota
	indexLoading
	indexReady
	indexFailed
)

// managedIndex is the lifecycle record for one collection or memory bucket.
// Invariants: idx is either nil or a complete index over all persisted vectors
// captured at gen; it is only mutated while gen is bumped, and readers only use
// idx while it is non-nil.
type managedIndex struct {
	mu      sync.RWMutex
	state   indexState
	idx     index.Index
	loading bool
	done    chan struct{}
	loadErr error
	gen     uint64
}

type indexLoader func(ctx context.Context, key indexKey) (index.Index, error)

const maxIndexBuildRetries = 3

var errIndexBuildInvalidated = errors.New("index build kept being invalidated by concurrent writes")

// indexManager is the single owner of all in-memory vector indexes. Loads are
// single-flight per key, builds happen off the entry lock, and results are
// published by atomic swap only if no mutation happened while building.
type indexManager struct {
	mu      sync.Mutex
	entries map[indexKey]*managedIndex
	load    indexLoader
}

func newIndexManager(load indexLoader) *indexManager {
	return &indexManager{
		entries: make(map[indexKey]*managedIndex),
		load:    load,
	}
}

func (m *indexManager) getOrCreate(key indexKey) *managedIndex {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[key]
	if !ok {
		e = &managedIndex{state: indexCold}
		m.entries[key] = e
	}
	return e
}

func (m *indexManager) lookup(key indexKey) *managedIndex {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.entries[key]
}

// withReady runs fn against a ready index. minLen filters out empty indexes
// when callers need a usable index (search) rather than merely a cached one.
func (m *indexManager) withReady(key indexKey, minLen int, fn func(index.Index) error) (bool, error) {
	e := m.lookup(key)
	if e == nil {
		return false, nil
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.idx == nil || e.idx.Len() < minLen {
		return false, nil
	}
	if err := fn(e.idx); err != nil {
		return true, err
	}
	return true, nil
}

// Search runs query against the ready index if it has at least one vector.
// When fullFetch is true the search requests all resident vectors (used when
// filters must be applied before truncation).
func (m *indexManager) Search(key indexKey, query []float32, topK int, fullFetch bool) ([]index.SearchResult, bool, error) {
	var results []index.SearchResult
	used, err := m.withReady(key, 1, func(idx index.Index) error {
		fetchK := topK
		if fullFetch {
			fetchK = idx.Len()
		}
		var searchErr error
		results, searchErr = idx.Search(query, fetchK)
		return searchErr
	})
	return results, used, err
}

// Ensure lazily builds a complete index for key when none is resident.
func (m *indexManager) Ensure(ctx context.Context, key indexKey) error {
	return m.ensureLoaded(ctx, key, false)
}

// Reload force-builds a fresh complete index and atomically swaps it in. Any
// previously ready index stays usable while the new one is being built.
func (m *indexManager) Reload(ctx context.Context, key indexKey) error {
	return m.ensureLoaded(ctx, key, true)
}

func (m *indexManager) ensureLoaded(ctx context.Context, key indexKey, force bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		e := m.getOrCreate(key)
		e.mu.Lock()
		if !force && e.idx != nil {
			e.mu.Unlock()
			return nil
		}
		if e.loading {
			done := e.done
			e.mu.Unlock()
			select {
			case <-done:
				e.mu.Lock()
				err := e.loadErr
				ready := e.idx != nil
				e.mu.Unlock()
				if err != nil {
					return err
				}
				if ready {
					return nil
				}
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		e.loading = true
		e.loadErr = nil
		e.done = make(chan struct{})
		if e.idx == nil {
			e.state = indexLoading
		}
		e.mu.Unlock()

		var finalErr error
		for attempt := 0; attempt <= maxIndexBuildRetries; attempt++ {
			e.mu.RLock()
			buildGen := e.gen
			e.mu.RUnlock()

			built, loadErr := m.load(ctx, key)
			if loadErr != nil {
				finalErr = loadErr
				break
			}

			m.mu.Lock()
			current := m.entries[key]
			e.mu.Lock()
			if current != e {
				// Deleted or replaced while building: discard the result.
				e.loading = false
				e.loadErr = nil
				if e.idx == nil {
					e.state = indexCold
				}
				close(e.done)
				e.mu.Unlock()
				m.mu.Unlock()
				return nil
			}
			if e.gen != buildGen {
				e.mu.Unlock()
				m.mu.Unlock()
				if attempt == maxIndexBuildRetries {
					finalErr = errIndexBuildInvalidated
					break
				}
				if ctxErr := ctx.Err(); ctxErr != nil {
					finalErr = ctxErr
					break
				}
				continue
			}
			if built != nil {
				e.idx = built
				e.state = indexReady
			} else {
				e.idx = nil
				e.state = indexCold
			}
			e.loading = false
			e.loadErr = nil
			close(e.done)
			e.mu.Unlock()
			m.mu.Unlock()
			return nil
		}

		m.mu.Lock()
		current := m.entries[key]
		e.mu.Lock()
		e.loading = false
		e.loadErr = finalErr
		if current == e && e.idx != nil {
			e.state = indexReady
		} else if e.idx == nil {
			e.state = indexCold
			if current == e {
				e.state = indexFailed
			}
		}
		close(e.done)
		e.mu.Unlock()
		m.mu.Unlock()
		return finalErr
	}
}

// Upsert inserts or replaces one vector in a ready index and bumps the key's
// generation. On a cold key it only bumps the generation so an in-flight build
// retries from the persisted vectors; writes never create a partial index.
func (m *indexManager) Upsert(key indexKey, id string, vector []float32) {
	if len(vector) == 0 {
		return
	}
	e := m.lookup(key)
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.gen++
	if e.idx != nil {
		e.idx.RemoveVector(id)
		e.idx.Insert(vector, id)
		ensureTrainedIndex(e.idx)
	}
}

// UpsertBatch inserts or replaces multiple vectors in a ready index.
func (m *indexManager) UpsertBatch(key indexKey, ids []string, vectors [][]float32) {
	e := m.lookup(key)
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.gen++
	if e.idx == nil {
		return
	}
	n := len(ids)
	if len(vectors) < n {
		n = len(vectors)
	}
	for i := 0; i < n; i++ {
		if len(vectors[i]) == 0 {
			continue
		}
		e.idx.RemoveVector(ids[i])
		e.idx.Insert(vectors[i], ids[i])
	}
	ensureTrainedIndex(e.idx)
}

// Remove removes vectors from a ready index and bumps the generation.
func (m *indexManager) Remove(key indexKey, ids ...string) {
	e := m.lookup(key)
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.gen++
	if e.idx != nil {
		for _, id := range ids {
			e.idx.RemoveVector(id)
		}
	}
}

// Invalidate drops the resident index while keeping waiters on any in-flight
// build coordinated; the builder observes the generation bump and retries.
func (m *indexManager) Invalidate(key indexKey) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.entries[key]
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.gen++
	e.idx = nil
	e.loadErr = nil
	if e.loading {
		e.state = indexLoading
	} else {
		e.state = indexCold
	}
}

// Delete removes a key's lifecycle record entirely (collection deleted).
func (m *indexManager) Delete(key indexKey) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.entries[key]
	if e == nil {
		return
	}
	delete(m.entries, key)
	e.mu.Lock()
	e.gen++
	e.idx = nil
	e.loadErr = nil
	if !e.loading {
		e.state = indexCold
	}
	e.mu.Unlock()
}

// Clear drops every resident index (restore or full invalidation). In-flight
// builders observe that their entry is no longer current and discard results.
func (m *indexManager) Clear() {
	m.mu.Lock()
	old := m.entries
	m.entries = make(map[indexKey]*managedIndex)
	for _, e := range old {
		e.mu.Lock()
		e.gen++
		e.idx = nil
		e.loadErr = nil
		if !e.loading {
			e.state = indexCold
		}
		e.mu.Unlock()
	}
	m.mu.Unlock()
}

// Ready exposes the resident index for diagnostics and tests.
func (m *indexManager) Ready(key indexKey) index.Index {
	var out index.Index
	_, _ = m.withReady(key, 0, func(idx index.Index) error {
		out = idx
		return nil
	})
	return out
}

// Usable reports whether key has a ready non-empty index.
func (m *indexManager) Usable(key indexKey) bool {
	ok, _ := m.withReady(key, 1, func(index.Index) error { return nil })
	return ok
}

// Count returns the number of tracked keys.
func (m *indexManager) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.entries)
}

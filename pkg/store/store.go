package store

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dgraph-io/badger/v4"
	"github.com/dshmyz/gracedb/pkg/index"
	"github.com/dshmyz/gracedb/pkg/types"
)

// BadgerStore is the Badger-backed storage layer for gracedb.
type BadgerStore struct {
	db      *badger.DB
	kv      KVBackend
	config  *types.Config
	mu      sync.RWMutex
	indexes map[string]index.Index // collectionID → in-memory vector index
	// bucketID -> in-memory semantic memory index
	memoryIndexes map[string]index.Index
	idxType       string   // "hnsw" / "ivf" / "flat" / "lsh"
	idxTypes      []string // multi-index types

	// vectorModel is the model identifier used to validate and record the
	// vector space of collections and memory buckets. Empty disables model
	// checks (dimension checks still apply).
	vectorModel atomic.Pointer[string]

	// strengthCfg tunes the memory strength (forgetting) curve for store-level
	// scoring. nil means the default curve. Stored in an atomic.Pointer so it can
	// be hot-updated on a live store (SetMemoryStrengthConfig) without racing
	// concurrent readers on the search/archive paths.
	strengthCfg atomic.Pointer[types.StrengthConfig]

	// Graceful shutdown
	closeMu sync.RWMutex
	closed  bool

	// TTL cleanup
	cleanupCancel context.CancelFunc
	cleanupDone   chan struct{}
}

// New creates and opens a BadgerStore. If cfg.KVBackend is set it is used as
// the storage backend; otherwise a default badger backend is opened.
func New(cfg *types.Config) (*BadgerStore, error) {
	return NewWithKV(cfg, cfg.KVBackend)
}

// NewWithKV creates a BadgerStore over a caller-provided KVBackend. When kv is
// nil, a default badger backend is opened (persistent at cfg.Path, or in-memory
// when cfg.Path is ""). graph and rdf share the same kv, so a non-badger backend
// fully replaces storage.
func NewWithKV(cfg *types.Config, kv KVBackend) (*BadgerStore, error) {
	if err := validateIVFConfig(cfg.IVFConfig); err != nil {
		return nil, err
	}
	if err := validateHNSWConfig(cfg.HNSWConfig); err != nil {
		return nil, err
	}
	if kv == nil {
		opts := badger.DefaultOptions(cfg.Path).
			WithInMemory(cfg.Path == "").
			WithValueLogFileSize(100 * 1024 * 1024)
		if cfg.Path == "" {
			opts = opts.WithInMemory(true)
		}
		db, err := badger.Open(opts)
		if err != nil {
			return nil, err
		}
		kv = newBadgerKV(db)
	}

	idxType := cfg.IndexType
	if idxType == "" {
		idxType = "flat"
	}

	st := &BadgerStore{
		kv:            kv,
		config:        cfg,
		indexes:       make(map[string]index.Index),
		memoryIndexes: make(map[string]index.Index),
		idxType:       idxType,
		idxTypes:      cfg.IndexTypes,
	}
	st.SetMemoryStrengthConfig(cfg.StrengthConfig)
	return st, nil
}

// SetMemoryStrengthConfig re-tunes the memory strength (forgetting) curve on a
// live store. It takes effect immediately for all subsequent store-level
// strength scoring (search ranking and weak-memory archival); a nil cfg restores
// the default curve. Safe to call concurrently with reads.
func (s *BadgerStore) SetMemoryStrengthConfig(cfg *types.StrengthConfig) {
	s.strengthCfg.Store(cfg)
}

// getStrengthCfg returns the current strength curve, or nil for the default.
func (s *BadgerStore) getStrengthCfg() *types.StrengthConfig {
	return s.strengthCfg.Load()
}

// SetEmbedderModel sets the model identifier used to validate and record the
// vector-space model of collections and memory buckets for subsequent writes
// and vector searches. An empty model disables model checks (dimension checks
// still apply). Safe to call concurrently with reads.
func (s *BadgerStore) SetEmbedderModel(model string) {
	s.vectorModel.Store(&model)
}

func (s *BadgerStore) embedderModel() string {
	if p := s.vectorModel.Load(); p != nil {
		return *p
	}
	return ""
}

// Close drains in-flight operations and closes the underlying backend.
func (s *BadgerStore) Close() error {
	s.closeMu.Lock()
	defer s.closeMu.Unlock()

	if s.closed {
		return nil
	}
	s.closed = true

	// Stop background cleanup.
	if s.cleanupCancel != nil {
		s.cleanupCancel()
	}
	if s.cleanupDone != nil {
		<-s.cleanupDone
	}

	return s.kv.Close()
}

// Ready reports whether the store is accessible and not closing.
func (s *BadgerStore) Ready() bool {
	s.closeMu.RLock()
	if s.closed {
		s.closeMu.RUnlock()
		return false
	}
	s.closeMu.RUnlock()

	err := s.kv.View(func(tx KVTxn) error {
		return nil
	})
	return err == nil
}

// DB returns the raw Badger DB for advanced operations. It is non-nil only when
// the underlying backend is badger (the default); for a custom KVBackend it
// returns nil. Prefer KV() for backend-agnostic access.
func (s *BadgerStore) DB() *badger.DB {
	if b, ok := s.kv.(*badgerKV); ok {
		return b.db
	}
	return nil
}

// KV returns the underlying KVBackend backend-agnostic handle.
func (s *BadgerStore) KV() KVBackend {
	return s.kv
}

// Sync flushes the underlying backend to durable storage. No-op for the
// in-memory backend.
func (s *BadgerStore) Sync() error {
	return s.kv.Sync()
}

// Backup streams a consistent snapshot of the store to w in the shared,
// protocol-agnostic KVBackend snapshot format. A snapshot written here can be
// restored into any KVBackend, including the in-memory engine.
func (s *BadgerStore) Backup(w io.Writer) error {
	return s.kv.Backup(w)
}

// Restore loads a snapshot previously written by Backup, merging into the
// existing data. Independent of the underlying storage engine. In-memory
// indexes are dropped and persisted index snapshots are removed so subsequent
// searches rebuild from the restored vectors.
func (s *BadgerStore) Restore(r io.Reader) error {
	if err := s.kv.Restore(r); err != nil {
		return err
	}

	s.mu.Lock()
	s.indexes = make(map[string]index.Index)
	s.memoryIndexes = make(map[string]index.Index)
	s.mu.Unlock()

	return s.Update(func(tx KVTxn) error {
		it := tx.NewIterator([]byte(idxSnapshotPrefix))
		defer it.Close()
		var keys [][]byte
		for ; it.Valid(); it.Next() {
			k := make([]byte, len(it.Key()))
			copy(k, it.Key())
			keys = append(keys, k)
		}
		for _, k := range keys {
			if err := tx.Delete(k); err != nil {
				return err
			}
		}
		return nil
	})
}

// View runs fn inside a read-only transaction.
func (s *BadgerStore) View(fn func(tx KVTxn) error) error {
	s.closeMu.RLock()
	if s.closed {
		s.closeMu.RUnlock()
		return types.ErrClosed
	}
	defer s.closeMu.RUnlock()
	return s.kv.View(fn)
}

// Update runs fn inside an atomic read-write transaction.
func (s *BadgerStore) Update(fn func(tx KVTxn) error) error {
	s.closeMu.RLock()
	if s.closed {
		s.closeMu.RUnlock()
		return types.ErrClosed
	}
	defer s.closeMu.RUnlock()
	return s.kv.Update(fn)
}

// StartMemoryCleanup launches a background goroutine that periodically removes
// expired memory records. Stops when ctx is cancelled or Close() is called.
// Safe to call multiple times — subsequent calls are no-ops.
func (s *BadgerStore) StartMemoryCleanup(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.cleanupCancel != nil {
		return // already running
	}

	interval := s.config.TTLInterval
	if interval <= 0 {
		interval = 5 * time.Minute
	}

	cleanupCtx, cancel := context.WithCancel(ctx)
	s.cleanupCancel = cancel
	s.cleanupDone = make(chan struct{})

	go func() {
		defer close(s.cleanupDone)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-cleanupCtx.Done():
				return
			case <-ticker.C:
				count, err := s.deleteExpiredMemories()
				if err != nil {
					slog.Warn("memory cleanup failed", "error", err)
				} else if count > 0 {
					slog.Info("memory cleanup removed expired entries",
						"count", count)
				}
			}
		}
	}()
}

// deleteExpiredMemories scans all memory index entries and removes expired ones.
func (s *BadgerStore) deleteExpiredMemories() (int, error) {
	var expired []string

	err := s.View(func(tx KVTxn) error {
		it := tx.NewIterator([]byte("mem:idx:"))
		defer it.Close()
		for ; it.Valid(); it.Next() {
			key := it.Key()
			memoryID := string(key[len("mem:idx:"):])

			// Load metadata to check TTL.
			bucketID := string(it.Value())

			memKey := []byte("mem:" + bucketID + ":" + memoryID)
			metaVal, err := tx.Get(memKey)
			if err != nil {
				continue
			}

			var metadata map[string]any
			if err := json.Unmarshal(metaVal, &metadata); err != nil {
				continue
			}

			if isMetadataExpired(metadata) {
				expired = append(expired, memoryID)
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}

	if len(expired) == 0 {
		return 0, nil
	}

	// Delete expired memories in batches.
	for _, memoryID := range expired {
		if err := s.DeleteMemoryDirect(memoryID); err != nil {
			slog.Warn("failed to delete expired memory", "id", memoryID, "error", err)
		}
	}

	return len(expired), nil
}

// isMetadataExpired checks if the expires_at field in metadata is in the past.
func isMetadataExpired(metadata map[string]any) bool {
	v, ok := metadata["expires_at"]
	if !ok {
		return false
	}
	s, ok := v.(string)
	if !ok || s == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return false
	}
	return t.Before(time.Now().UTC())
}

// DeleteMemoryDirect deletes a memory by ID for the cleanup goroutine.
func (s *BadgerStore) DeleteMemoryDirect(memoryID string) error {
	var bucketID string
	err := s.Update(func(tx KVTxn) error {
		// Look up bucket ID via index.
		idxKey := []byte("mem:idx:" + memoryID)
		val, err := tx.Get(idxKey)
		if err != nil {
			return err
		}
		bucketID = string(val)

		keys := [][]byte{
			[]byte("mem:" + bucketID + ":" + memoryID),
			[]byte("mem:content:" + bucketID + ":" + memoryID),
			[]byte("mem:vec:" + bucketID + ":" + memoryID),
			idxKey,
		}
		for _, k := range keys {
			tx.Delete(k)
		}
		if err := deleteMemoryFTSEntries(tx, bucketID, memoryID); err != nil {
			return err
		}
		return clearMemoryDimIfEmptyTxn(tx, bucketID)
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	if idx, ok := s.memoryIndexes[bucketID]; ok {
		idx.RemoveVector(memoryID)
	}
	s.mu.Unlock()
	return nil
}

func marshal(v interface{}) ([]byte, error) {
	return json.Marshal(v)
}

func unmarshal(data []byte, v interface{}) error {
	return json.Unmarshal(data, v)
}

func cloneBytes(b []byte) []byte {
	out := make([]byte, len(b))
	copy(out, b)
	return out
}

package store

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"

	"github.com/dgraph-io/badger/v4"
)

// ensure badgerKV satisfies KVBackend at compile time.
var _ KVBackend = (*badgerKV)(nil)

// badgerKV adapts a *badger.DB to the KVBackend interface. It is the default
// persistent backend used by gracedb.
type badgerKV struct {
	db *badger.DB
}

// newBadgerKV wraps an already-open *badger.DB.
func newBadgerKV(db *badger.DB) *badgerKV {
	return &badgerKV{db: db}
}

// Update runs fn inside an atomic read-write transaction.
func (b *badgerKV) Update(fn func(tx KVTxn) error) error {
	return b.db.Update(func(txn *badger.Txn) error {
		return fn(badgerTxn{txn})
	})
}

// View runs fn inside a read-only transaction.
func (b *badgerKV) View(fn func(tx KVTxn) error) error {
	return b.db.View(func(txn *badger.Txn) error {
		return fn(badgerTxn{txn})
	})
}

// Sync flushes the badger memtable to durable storage.
func (b *badgerKV) Sync() error {
	return b.db.Sync()
}

// Close closes the underlying badger DB.
func (b *badgerKV) Close() error {
	return b.db.Close()
}

// Backup streams a consistent snapshot to w in the shared KVBackend snapshot
// format (protocol-agnostic: independent of the underlying engine).
func (b *badgerKV) Backup(w io.Writer) error {
	var entries []kvEntry
	err := b.db.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		it := txn.NewIterator(opts)
		defer it.Close()
		for it.Rewind(); it.Valid(); it.Next() {
			item := it.Item()
			val, err := item.ValueCopy(nil)
			if err != nil {
				return err
			}
			entries = append(entries, kvEntry{key: item.KeyCopy(nil), value: val})
		}
		return nil
	})
	if err != nil {
		return err
	}
	return writeKVSnapshot(w, entries)
}

// Restore loads a snapshot previously written by Backup in the shared format,
// merging into the existing data.
func (b *badgerKV) Restore(r io.Reader) error {
	entries, err := readKVSnapshot(r)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}
	return b.db.Update(func(txn *badger.Txn) error {
		for _, e := range entries {
			if err := txn.Set(e.key, e.value); err != nil {
				return err
			}
		}
		return nil
	})
}

// badgerTxn adapts a *badger.Txn to the KVTxn interface.
type badgerTxn struct {
	txn *badger.Txn
}

func (t badgerTxn) Get(key []byte) ([]byte, error) {
	item, err := t.txn.Get(key)
	if err != nil {
		if errors.Is(err, badger.ErrKeyNotFound) {
			return nil, ErrKVNotFound
		}
		return nil, err
	}
	return item.ValueCopy(nil)
}

func (t badgerTxn) Set(key, value []byte) error {
	return t.txn.Set(key, value)
}

func (t badgerTxn) Delete(key []byte) error {
	return t.txn.Delete(key)
}

func (t badgerTxn) NewIterator(start []byte) KVIterator {
	// The start argument is the caller's key prefix / ranged-seek anchor. Scope
	// the iterator to that prefix so it only yields keys with that prefix — this
	// mirrors what callers previously got from badger's IteratorOptions.Prefix —
	// and position it at the first key >= start (an empty start = full scan).
	// Callers then drive it with for ...; it.Valid(); it.Next().
	opts := badger.DefaultIteratorOptions
	opts.Prefix = start
	it := t.txn.NewIterator(opts)
	it.Seek(start)
	return &badgerIterator{it: it}
}

// badgerIterator adapts a badger.Iterator to the KVIterator interface, scoped to
// a start prefix (callers should stop when Valid() and the key leaves the
// prefix).
type badgerIterator struct {
	it *badger.Iterator
}

func (bi *badgerIterator) Valid() bool { return bi.it.Valid() }

func (bi *badgerIterator) Close() { bi.it.Close() }

func (bi *badgerIterator) Next() { bi.it.Next() }

func (bi *badgerIterator) Key() []byte { return bi.it.Item().KeyCopy(nil) }

func (bi *badgerIterator) Value() []byte {
	val, err := bi.it.Item().ValueCopy(nil)
	if err != nil {
		return nil
	}
	return val
}

// --- snapshot serialization helpers (protocol-agnostic backup) ---

// kvSnapshotVersion is the format version written in the snapshot header.
const kvSnapshotVersion = 1

// kvSnapshotHeader is the magic + version prefix of a KVBackend snapshot.
var kvSnapshotMagic = []byte("gdbkv")

// writeKVSnapshot serializes a full key-value dump (assumed lexicographically
// sorted by key) to w, prefixed by a magic+version header.
func writeKVSnapshot(w io.Writer, entries []kvEntry) error {
	if _, err := w.Write(kvSnapshotMagic); err != nil {
		return err
	}
	var ver [4]byte
	binary.BigEndian.PutUint32(ver[:], kvSnapshotVersion)
	if _, err := w.Write(ver[:]); err != nil {
		return err
	}
	if err := binary.Write(w, binary.BigEndian, uint64(len(entries))); err != nil {
		return err
	}
	for _, e := range entries {
		if err := writeLenPrefixed(w, e.key); err != nil {
			return err
		}
		if err := writeLenPrefixed(w, e.value); err != nil {
			return err
		}
	}
	return nil
}

// readKVSnapshot verifies the header and decodes the dumped entries.
func readKVSnapshot(r io.Reader) ([]kvEntry, error) {
	magic := make([]byte, len(kvSnapshotMagic))
	if _, err := io.ReadFull(r, magic); err != nil {
		return nil, err
	}
	if !bytes.Equal(magic, kvSnapshotMagic) {
		return nil, errors.New("kv: invalid snapshot magic")
	}
	var ver [4]byte
	if _, err := io.ReadFull(r, ver[:]); err != nil {
		return nil, err
	}
	if binary.BigEndian.Uint32(ver[:]) != kvSnapshotVersion {
		return nil, errors.New("kv: unsupported snapshot version")
	}
	var n uint64
	if err := binary.Read(r, binary.BigEndian, &n); err != nil {
		return nil, err
	}
	entries := make([]kvEntry, 0, n)
	for i := uint64(0); i < n; i++ {
		key, err := readLenPrefixed(r)
		if err != nil {
			return nil, err
		}
		val, err := readLenPrefixed(r)
		if err != nil {
			return nil, err
		}
		entries = append(entries, kvEntry{key: key, value: val})
	}
	return entries, nil
}

// kvEntry is a single key-value pair in a snapshot dump.
type kvEntry struct {
	key   []byte
	value []byte
}

func writeLenPrefixed(w io.Writer, b []byte) error {
	if err := binary.Write(w, binary.BigEndian, uint64(len(b))); err != nil {
		return err
	}
	_, err := w.Write(b)
	return err
}

func readLenPrefixed(r io.Reader) ([]byte, error) {
	var n uint64
	if err := binary.Read(r, binary.BigEndian, &n); err != nil {
		return nil, err
	}
	if n > (1 << 30) { // guard against absurd lengths
		return nil, errors.New("kv: corrupt snapshot length")
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	return b, nil
}

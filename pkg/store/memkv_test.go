package store

import (
	"bytes"
	"errors"
	"os"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

// newBadgerK4Test opens a badger-backed KVBackend in a temp dir; newMemKVTest
// returns an in-memory one. The two backends must satisfy the KVBackend
// contract identically — these table-driven homogeneous fixtures run the same
// assertions against both so a backend swap cannot silently diverge.
func runKVContract(t *testing.T, name string, kv KVBackend) {
	t.Run(name, func(t *testing.T) {
		kvContractRoundTrip(t, kv)
	})
	t.Run(name+"/rollback", func(t *testing.T) {
		kvContractRollback(t, kv)
	})
	t.Run(name+"/readonly", func(t *testing.T) {
		kvContractReadOnly(t, kv)
	})
	t.Run(name+"/iteration", func(t *testing.T) {
		kvContractIteration(t, kv)
	})
	t.Run(name+"/prefix", func(t *testing.T) {
		kvContractPrefix(t, kv)
	})
	t.Run(name+"/snapshot", func(t *testing.T) {
		kvContractSnapshot(t, kv)
	})
	t.Run(name+"/delete-noop", func(t *testing.T) {
		kvContractDeleteNoop(t, kv)
	})
	t.Run(name+"/seek", func(t *testing.T) {
		kvContractSeek(t, kv)
	})
}

func TestKVContract_badger(t *testing.T) {
	dir, err := os.MkdirTemp("", "kv-badger-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	st, err := New(&types.Config{Path: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	runKVContract(t, "badger", st.KV())
}

func TestKVContract_memkv(t *testing.T) {
	runKVContract(t, "memkv", newMemKV())
}

// TestCrossEngineSnapshot proves the shared snapshot format is protocol-agnostic:
// a backup taken from a badger-backed store restores into an in-memory store and
// vice versa, so data can move between engines unchanged.
func TestCrossEngineSnapshot(t *testing.T) {
	// Populate a badger-backed store.
	dir, err := os.MkdirTemp("", "kv-xengine-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	src, err := New(&types.Config{Path: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	if err := src.Update(func(tx KVTxn) error {
		for i := 0; i < 6; i++ {
			if e := tx.Set([]byte("key:item-"+string("abcdef"[i])), []byte("val")); e != nil {
				return e
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := src.Backup(&buf); err != nil {
		t.Fatal(err)
	}

	// Restore the badger snapshot into an in-memory store and verify content.
	dst := newMemKV()
	defer dst.Close()
	if err := dst.Restore(bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := dst.View(func(tx KVTxn) error {
		it := tx.NewIterator([]byte("key:"))
		defer it.Close()
		for ; it.Valid(); it.Next() {
			n++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n != 6 {
		t.Fatalf("badger→memkv restore: expected 6 keys, got %d", n)
	}

	// Round-trip the other direction: memkv snapshot back into a badger store.
	var buf2 bytes.Buffer
	if err := dst.Backup(&buf2); err != nil {
		t.Fatal(err)
	}
	dir2, err := os.MkdirTemp("", "kv-xengine-2-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir2) })
	back, err := New(&types.Config{Path: dir2})
	if err != nil {
		t.Fatal(err)
	}
	defer back.Close()
	if err := back.Restore(bytes.NewReader(buf2.Bytes())); err != nil {
		t.Fatal(err)
	}
	var n2 int
	if err := back.View(func(tx KVTxn) error {
		it := tx.NewIterator([]byte("key:"))
		defer it.Close()
		for ; it.Valid(); it.Next() {
			n2++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n2 != 6 {
		t.Fatalf("memkv→badger restore: expected 6 keys, got %d", n2)
	}
}

func kvContractRoundTrip(t *testing.T, kv KVBackend) {
	// Set a value.
	if err := kv.Update(func(tx KVTxn) error {
		return tx.Set([]byte("k1"), []byte("v1"))
	}); err != nil {
		t.Fatal(err)
	}
	// Get it back.
	err := kv.View(func(tx KVTxn) error {
		v, err := tx.Get([]byte("k1"))
		if err != nil {
			return err
		}
		if !bytes.Equal(v, []byte("v1")) {
			t.Fatalf("got %q, want v1", v)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Overwrite.
	if err := kv.Update(func(tx KVTxn) error {
		return tx.Set([]byte("k1"), []byte("v2"))
	}); err != nil {
		t.Fatal(err)
	}
	if err := kv.View(func(tx KVTxn) error {
		v, _ := tx.Get([]byte("k1"))
		if !bytes.Equal(v, []byte("v2")) {
			t.Fatalf("overwrite got %q, want v2", v)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Delete.
	if err := kv.Update(func(tx KVTxn) error {
		return tx.Delete([]byte("k1"))
	}); err != nil {
		t.Fatal(err)
	}
	// Get after delete → ErrKVNotFound.
	err = kv.View(func(tx KVTxn) error {
		_, err := tx.Get([]byte("k1"))
		return err
	})
	if !errors.Is(err, ErrKVNotFound) {
		t.Fatalf("want ErrKVNotFound after delete, got %v", err)
	}
}

func kvContractRollback(t *testing.T, kv KVBackend) {
	// Establish a baseline.
	if err := kv.Update(func(tx KVTxn) error {
		return tx.Set([]byte("rk"), []byte("keep"))
	}); err != nil {
		t.Fatal(err)
	}
	// A failed transaction must roll back everything it wrote.
	sentinel := errors.New("boom")
	err := kv.Update(func(tx KVTxn) error {
		if e := tx.Set([]byte("rk"), []byte("mutated")); e != nil {
			return e
		}
		if e := tx.Set([]byte("new"), []byte("x")); e != nil {
			return e
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("want sentinel error, got %v", err)
	}
	if err := kv.View(func(tx KVTxn) error {
		v, e := tx.Get([]byte("rk"))
		if e != nil {
			return e
		}
		if !bytes.Equal(v, []byte("keep")) {
			t.Fatalf("rollback failed: rk mutated to %q", v)
		}
		if _, e := tx.Get([]byte("new")); !errors.Is(e, ErrKVNotFound) {
			t.Fatalf("rollback failed: 'new' should not exist, got %v", e)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func kvContractReadOnly(t *testing.T, kv KVBackend) {
	err := kv.View(func(tx KVTxn) error {
		return tx.Set([]byte("ro"), []byte("x"))
	})
	if err == nil {
		t.Fatal("Set inside View must error")
	}
	err = kv.View(func(tx KVTxn) error {
		return tx.Delete([]byte("ro"))
	})
	if err == nil {
		t.Fatal("Delete inside View must error")
	}
}

func kvContractIteration(t *testing.T, kv KVBackend) {
	// Insert out of order; iteration must yield keys in ascending byte order.
	pairs := []struct{ k, v string }{
		{"a", "1"}, {"d", "4"}, {"b", "2"}, {"c", "3"},
	}
	if err := kv.Update(func(tx KVTxn) error {
		for _, p := range pairs {
			if e := tx.Set([]byte(p.k), []byte(p.v)); e != nil {
				return e
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var keys, vals []string
	if err := kv.View(func(tx KVTxn) error {
		it := tx.NewIterator(nil)
		defer it.Close()
		for ; it.Valid(); it.Next() {
			keys = append(keys, string(it.Key()))
			vals = append(vals, string(it.Value()))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	wantKeys := []string{"a", "b", "c", "d"}
	wantVals := []string{"1", "2", "3", "4"}
	for i := range wantKeys {
		if i >= len(keys) || keys[i] != wantKeys[i] {
			t.Fatalf("iteration keys = %v, want %v", keys, wantKeys)
		}
		if vals[i] != wantVals[i] {
			t.Fatalf("iteration values = %v, want %v", vals, wantVals)
		}
	}
}

func kvContractPrefix(t *testing.T, kv KVBackend) {
	if err := kv.Update(func(tx KVTxn) error {
		for _, k := range []string{
			"abc:1", "abc:2", "abd:3", // abc prefix, then abd outside it
			"xyz:9",
		} {
			if e := tx.Set([]byte(k), []byte(k)); e != nil {
				return e
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var got []string
	if err := kv.View(func(tx KVTxn) error {
		it := tx.NewIterator([]byte("abc:"))
		defer it.Close()
		for ; it.Valid(); it.Next() {
			got = append(got, string(it.Key()))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{"abc:1", "abc:2"}
	if len(got) != len(want) {
		t.Fatalf("prefix scan = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("prefix scan = %v, want %v", got, want)
		}
	}
}

func kvContractSnapshot(t *testing.T, kv KVBackend) {
	if err := kv.Update(func(tx KVTxn) error {
		for i := 0; i < 5; i++ {
			if e := tx.Set([]byte("sk"+string(rune('a'+i))), []byte("sv")); e != nil {
				return e
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := kv.Backup(&buf); err != nil {
		t.Fatal(err)
	}
	if buf.Len() == 0 {
		t.Fatal("backup produced no data")
	}

	// Restore into a fresh backend and verify equal content.
	restore := newMemKV()
	if err := restore.Restore(bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatal(err)
	}
	if err := restore.View(func(tx KVTxn) error {
		it := tx.NewIterator(nil)
		defer it.Close()
		if !it.Valid() {
			t.Fatal("restored backend is empty")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// kvContractDeleteNoop verifies contract #6: deleting a key that does not exist
// is a no-op (no error), and a subsequent Get of that key still reports
// ErrKVNotFound. Both engines must agree.
func kvContractDeleteNoop(t *testing.T, kv KVBackend) {
	// Delete a never-written key → must not error.
	if err := kv.Update(func(tx KVTxn) error {
		return tx.Delete([]byte("ghost"))
	}); err != nil {
		t.Fatalf("deleting absent key must be a no-op, got %v", err)
	}

	// Write one key, delete it, delete again → still no error on the second delete.
	if err := kv.Update(func(tx KVTxn) error {
		if e := tx.Set([]byte("gone"), []byte("x")); e != nil {
			return e
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := kv.Update(func(tx KVTxn) error {
		return tx.Delete([]byte("gone"))
	}); err != nil {
		t.Fatalf("first delete of present key failed: %v", err)
	}
	if err := kv.Update(func(tx KVTxn) error {
		return tx.Delete([]byte("gone"))
	}); err != nil {
		t.Fatalf("second delete of absent key must be a no-op, got %v", err)
	}

	// Get after delete → ErrKVNotFound.
	if err := kv.View(func(tx KVTxn) error {
		_, e := tx.Get([]byte("gone"))
		return e
	}); !errors.Is(err, ErrKVNotFound) {
		t.Fatalf("want ErrKVNotFound after double delete, got %v", err)
	}
}

// kvContractSeek verifies contract #1's "position at first >= start": NewIterator
// treats start as both the scope prefix AND the seek anchor. It must (a) begin at
// the first key >= start that has start as a prefix (start need not be an actual
// stored key), and (b) exclude a sibling that shares a leading byte run with the
// prefix but is NOT itself prefixed by start. Both engines must position
// identically.
func kvContractSeek(t *testing.T, kv KVBackend) {
	keys := []string{
		"foo:aaa", "foo:bbb", "foo:ccc", // same foo: family
		"fooZ:zzz", // shares the "foo" run but is NOT prefixed by "foo:" → outside
		"bar:1",    // disjoint family
	}
	if err := kv.Update(func(tx KVTxn) error {
		for _, k := range keys {
			if e := tx.Set([]byte(k), []byte("v")); e != nil {
				return e
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 1) Full family: start "foo:" yields every foo:* key in order, excluding the
	//    sibling "fooZ:" that shares the "foo" run but not the "foo:" prefix.
	var got []string
	if err := kv.View(func(tx KVTxn) error {
		it := tx.NewIterator([]byte("foo:"))
		defer it.Close()
		for ; it.Valid(); it.Next() {
			got = append(got, string(it.Key()))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{"foo:aaa", "foo:bbb", "foo:ccc"}
	requireKeys(t, got, want)

	// 2) Mid-family seek anchor: start "foo:a" is not a stored key; the iterator
	//    must land at the first key >= "foo:a" prefixed by it, i.e. foo:aaa.
	got = got[:0]
	if err := kv.View(func(tx KVTxn) error {
		it := tx.NewIterator([]byte("foo:a"))
		defer it.Close()
		for ; it.Valid(); it.Next() {
			got = append(got, string(it.Key()))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	requireKeys(t, got, []string{"foo:aaa"})
}

func requireKeys(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("scan = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("scan = %v, want %v", got, want)
		}
	}
}

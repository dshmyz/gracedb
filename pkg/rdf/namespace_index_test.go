package rdf

import (
	"fmt"
	"sync"
	"testing"

	"github.com/dshmyz/gracedb/pkg/store"
	"github.com/dshmyz/gracedb/pkg/types"
)

func scanRDFKeys(t *testing.T, s *Store, prefix string) []string {
	t.Helper()
	var out []string
	err := s.kv.View(func(tx store.KVTxn) error {
		it := tx.NewIterator([]byte(prefix))
		defer it.Close()
		for ; it.Valid(); it.Next() {
			out = append(out, string(it.Key()))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan %q: %v", prefix, err)
	}
	return out
}

func TestStore_NamespacePersistsAcrossReopen(t *testing.T) {
	t.Run("badger", func(t *testing.T) {
		dir := t.TempDir()
		cfg := &types.Config{Path: dir}
		st, err := store.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		s1 := NewStore(st.KV())
		if got := s1.ExpandPrefix("schema:Thing"); got != "https://schema.org/Thing" {
			t.Fatalf("builtin schema prefix broken: %q", got)
		}
		s1.RegisterNamespace("ex", "https://example.org/")
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}

		st2, err := store.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer st2.Close()
		s2 := NewStore(st2.KV())
		if got := s2.ExpandPrefix("ex:Alice"); got != "https://example.org/Alice" {
			t.Fatalf("expected persisted namespace expansion, got %q", got)
		}
		if got := s2.ExpandPrefix("missing:Alice"); got != "missing:Alice" {
			t.Fatalf("expected unknown prefix unchanged, got %q", got)
		}
	})

	t.Run("memkv", func(t *testing.T) {
		kv := store.NewMemKV()
		s1 := NewStore(kv)
		s1.RegisterNamespace("ex", "https://example.org/")
		s2 := NewStore(kv)
		if got := s2.ExpandPrefix("ex:Bob"); got != "https://example.org/Bob" {
			t.Fatalf("expected namespace persisted in shared KV, got %q", got)
		}
	})
}

func TestStore_NamespacesConcurrentAccess(t *testing.T) {
	kv := store.NewMemKV()
	s := NewStore(kv)

	const n = 20
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		i := i
		wg.Add(2)
		go func() {
			defer wg.Done()
			s.RegisterNamespace(fmt.Sprintf("p%d", i), fmt.Sprintf("https://example.org/p%d/", i))
		}()
		go func() {
			defer wg.Done()
			_ = s.ExpandPrefix("schema:Thing")
		}()
	}
	wg.Wait()

	reloaded := NewStore(kv)
	for i := 0; i < n; i++ {
		prefixed := fmt.Sprintf("p%d:item", i)
		want := fmt.Sprintf("https://example.org/p%d/item", i)
		if got := reloaded.ExpandPrefix(prefixed); got != want {
			t.Fatalf("prefix p%d: got %q, want %q", i, got, want)
		}
	}
}

func TestRDF_UpsertTripleChangeCleansOldIndexes(t *testing.T) {
	for name, makeStore := range rdfBackends {
		t.Run(name, func(t *testing.T) {
			s := makeStore(t)
			old := &Triple{
				ID:        "t1",
				Subject:   NewIRI("http://example.com/a"),
				Predicate: NewIRI("http://example.com/oldp"),
				Object:    NewLiteral("one"),
			}
			if err := s.UpsertTriple(old); err != nil {
				t.Fatal(err)
			}
			updated := &Triple{
				ID:        "t1",
				Subject:   NewIRI("http://example.com/b"),
				Predicate: NewIRI("http://example.com/newp"),
				Object:    NewLiteral("two"),
			}
			if err := s.UpsertTriple(updated); err != nil {
				t.Fatal(err)
			}

			checkIndex := func(prefix, want string) {
				t.Helper()
				keys := scanRDFKeys(t, s, prefix)
				if len(keys) != 1 || keys[0] != want {
					t.Fatalf("expected only %q under %q, got %v", want, prefix, keys)
				}
			}
			checkIndex(subjIndex, subjIndex+"http://example.com/b:t1")
			checkIndex(predIndex, predIndex+"http://example.com/newp:t1")
			checkIndex(objIndex, objIndex+termKey(updated.Object)+":t1")

			oldResults, err := s.Query(TriplePattern{Predicate: &Term{Kind: TermIRI, Value: old.Predicate.Value}})
			if err != nil {
				t.Fatal(err)
			}
			if len(oldResults) != 0 {
				t.Fatalf("old predicate still matched: %+v", oldResults)
			}
			results, err := s.Query(TriplePattern{Predicate: &Term{Kind: TermIRI, Value: updated.Predicate.Value}})
			if err != nil {
				t.Fatal(err)
			}
			if len(results) != 1 || results[0].Subject.Value != updated.Subject.Value || results[0].Object.Value != "two" {
				t.Fatalf("expected updated triple via new predicate, got %+v", results)
			}

			// Object kind change (literal -> IRI) must also drop the old object key.
			iriObject := &Triple{
				ID:        "t1",
				Subject:   updated.Subject,
				Predicate: updated.Predicate,
				Object:    NewIRI("http://example.com/c"),
			}
			if err := s.UpsertTriple(iriObject); err != nil {
				t.Fatal(err)
			}
			checkIndex(objIndex, objIndex+termKey(iriObject.Object)+":t1")

			if err := s.DeleteTriple("t1"); err != nil {
				t.Fatal(err)
			}
			for _, prefix := range []string{subjIndex, predIndex, objIndex} {
				if keys := scanRDFKeys(t, s, prefix); len(keys) != 0 {
					t.Fatalf("DeleteTriple left keys under %q: %v", prefix, keys)
				}
			}
		})
	}
}

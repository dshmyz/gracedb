package rdf

import "testing"

// TestTripleID_FullTermAppendage verifies that triples which differ only in the
// Kind, Datatype, or Language of a term get distinct IDs, so none silently
// overwrites another. Previously hashTriple hashed only the string Values,
// so e.g. "5" (plain literal) and "5"^^xsd:integer collided to the same ID.
func TestTripleID_DistinguishesTermFacets(t *testing.T) {
	base := func() *Triple {
		return &Triple{
			Subject:   NewIRI("http://ex/s"),
			Predicate: NewIRI("http://ex/p"),
			Object:    NewLiteral("5"),
		}
	}

	plain := base()
	typed := base()
	typed.Object = NewTypedLiteral("5", "http://www.w3.org/2001/XMLSchema#integer")
	lang := base()
	lang.Object = NewLangLiteral("5", "en")

	if plain.ID == "" {
		plain.ID = hashTriple(plain)
	}
	if typed.ID == "" {
		typed.ID = hashTriple(typed)
	}
	if lang.ID == "" {
		lang.ID = hashTriple(lang)
	}

	if plain.ID == typed.ID {
		t.Errorf("plain literal and typed literal share ID %q; must differ", plain.ID)
	}
	if plain.ID == lang.ID {
		t.Errorf("plain literal and lang literal share ID %q; must differ", plain.ID)
	}
	if typed.ID == lang.ID {
		t.Errorf("typed literal and lang literal share ID %q; must differ", typed.ID)
	}
}

// TestTripleID_StoreKeepsDistinctTriples exercises the whole store path: two
// triples that differ only by literal datatype must both persist (Count == 2)
// instead of one overwriting the other.
func TestTripleID_StoreKeepsDistinctTriples(t *testing.T) {
	s := newTestStore(t)

	if err := s.UpsertTriple(&Triple{
		Subject:   NewIRI("http://ex/s"),
		Predicate: NewIRI("http://ex/p"),
		Object:    NewLiteral("5"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertTriple(&Triple{
		Subject:   NewIRI("http://ex/s"),
		Predicate: NewIRI("http://ex/p"),
		Object:    NewTypedLiteral("5", "http://www.w3.org/2001/XMLSchema#integer"),
	}); err != nil {
		t.Fatal(err)
	}

	cnt, err := s.Count()
	if err != nil {
		t.Fatal(err)
	}
	if cnt != 2 {
		t.Fatalf("expected 2 triples to persist, got %d (IDs collided and overwrote)", cnt)
	}
}

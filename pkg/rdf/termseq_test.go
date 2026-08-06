package rdf

import "testing"

// TestTermsEqual_FullFacetComparison verifies that terms which share a Value
// but differ in Kind, Datatype, or Language are NOT considered equal.
// Previously termsEqual only compared Kind + Value, so a plain literal "5"
// would falsely match a query for the typed literal "5"^^xsd:integer.
func TestTermsEqual_FullFacetComparison(t *testing.T) {
	plain := NewLiteral("5")
	typed := NewTypedLiteral("5", "http://www.w3.org/2001/XMLSchema#integer")
	lang := NewLangLiteral("5", "en")

	if termsEqual(plain, typed) {
		t.Error("plain literal and typed literal are not equal; termsEqual returned true")
	}
	if termsEqual(plain, lang) {
		t.Error("plain literal and lang literal are not equal; termsEqual returned true")
	}
	if termsEqual(typed, lang) {
		t.Error("typed literal and lang literal are not equal; termsEqual returned true")
	}

	// Sanity: identical terms remain equal, and the same facets must match.
	if !termsEqual(NewTypedLiteral("5", "http://www.w3.org/2001/XMLSchema#integer"), typed) {
		t.Error("identical typed literals should be equal")
	}
	if !termsEqual(NewLangLiteral("5", "en"), NewLangLiteral("5", "en")) {
		t.Error("identical lang literals should be equal")
	}
}

// TestTermsEqual_QueryDistinguishesFacets drives the fix through the store
// query path: a stored typed literal must not be returned by a plain-literal
// pattern, and vice versa.
func TestTermsEqual_QueryDistinguishesFacets(t *testing.T) {
	s := newTestStore(t)

	if err := s.UpsertTriple(&Triple{
		Subject:   NewIRI("http://ex/s"),
		Predicate: NewIRI("http://ex/p"),
		Object:    NewTypedLiteral("5", "http://www.w3.org/2001/XMLSchema#integer"),
	}); err != nil {
		t.Fatal(err)
	}

	// Pattern with a plain literal "5" must NOT match the stored typed literal.
	got, err := s.Query(TriplePattern{
		Subject:   termPtr(NewIRI("http://ex/s")),
		Predicate: termPtr(NewIRI("http://ex/p")),
		Object:    termPtr(NewLiteral("5")),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("plain literal pattern matched typed literal; got %d results, want 0", len(got))
	}

	// The exact typed pattern must still match.
	got, err = s.Query(TriplePattern{
		Subject:   termPtr(NewIRI("http://ex/s")),
		Predicate: termPtr(NewIRI("http://ex/p")),
		Object:    termPtr(NewTypedLiteral("5", "http://www.w3.org/2001/XMLSchema#integer")),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Errorf("exact typed pattern should match 1 triple, got %d", len(got))
	}
}

func termPtr(t Term) *Term { return &t }

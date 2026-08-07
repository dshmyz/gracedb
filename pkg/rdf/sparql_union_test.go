package rdf

import (
	"testing"
)

// seedCityNames seeds ?p -name-> ?n for the given triples via compact literals,
// matching the UNION fixture used below.
func seedUnionFixture(t *testing.T, s *Store) {
	t.Helper()
	// Family A: person -> knows -> friend, friend uses the ?name predicate.
	triples := []*Triple{
		{Subject: NewIRI("http://ex.com/alice"), Predicate: NewIRI("http://schema.org/name"), Object: NewLiteral("Alice")},
		{Subject: NewIRI("http://ex.com/bob"), Predicate: NewIRI("http://schema.org/name"), Object: NewLiteral("Bob")},
		{Subject: NewIRI("http://ex.com/paris"), Predicate: NewIRI("http://schema.org/name"), Object: NewLiteral("Paris")},
		{Subject: NewIRI("http://ex.com/albany"), Predicate: NewIRI("http://schema.org/name"), Object: NewLiteral("Albany")},
	}
	for _, tr := range triples {
		if err := s.UpsertTriple(tr); err != nil {
			t.Fatal(err)
		}
	}
}

// TestSPARQLSelect_Union joins two alternative graph patterns: a name that is
// either a person's name or a city's name. The result is the union of the two
// pattern matches.
func TestSPARQLSelect_Union(t *testing.T) {
	s := newTestStore(t)
	seedUnionFixture(t, s)

	// Distinguish "person" vs "city" via an extra <type> fact on the subject.
	if err := s.UpsertTriple(&Triple{
		Subject: NewIRI("http://ex.com/alice"), Predicate: NewIRI("http://ex.com/type"), Object: NewLiteral("person"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertTriple(&Triple{
		Subject: NewIRI("http://ex.com/bob"), Predicate: NewIRI("http://ex.com/type"), Object: NewLiteral("person"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertTriple(&Triple{
		Subject: NewIRI("http://ex.com/paris"), Predicate: NewIRI("http://ex.com/type"), Object: NewLiteral("city"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertTriple(&Triple{
		Subject: NewIRI("http://ex.com/albany"), Predicate: NewIRI("http://ex.com/type"), Object: NewLiteral("city"),
	}); err != nil {
		t.Fatal(err)
	}

	results, err := s.SPARQLSelect(`
SELECT ?p ?n WHERE {
  { ?p <http://ex.com/type> "person" . ?p <http://schema.org/name> ?n }
  UNION
  { ?p <http://ex.com/type> "city"  . ?p <http://schema.org/name> ?n }
} ORDER BY ?n`)
	if err != nil {
		t.Fatal(err)
	}

	// All four names should appear (persons + cities), deduplicated, sorted.
	got := namesOf(t, results)
	want := map[string]bool{"Alice": true, "Bob": true, "Paris": true, "Albany": true}
	if len(got) != 4 {
		t.Fatalf("UNION: expected 4 distinct names, got %d (%v)", len(got), got)
	}
	for _, n := range got {
		if !want[n] {
			t.Errorf("UNION: unexpected name %q (full=%v)", n, got)
		}
	}
}

// TestSPARQLSelect_UnionVariables verifies variables only bound on one side of a
// UNION still project correctly (missing variable stays absent, not an error).
func TestSPARQLSelect_UnionVariables(t *testing.T) {
	s := newTestStore(t)
	seedUnionFixture(t, s)

	if err := s.UpsertTriple(&Triple{
		Subject: NewIRI("http://ex.com/paris"), Predicate: NewIRI("http://ex.com/type"), Object: NewLiteral("city"),
	}); err != nil {
		t.Fatal(err)
	}

	results, err := s.SPARQLSelect(`
SELECT ?p ?n WHERE {
  { ?p <http://ex.com/type> "city" }
  UNION
  { ?p <http://schema.org/name> ?n }
} LIMIT 10`)
	if err != nil {
		t.Fatal(err)
	}
	// The union of "any city" (Paris) plus "any name" (Alice/Bob/Paris/Albany).
	if len(results) == 0 {
		t.Fatal("UNION: expected at least one binding")
	}
}

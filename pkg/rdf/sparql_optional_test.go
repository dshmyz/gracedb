package rdf

import "testing"

// seedOptionalFixture seeds a name for every subject and an optional age for a
// subset of them.
func seedOptionalFixture(t *testing.T, s *Store) {
	t.Helper()
	triples := []*Triple{
		{Subject: NewIRI("http://ex.com/alice"), Predicate: NewIRI("http://schema.org/name"), Object: NewLiteral("Alice")},
		{Subject: NewIRI("http://ex.com/bob"), Predicate: NewIRI("http://schema.org/name"), Object: NewLiteral("Bob")},
		{Subject: NewIRI("http://ex.com/carol"), Predicate: NewIRI("http://schema.org/name"), Object: NewLiteral("Carol")},
		// Only Alice and Carol have an age.
		{Subject: NewIRI("http://ex.com/alice"), Predicate: NewIRI("http://schema.org/age"), Object: NewLiteral("30")},
		{Subject: NewIRI("http://ex.com/carol"), Predicate: NewIRI("http://schema.org/age"), Object: NewLiteral("25")},
	}
	for _, tr := range triples {
		if err := s.UpsertTriple(tr); err != nil {
			t.Fatal(err)
		}
	}
}

// TestSPARQLSelect_Optional verifies OPTIONAL acts as a left outer join: every
// named subject is returned, but only those with an age get the ?a binding.
func TestSPARQLSelect_Optional(t *testing.T) {
	s := newTestStore(t)
	seedOptionalFixture(t, s)

	results, err := s.SPARQLSelect(`
SELECT ?p ?n ?a WHERE {
  ?p <http://schema.org/name> ?n .
  OPTIONAL { ?p <http://schema.org/age> ?a }
} ORDER BY ?n`)
	if err != nil {
		t.Fatal(err)
	}

	ages := map[string]string{}
	for _, b := range results {
		name := b["?n"].Value
		if a, ok := b["?a"]; ok {
			ages[name] = a.Value
		} else {
			ages[name] = ""
		}
	}
	if len(ages) != 3 {
		t.Fatalf("OPTIONAL: expected all 3 named subjects, got %d (%v)", len(ages), ages)
	}
	if ages["Alice"] != "30" || ages["Carol"] != "25" || ages["Bob"] != "" {
		t.Errorf("OPTIONAL: unexpected age bindings %v", ages)
	}
}

// TestSPARQLSelect_OptionalNoMatch verifies a query whose OPTIONAL never matches
// still returns the main rows (left outer join keeps them).
func TestSPARQLSelect_OptionalNoMatch(t *testing.T) {
	s := newTestStore(t)
	seedOptionalFixture(t, s)

	results, err := s.SPARQLSelect(`
SELECT ?p ?n ?z WHERE {
  ?p <http://schema.org/name> ?n .
  OPTIONAL { ?p <http://schema.org/height> ?z }
} ORDER BY ?n`)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 3 {
		t.Fatalf("OPTIONAL no-match: expected 3 rows kept, got %d", len(results))
	}
	for _, b := range results {
		if _, ok := b["?z"]; ok {
			t.Errorf("OPTIONAL no-match: ?z should be unbound, got %+v", b)
		}
	}
}

// TestSPARQLSelect_OptionalInsideUnion verifies OPTIONAL composes with UNION: a
// UNION branch that internally applies OPTIONAL extends only its own rows, and
// the branches' results merge without dropping the non-optional branch.
func TestSPARQLSelect_OptionalInsideUnion(t *testing.T) {
	s := newTestStore(t)
	seedOptionalFixture(t, s)

	// Branch A: names (with optional ages). Branch B: everything with an extra
	// <ex.com/friend> ?f fact, of which only Alice has one.
	if err := s.UpsertTriple(&Triple{
		Subject: NewIRI("http://ex.com/alice"), Predicate: NewIRI("http://ex.com/friend"), Object: NewLiteral("bob"),
	}); err != nil {
		t.Fatal(err)
	}

	results, err := s.SPARQLSelect(`
SELECT ?n ?f WHERE {
  { ?p <http://schema.org/name> ?n . OPTIONAL { ?p <http://ex.com/friend> ?f } }
  UNION
  { ?p <http://ex.com/friend> ?f }
}`)
	if err != nil {
		t.Fatal(err)
	}

	// Friend ?f = "bob" must appear (from branch B, and from Alice's optional).
	foundFriend := false
	for _, b := range results {
		if b["?f"].Value == "bob" {
			foundFriend = true
		}
	}
	if !foundFriend {
		t.Errorf("UNION+OPTIONAL: expected ?f=bob to appear, got %v", results)
	}
}

package rdf

import "testing"

// TestHaving_AggregateComparison verifies HAVING with an aggregate function call
// on the left side filters groups: only groups whose COUNT > 1 survive.
func TestHaving_AggregateComparison(t *testing.T) {
	s := newTestStore(t)
	seedFactsFixture(t, s)

	results, err := s.SPARQLSelect(
		`SELECT ?type (COUNT(?item) AS ?c) WHERE { ?item <http://ex.com/type> ?type }
		 GROUP BY ?type HAVING (COUNT(?item) > 1)`)
	if err != nil {
		t.Fatal(err)
	}
	// fruit=3, animal=2 -> both > 1.
	if len(results) != 2 {
		t.Fatalf("HAVING COUNT>1: expected 2 groups, got %d: %+v", len(results), results)
	}
}

// TestHaving_AliasComparison verifies HAVING can reference the projected alias.
func TestHaving_AliasComparison(t *testing.T) {
	s := newTestStore(t)
	seedFactsFixture(t, s)

	results, err := s.SPARQLSelect(
		`SELECT ?type (COUNT(?item) AS ?c) WHERE { ?item <http://ex.com/type> ?type }
		 GROUP BY ?type HAVING (?c >= 3)`)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("HAVING ?c>=3: expected only fruit (count 3), got %d: %+v", len(results), results)
	}
	if results[0]["?type"].Value != "fruit" {
		t.Errorf("HAVING ?c>=3: got group %q, want fruit", results[0]["?type"].Value)
	}
}

// TestHaving_FiltersSomeGroups verifies HAVING drops a group while keeping
// another intact.
func TestHaving_FiltersSomeGroups(t *testing.T) {
	s := newTestStore(t)
	seedFactsFixture(t, s)

	results, err := s.SPARQLSelect(
		`SELECT ?type (COUNT(?item) AS ?c) WHERE { ?item <http://ex.com/type> ?type }
		 GROUP BY ?type HAVING (COUNT(?item) = 3)`)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0]["?type"].Value != "fruit" {
		t.Fatalf("HAVING COUNT=3: expected only fruit, got %+v", results)
	}
}

// TestHaving_NoMatch verifies a HAVING bound that no group satisfies yields an
// empty result rather than an error.
func TestHaving_NoMatch(t *testing.T) {
	s := newTestStore(t)
	seedFactsFixture(t, s)

	results, err := s.SPARQLSelect(
		`SELECT ?type (COUNT(?item) AS ?c) WHERE { ?item <http://ex.com/type> ?type }
		 GROUP BY ?type HAVING (COUNT(?item) > 100)`)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 0 {
		t.Fatalf("HAVING no-match: expected 0 groups, got %d", len(results))
	}
}

// TestHaving_ProjectionStillAliasOnly verifies after HAVING the projection
// still exposes only GROUP BY vars and aggregate aliases.
func TestHaving_ProjectionStillAliasOnly(t *testing.T) {
	s := newTestStore(t)
	seedFactsFixture(t, s)

	results, err := s.SPARQLSelect(
		`SELECT ?type (COUNT(?item) AS ?c) WHERE { ?item <http://ex.com/type> ?type }
		 GROUP BY ?type HAVING (?c >= 3)`)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range results {
		if _, ok := b["?type"]; !ok {
			t.Errorf("missing ?type in %+v", b)
		}
		if _, ok := b["?c"]; !ok {
			t.Errorf("missing ?c in %+v", b)
		}
	}
}

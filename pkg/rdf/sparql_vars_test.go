package rdf

import "testing"

// TestSPARQLSelect_NamedVariables verifies that SELECT projection respects the
// variable names the user actually wrote, rather than the hard-coded ?s/?p/?o.
// Previously SPARQLSelect bound results under hard-coded keys, so a query using
// meaningful variable names (e.g. ?person ?name) returned empty projections.
func TestSPARQLSelect_NamedVariables(t *testing.T) {
	s := newTestStore(t)

	_ = s.UpsertTriple(&Triple{
		Subject:   NewIRI("http://example.com/alice"),
		Predicate: NewIRI("http://schema.org/name"),
		Object:    NewLiteral("Alice"),
	})
	_ = s.UpsertTriple(&Triple{
		Subject:   NewIRI("http://example.com/bob"),
		Predicate: NewIRI("http://schema.org/name"),
		Object:    NewLiteral("Bob"),
	})

	results, err := s.SPARQLSelect(
		"SELECT ?person ?name WHERE { ?person <http://schema.org/name> ?name }")
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 bindings, got %d", len(results))
	}

	// Both bindings must carry the user's variable names with real values.
	byName := map[string]string{}
	for _, b := range results {
		if person, ok := b["?person"]; !ok || person.Kind == "" {
			t.Errorf("missing ?person key in binding %+v", b)
		}
		if name, ok := b["?name"]; !ok {
			t.Errorf("missing ?name key in binding %+v", b)
		} else {
			byName[name.Value] = person(b["?person"])
		}
	}
	if byName["Alice"] != "http://example.com/alice" || byName["Bob"] != "http://example.com/bob" {
		t.Errorf("variable binding mismatch, got %+v", byName)
	}
}

func person(t Term) string { return t.Value }

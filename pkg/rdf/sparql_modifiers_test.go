package rdf

import "testing"

// TestSPARQLSelect_Limit verifies the LIMIT solution modifier trims results.
func TestSPARQLSelect_Limit(t *testing.T) {
	s := newTestStore(t)
	seedNames(t, s, []string{"Alice", "Bob", "Carol", "Dave"})

	results, err := s.SPARQLSelect(
		"SELECT ?p ?n WHERE { ?p <http://schema.org/name> ?n } LIMIT 2")
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 bindings after LIMIT 2, got %d", len(results))
	}
}

// TestSPARQLSelect_OrderByAsc verifies ORDER BY ?var sorts ascending.
func TestSPARQLSelect_OrderByAsc(t *testing.T) {
	s := newTestStore(t)
	seedNames(t, s, []string{"Carol", "Alice", "Dave", "Bob"})

	results, err := s.SPARQLSelect(
		"SELECT ?p ?n WHERE { ?p <http://schema.org/name> ?n } ORDER BY ?n")
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 4 {
		t.Fatalf("expected 4 bindings, got %d", len(results))
	}
	got := namesOf(t, results)
	want := []string{"Alice", "Bob", "Carol", "Dave"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("ORDER BY ASC: position %d = %q, want %q (full=%v)", i, got[i], want[i], got)
		}
	}
}

// TestSPARQLSelect_OrderByDesc verifies ORDER BY DESC(?var) sorts descending.
func TestSPARQLSelect_OrderByDesc(t *testing.T) {
	s := newTestStore(t)
	seedNames(t, s, []string{"Carol", "Alice", "Dave", "Bob"})

	results, err := s.SPARQLSelect(
		"SELECT ?p ?n WHERE { ?p <http://schema.org/name> ?n } ORDER BY DESC(?n)")
	if err != nil {
		t.Fatal(err)
	}
	got := namesOf(t, results)
	want := []string{"Dave", "Carol", "Bob", "Alice"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("ORDER BY DESC: position %d = %q, want %q (full=%v)", i, got[i], want[i], got)
		}
	}
}

// TestSPARQLSelect_LimitWithOrder verifies LIMIT composes with ORDER BY.
func TestSPARQLSelect_LimitWithOrder(t *testing.T) {
	s := newTestStore(t)
	seedNames(t, s, []string{"Carol", "Alice", "Dave", "Bob"})

	results, err := s.SPARQLSelect(
		"SELECT ?p ?n WHERE { ?p <http://schema.org/name> ?n } ORDER BY DESC(?n) LIMIT 2")
	if err != nil {
		t.Fatal(err)
	}
	got := namesOf(t, results)
	want := []string{"Dave", "Carol"}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("ORDER BY DESC + LIMIT: got %v, want %v", got, want)
	}
}

// TestSPARQLSelect_FilterEquality verifies FILTER(?var = "value") narrows results.
func TestSPARQLSelect_FilterEquality(t *testing.T) {
	s := newTestStore(t)
	seedNames(t, s, []string{"Alice", "Bob"})

	results, err := s.SPARQLSelect(
		"SELECT ?p ?n WHERE { ?p <http://schema.org/name> ?n FILTER(?n = \"Bob\") }")
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 binding after FILTER, got %d", len(results))
	}
	if got := namesOf(t, results)[0]; got != "Bob" {
		t.Errorf("FILTER: got %q, want Bob", got)
	}
}

// TestSPARQLSelect_FilterOrderCombo verifies FILTER + ORDER BY + LIMIT together.
func TestSPARQLSelect_FilterOrderCombo(t *testing.T) {
	s := newTestStore(t)
	seedNames(t, s, []string{"Alice", "Bob", "Carol", "Dave"})

	results, err := s.SPARQLSelect(
		"SELECT ?p ?n WHERE { ?p <http://schema.org/name> ?n FILTER(?n >= \"B\") } ORDER BY ?n LIMIT 2")
	if err != nil {
		t.Fatal(err)
	}
	// FILTER ?n >= "B" keeps Bob/Carol/Dave; ORDER BY asc -> Bob, Carol; LIMIT 2.
	got := namesOf(t, results)
	want := []string{"Bob", "Carol"}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("combo: got %v, want %v", got, want)
	}
}

// --- helpers ---

// seedNames inserts triples mapping each name to a stable subject IRI.
func seedNames(t *testing.T, s *Store, names []string) {
	t.Helper()
	for _, n := range names {
		subj := NewIRI("http://example.com/" + n)
		if err := s.UpsertTriple(&Triple{
			Subject: subj, Predicate: NewIRI("http://schema.org/name"), Object: NewLiteral(n),
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// namesOf extracts the ordered ?n values from a SELECT result set.
func namesOf(t *testing.T, results []map[string]Term) []string {
	t.Helper()
	out := make([]string, len(results))
	for i, b := range results {
		term, ok := b["?n"]
		if !ok {
			t.Fatalf("binding missing ?n: %+v", b)
		}
		out[i] = term.Value
	}
	return out
}

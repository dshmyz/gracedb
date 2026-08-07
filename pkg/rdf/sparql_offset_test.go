package rdf

import "testing"

// TestSPARQLSelect_Offset verifies the OFFSET solution modifier skips the first
// N rows of the (ordered) result set.
func TestSPARQLSelect_Offset(t *testing.T) {
	s := newTestStore(t)
	seedNames(t, s, []string{"Alice", "Bob", "Carol", "Dave"})

	results, err := s.SPARQLSelect(
		"SELECT ?p ?n WHERE { ?p <http://schema.org/name> ?n } ORDER BY ?n OFFSET 2")
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 bindings after OFFSET 2, got %d", len(results))
	}
	got := namesOf(t, results)
	want := []string{"Carol", "Dave"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("OFFSET 2: position %d = %q, want %q (full=%v)", i, got[i], want[i], got)
		}
	}
}

// TestSPARQLSelect_OffsetWithoutOrder verifies OFFSET also applies when there is
// no ORDER BY (it just skips the first N bindings in natural order).
func TestSPARQLSelect_OffsetWithoutOrder(t *testing.T) {
	s := newTestStore(t)
	seedNames(t, s, []string{"Alice", "Bob", "Carol", "Dave"})

	results, err := s.SPARQLSelect(
		"SELECT ?p ?n WHERE { ?p <http://schema.org/name> ?n } OFFSET 1")
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 bindings after OFFSET 1, got %d", len(results))
	}
}

// TestSPARQLSelect_OffsetWithLimit verifies OFFSET is applied BEFORE LIMIT:
// SPARQL semantics are "skip OFFSET rows, then keep at most LIMIT".
func TestSPARQLSelect_OffsetWithLimit(t *testing.T) {
	s := newTestStore(t)
	seedNames(t, s, []string{"Alice", "Bob", "Carol", "Dave"})

	results, err := s.SPARQLSelect(
		"SELECT ?p ?n WHERE { ?p <http://schema.org/name> ?n } ORDER BY ?n OFFSET 1 LIMIT 2")
	if err != nil {
		t.Fatal(err)
	}
	got := namesOf(t, results)
	want := []string{"Bob", "Carol"} // skip Alice, then keep Bob+Carol
	if len(got) != 2 {
		t.Fatalf("expected 2 bindings after OFFSET 1 LIMIT 2, got %d (%v)", len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("OFFSET+LIMIT: position %d = %q, want %q (full=%v)", i, got[i], want[i], got)
		}
	}
}

// TestSPARQLSelect_OffsetPastEnd verifies an OFFSET larger than the result set
// yields no bindings rather than an error.
func TestSPARQLSelect_OffsetPastEnd(t *testing.T) {
	s := newTestStore(t)
	seedNames(t, s, []string{"Alice", "Bob"})

	results, err := s.SPARQLSelect(
		"SELECT ?p ?n WHERE { ?p <http://schema.org/name> ?n } OFFSET 10")
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 0 {
		t.Fatalf("expected 0 bindings after OFFSET 10, got %d", len(results))
	}
}

package rdf

import (
	"strconv"
	"strings"
	"testing"
)

// seedFactsFixture seeds a set of items, each with a type and a numeric value,
// plus optionally a label for a subset. Row model:
//
//	item:<name>  <#type>  "fruit"|"animal"
//	item:<name>  <#val>   "<number>"
//	item:<name>  <#label> "<label>"   (only some items)
func seedFactsFixture(t *testing.T, s *Store) {
	t.Helper()
	// Two groups so GROUP BY has something to split.
	rows := []struct{ item, typ, val, label string }{
		{"apple", "fruit", "3", "red"},
		{"banana", "fruit", "5", ""},
		{"orange", "fruit", "2", "orange"},
		{"cat", "animal", "4", ""},
		{"dog", "animal", "8", "woof"},
	}
	for _, r := range rows {
		subj := NewIRI("http://ex.com/item/" + r.item)
		if err := s.UpsertTriple(&Triple{
			Subject: subj, Predicate: NewIRI("http://ex.com/type"), Object: NewLiteral(r.typ),
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.UpsertTriple(&Triple{
			Subject: subj, Predicate: NewIRI("http://ex.com/val"), Object: NewLiteral(r.val),
		}); err != nil {
			t.Fatal(err)
		}
		if r.label != "" {
			if err := s.UpsertTriple(&Triple{
				Subject: subj, Predicate: NewIRI("http://ex.com/label"), Object: NewLiteral(r.label),
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// aggValue is a small helper: returns the value of binding ?v + strconv.
func aggInt(t *testing.T, results []map[string]Term, key string) []int {
	t.Helper()
	out := make([]int, len(results))
	for i, b := range results {
		term, ok := b[key]
		if !ok {
			t.Fatalf("binding %d missing %q: %+v", i, key, b)
		}
		v, err := strconv.Atoi(term.Value)
		if err != nil {
			t.Fatalf("binding %d key %q not an int: %q", i, key, term.Value)
		}
		out[i] = v
	}
	return out
}

// TestAggregate_GroupCount verifies GROUP BY + COUNT per group.
func TestAggregate_GroupCount(t *testing.T) {
	s := newTestStore(t)
	seedFactsFixture(t, s)

	results, err := s.SPARQLSelect(
		`SELECT ?type (COUNT(?item) AS ?c) WHERE { ?item <http://ex.com/type> ?type } GROUP BY ?type`)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 groups (fruit, animal), got %d: %+v", len(results), results)
	}
	countByType := map[string]int{}
	for _, b := range results {
		countByType[b["?type"].Value] = aggInt(t, []map[string]Term{b}, "?c")[0]
	}
	if countByType["fruit"] != 3 || countByType["animal"] != 2 {
		t.Errorf("GROUP COUNT: got %v, want fruit=3 animal=2", countByType)
	}
}

// TestAggregate_GroupSumAvg verifies SUM and AVG per group.
func TestAggregate_GroupSumAvg(t *testing.T) {
	s := newTestStore(t)
	seedFactsFixture(t, s)

	results, err := s.SPARQLSelect(
		`SELECT ?type (SUM(?v) AS ?s) (AVG(?v) AS ?a) WHERE { ?item <http://ex.com/type> ?type . ?item <http://ex.com/val> ?v } GROUP BY ?type`)
	if err != nil {
		t.Fatal(err)
	}
	sumByType := map[string]int{}
	avgByType := map[string]float64{}
	for _, b := range results {
		typ := b["?type"].Value
		sumByType[typ] = aggInt(t, []map[string]Term{b}, "?s")[0]
		if f, err := strconv.ParseFloat(b["?a"].Value, 64); err == nil {
			avgByType[typ] = f
		}
	}
	// fruit vals 3,5,2 -> sum 10 avg 3.333; animal 4,8 -> sum 12 avg 6
	if sumByType["fruit"] != 10 || sumByType["animal"] != 12 {
		t.Errorf("SUM: got %v, want fruit=10 animal=12", sumByType)
	}
	if avgByType["animal"] != 6 {
		t.Errorf("AVG animal: got %v, want 6", avgByType["animal"])
	}
	if avgByType["fruit"] < 3.3 || avgByType["fruit"] > 3.4 {
		t.Errorf("AVG fruit: got %v, want ~3.33", avgByType["fruit"])
	}
}

// TestAggregate_GroupMinMax verifies MIN/MAX on numeric group values.
func TestAggregate_GroupMinMax(t *testing.T) {
	s := newTestStore(t)
	seedFactsFixture(t, s)

	results, err := s.SPARQLSelect(
		`SELECT ?type (MIN(?v) AS ?min) (MAX(?v) AS ?max) WHERE { ?item <http://ex.com/type> ?type . ?item <http://ex.com/val> ?v } GROUP BY ?type`)
	if err != nil {
		t.Fatal(err)
	}
	minMax := map[string][2]string{}
	for _, b := range results {
		typ := b["?type"].Value
		minMax[typ] = [2]string{b["?min"].Value, b["?max"].Value}
	}
	// fruit min2 max5, animal min4 max8
	if minMax["fruit"] != [2]string{"2", "5"} {
		t.Errorf("FRUIT min/max: got %v, want [2 5]", minMax["fruit"])
	}
	if minMax["animal"] != [2]string{"4", "8"} {
		t.Errorf("ANIMAL min/max: got %v, want [4 8]", minMax["animal"])
	}
}

// TestAggregate_GroupConcat verifies GROUP_CONCAT joins with a space.
func TestAggregate_GroupConcat(t *testing.T) {
	s := newTestStore(t)
	seedFactsFixture(t, s)

	results, err := s.SPARQLSelect(
		`SELECT ?type (GROUP_CONCAT(?l) AS ?gc) WHERE { ?item <http://ex.com/type> ?type . ?item <http://ex.com/label> ?l } GROUP BY ?type`)
	if err != nil {
		t.Fatal(err)
	}
	gcByType := map[string]string{}
	for _, b := range results {
		gcByType[b["?type"].Value] = b["?gc"].Value
	}
	// fruit labels: red, orange (banana has none). GROUP_CONCAT order is not
	// guaranteed by SPARQL without an in-group ORDER BY, so assert membership.
	if !concatContains(gcByType["fruit"], "red") || !concatContains(gcByType["fruit"], "orange") {
		t.Errorf("GROUP_CONCAT fruit: got %q, want both red and orange", gcByType["fruit"])
	}
	if gcByType["animal"] != "woof" {
		t.Errorf("GROUP_CONCAT animal: got %q, want %q", gcByType["animal"], "woof")
	}
}

// concatContains reports whether a space-separated GROUP_CONCAT value contains
// the given token.
func concatContains(v, token string) bool {
	for _, f := range strings.Split(v, " ") {
		if f == token {
			return true
		}
	}
	return false
}

// TestAggregate_Sample verifies SAMPLE returns the first row's value in a group.
func TestAggregate_Sample(t *testing.T) {
	s := newTestStore(t)
	seedFactsFixture(t, s)

	results, err := s.SPARQLSelect(
		`SELECT ?type (SAMPLE(?item) AS ?sm) WHERE { ?item <http://ex.com/type> ?type } GROUP BY ?type`)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 sample rows, got %d", len(results))
	}
	for _, b := range results {
		if b["?sm"].Value == "" {
			t.Errorf("SAMPLE: empty sample for type %q", b["?type"].Value)
		}
	}
}

// TestAggregate_ImplicitSingleGroup verifies no GROUP BY but aggregates -> one row.
func TestAggregate_ImplicitSingleGroup(t *testing.T) {
	s := newTestStore(t)
	seedFactsFixture(t, s)

	results, err := s.SPARQLSelect(
		`SELECT (COUNT(*) AS ?t) WHERE { ?item <http://ex.com/type> ?type }`)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("implicit single group: expected 1 row, got %d: %+v", len(results), results)
	}
	if got := aggInt(t, results, "?t")[0]; got != 5 {
		t.Errorf("COUNT(*) total: got %d, want 5", got)
	}
}

// TestAggregate_CountStarVsVar verifies COUNT(*) counts all rows but COUNT(?o)
// only counts rows where the variable is bound.
func TestAggregate_CountStarVsVar(t *testing.T) {
	s := newTestStore(t)
	seedFactsFixture(t, s)

	results, err := s.SPARQLSelect(
		`SELECT (COUNT(*) AS ?all) (COUNT(?l) AS ?labelled) WHERE { ?item <http://ex.com/type> ?type . OPTIONAL { ?item <http://ex.com/label> ?l } }`)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 row, got %d", len(results))
	}
	vals := aggInt(t, results, "?all")
	labelled := aggInt(t, results, "?labelled")
	if vals[0] != 5 {
		t.Errorf("COUNT(*) got %d, want 5", vals[0])
	}
	if labelled[0] != 3 { // apple, orange, dog have labels
		t.Errorf("COUNT(?l) got %d, want 3", labelled[0])
	}
}

// TestAggregate_ASAliasKey verifies aggregation results carry the alias as the key.
func TestAggregate_ASAliasKey(t *testing.T) {
	s := newTestStore(t)
	seedFactsFixture(t, s)

	results, err := s.SPARQLSelect(
		`SELECT ?type (COUNT(?item) AS ?n_items) WHERE { ?item <http://ex.com/type> ?type } GROUP BY ?type`)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 groups, got %d", len(results))
	}
	for _, b := range results {
		if _, ok := b["?n_items"]; !ok {
			t.Errorf("missing alias ?n_items in %+v", b)
		}
	}
}

// TestAggregate_GroupOrderLimit verifies GROUP BY composes with ORDER BY and LIMIT.
func TestAggregate_GroupOrderLimit(t *testing.T) {
	s := newTestStore(t)
	seedFactsFixture(t, s)

	results, err := s.SPARQLSelect(
		`SELECT ?type (COUNT(?item) AS ?c) WHERE { ?item <http://ex.com/type> ?type } GROUP BY ?type ORDER BY DESC(?c) LIMIT 1`)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 row after LIMIT 1, got %d: %+v", len(results), results)
	}
	// fruit has count 3, animal 2 -> descending top is fruit
	if results[0]["?type"].Value != "fruit" {
		t.Errorf("ORDER BY DESC(?c): got top type %q, want fruit", results[0]["?type"].Value)
	}
}

// TestAggregate_GroupVarNotInSelect fails when a GROUP BY var is not projected.
func TestAggregate_GroupVarNotInSelect(t *testing.T) {
	s := newTestStore(t)
	seedFactsFixture(t, s)

	// ?type is grouped but NOT in SELECT (aggregation on ?item with alias on
	// something that isn't ?type would be ambiguous); the constraint rejects it.
	_, err := s.SPARQLSelect(
		`SELECT (COUNT(?item) AS ?c) WHERE { ?item <http://ex.com/type> ?type } GROUP BY ?type`)
	if err == nil {
		t.Fatal("expected error when GROUP BY var is not projected")
	}
}

// TestAggregate_NonNumericSkip verifies SUM/AVG skip non-numeric values.
func TestAggregate_NonNumericSkip(t *testing.T) {
	s := newTestStore(t)
	// Two rows, one with numeric val and one with a non-numeric literal.
	rows := []struct{ item, val string }{
		{"a", "10"},
		{"b", "x"}, // non-numeric
	}
	for _, r := range rows {
		if err := s.UpsertTriple(&Triple{
			Subject: NewIRI("http://ex.com/item/" + r.item), Predicate: NewIRI("http://ex.com/val"), Object: NewLiteral(r.val),
		}); err != nil {
			t.Fatal(err)
		}
	}
	results, err := s.SPARQLSelect(
		`SELECT (SUM(?v) AS ?s) WHERE { ?i <http://ex.com/val> ?v }`)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 row, got %d", len(results))
	}
	// Only numeric 10 counted; "x" skipped.
	if got := results[0]["?s"].Value; got != "10" {
		t.Errorf("SUM skipping non-numeric: got %q, want \"10\"", got)
	}
}

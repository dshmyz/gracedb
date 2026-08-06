package rdf

import "testing"

// TestNTermRoundTrip_NoFacets verifies that a plain literal with embedded
// special characters survives format -> parse without corruption (no datatype
// or language).
func TestNTermRoundTrip_PlainSpecialChars(t *testing.T) {
	original := NewLiteral("say \"hi\" \\ ok\nline2")
	formatted := formatNTerm(original)
	parsed, err := parseNTerm(formatted)
	if err != nil {
		t.Fatalf("parseNTerm(%q): %v", formatted, err)
	}
	if parsed.Kind != original.Kind || parsed.Value != original.Value {
		t.Errorf("plain round-trip mismatch:\n orig %+v\n got  %+v", original, parsed)
	}
}

// TestNTermRoundTrip_TypedAndLang verifies typed and language-tagged literals
// that contain quotes/backslashes survive the format/parse cycle.
func TestNTermRoundTrip_TypedAndLang(t *testing.T) {
	typed := NewTypedLiteral("a \"b\"\\c", "http://www.w3.org/2001/XMLSchema#string")
	lang := NewLangLiteral("say \"hi\"", "en")

	for _, original := range []Term{typed, lang} {
		formatted := formatNTerm(original)
		parsed, err := parseNTerm(formatted)
		if err != nil {
			t.Fatalf("parseNTerm(%q): %v", formatted, err)
		}
		if parsed.Kind != original.Kind ||
			parsed.Value != original.Value ||
			parsed.Datatype != original.Datatype ||
			parsed.Language != original.Language {
			t.Errorf("round-trip mismatch:\n orig %+v\n fmt  %s\n got  %+v", original, formatted, parsed)
		}
	}
}

// TestImportExport_RoundTrip drives the fix through the store: whatever we
// import can be re-exported and re-imported without losing or altering triples.
// A literal value containing quotes and a backslash would previously be mangled.
func TestImportExport_RoundTrip(t *testing.T) {
	s := newTestStore(t)

	want := &Triple{
		Subject:   NewIRI("http://ex/s"),
		Predicate: NewIRI("http://ex/p"),
		Object:    NewLiteral("we say \"hi\" and use \\ here"),
	}

	data, err := ExportNTriplesFrom([]*Triple{want})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ImportNTriples(data); err != nil {
		t.Fatalf("import: %v", err)
	}

	got, err := s.Query(TriplePattern{
		Subject:   termPtr(want.Subject),
		Predicate: termPtr(want.Predicate),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 triple after re-import, got %d", len(got))
	}
	if got[0].Object.Value != want.Object.Value {
		t.Errorf("object value mangled:\n want %q\n got  %q", want.Object.Value, got[0].Object.Value)
	}
	if got[0].Object.Datatype != want.Object.Datatype || got[0].Object.Language != want.Object.Language {
		t.Errorf("object facets mangled:\n want %+v\n got  %+v", want.Object, got[0].Object)
	}
}

// ExportNTriplesFrom formats triples the same way ExportNTriples would, without
// requiring a backing store. Keeps the test focused on serialization.
func ExportNTriplesFrom(triples []*Triple) (string, error) {
	var out string
	for _, t := range triples {
		out += formatNTriples(*t) + "\n"
	}
	return out, nil
}

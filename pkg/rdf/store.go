// Package rdf provides RDF triple store, SPARQL SELECT/ASK, RDFS inference,
// and SHACL-lite validation on top of a KVBackend.
package rdf

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/dshmyz/gracedb/pkg/store"
)

const (
	TermIRI     = "iri"
	TermLiteral = "literal"
	TermBNode   = "bnode"

	triplePrefix = "rdf:t:"
	subjIndex    = "rdf:s:"
	predIndex    = "rdf:p:"
	objIndex     = "rdf:o:"
	nsPrefix     = "rdf:ns:"
)

// Term is an RDF term.
type Term struct {
	Kind     string `json:"kind"`
	Value    string `json:"value"`
	Datatype string `json:"datatype,omitempty"`
	Language string `json:"language,omitempty"`
}

// Triple is an RDF triple.
type Triple struct {
	ID        string `json:"id"`
	Subject   Term   `json:"subject"`
	Predicate Term   `json:"predicate"`
	Object    Term   `json:"object"`
	Graph     string `json:"graph,omitempty"`
	Inferred  bool   `json:"inferred,omitempty"`
}

// TriplePattern is a pattern for querying triples. Nil = wildcard.
type TriplePattern struct {
	Subject   *Term
	Predicate *Term
	Object    *Term
	// SubjectVar/PredicateVar/ObjectVar carry the SPARQL variable name bound to
	// each position (with leading '?'), empty when the position is a constant.
	// They are only consulted by SPARQLSelect when materializing bindings, so
	// plain matchers (Query, matchesPattern) are unaffected.
	SubjectVar   string
	PredicateVar string
	ObjectVar    string
	Graph        string
	Inferred     *bool
	Limit        int
}

// NewIRI creates an IRI term.
func NewIRI(v string) Term {
	return Term{Kind: TermIRI, Value: strings.Trim(v, "<>")}
}

// NewLiteral creates a literal term.
func NewLiteral(v string) Term {
	return Term{Kind: TermLiteral, Value: v}
}

// NewTypedLiteral creates a typed literal.
func NewTypedLiteral(v, datatype string) Term {
	return Term{Kind: TermLiteral, Value: v, Datatype: datatype}
}

// NewLangLiteral creates a language-tagged literal.
func NewLangLiteral(v, lang string) Term {
	return Term{Kind: TermLiteral, Value: v, Language: lang}
}

// Store is an RDF triple store on a KVBackend.
type Store struct {
	kv         store.KVBackend
	namespaces map[string]string
}

// NewStore creates an RDF store.
func NewStore(kv store.KVBackend) *Store {
	s := &Store{
		kv:         kv,
		namespaces: make(map[string]string),
	}
	// Register builtin namespaces.
	s.namespaces["rdf"] = "http://www.w3.org/1999/02/22-rdf-syntax-ns#"
	s.namespaces["rdfs"] = "http://www.w3.org/2000/01/rdf-schema#"
	s.namespaces["xsd"] = "http://www.w3.org/2001/XMLSchema#"
	s.namespaces["owl"] = "http://www.w3.org/2002/07/owl#"
	s.namespaces["schema"] = "https://schema.org/"
	s.namespaces["foaf"] = "http://xmlns.com/foaf/0.1/"
	return s
}

// UpsertTriple inserts or replaces a triple.
func (s *Store) UpsertTriple(t *Triple) error {
	if t.ID == "" {
		t.ID = hashTriple(t)
	}

	return s.kv.Update(func(tx store.KVTxn) error {
		data, err := json.Marshal(t)
		if err != nil {
			return err
		}

		key := []byte(triplePrefix + t.ID)
		if err := tx.Set(key, data); err != nil {
			return err
		}

		// Indexes for fast lookup.
		if t.Subject.Kind == TermIRI {
			_ = tx.Set([]byte(subjIndex+t.Subject.Value+":"+t.ID), nil)
		}
		if t.Predicate.Kind == TermIRI {
			_ = tx.Set([]byte(predIndex+t.Predicate.Value+":"+t.ID), nil)
		}
		if t.Object.Kind == TermIRI || t.Object.Kind == TermLiteral {
			_ = tx.Set([]byte(objIndex+termKey(t.Object)+":"+t.ID), nil)
		}
		return nil
	})
}

// DeleteTriple removes a triple by ID.
func (s *Store) DeleteTriple(id string) error {
	return s.kv.Update(func(tx store.KVTxn) error {
		key := []byte(triplePrefix + id)
		val, err := tx.Get(key)
		if err != nil {
			return err
		}
		var t Triple
		if err := json.Unmarshal(val, &t); err != nil {
			return err
		}

		if err := tx.Delete(key); err != nil {
			return err
		}
		// Delete indexes.
		if t.Subject.Kind == TermIRI {
			_ = tx.Delete([]byte(subjIndex + t.Subject.Value + ":" + id))
		}
		if t.Predicate.Kind == TermIRI {
			_ = tx.Delete([]byte(predIndex + t.Predicate.Value + ":" + id))
		}
		if t.Object.Kind == TermIRI || t.Object.Kind == TermLiteral {
			_ = tx.Delete([]byte(objIndex + termKey(t.Object) + ":" + id))
		}
		return nil
	})
}

// GetTriple fetches a single triple by its ID. Returns an error when the ID
// does not exist.
func (s *Store) GetTriple(id string) (*Triple, error) {
	var out *Triple
	err := s.kv.View(func(tx store.KVTxn) error {
		val, err := tx.Get([]byte(triplePrefix + id))
		if err != nil {
			return err
		}
		var t Triple
		if err := json.Unmarshal(val, &t); err != nil {
			return err
		}
		out = &t
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Query returns triples matching a pattern.
func (s *Store) Query(pattern TriplePattern) ([]Triple, error) {
	var results []Triple

	err := s.kv.View(func(tx store.KVTxn) error {
		// Determine best index to use.
		if pattern.Subject != nil && pattern.Subject.Kind == TermIRI {
			prefix := subjIndex + pattern.Subject.Value + ":"
			return s.scanIndex(tx, prefix, pattern, &results)
		}
		if pattern.Predicate != nil && pattern.Predicate.Kind == TermIRI {
			prefix := predIndex + pattern.Predicate.Value + ":"
			return s.scanIndex(tx, prefix, pattern, &results)
		}
		if pattern.Object != nil {
			prefix := objIndex + termKey(*pattern.Object) + ":"
			return s.scanIndex(tx, prefix, pattern, &results)
		}

		// Full scan.
		it := tx.NewIterator([]byte(triplePrefix))
		defer it.Close()
		for ; it.Valid(); it.Next() {
			val := it.Value()
			var t Triple
			if err := json.Unmarshal(val, &t); err != nil {
				return err
			}
			if matchesPattern(t, pattern) {
				results = append(results, t)
			}
			if pattern.Limit > 0 && len(results) >= pattern.Limit {
				break
			}
		}
		return nil
	})
	return results, err
}

// SPARQLSelect executes a simplified SPARQL SELECT.
func (s *Store) SPARQLSelect(query string) ([]map[string]Term, error) {
	patterns, variables, mods, err := parseSimplifiedSPARQL(query)
	if err != nil {
		return nil, err
	}
	if len(patterns) == 0 {
		return nil, nil
	}

	bindings := []map[string]Term{{}}

	for _, p := range patterns {
		var next []map[string]Term
		for _, b := range bindings {
			// Fill in bound variables into pattern using the variable names
			// the user actually wrote in the query.
			resolved := p
			if resolved.Subject == nil && p.SubjectVar != "" {
				if v, ok := b[p.SubjectVar]; ok {
					resolved.Subject = &v
				}
			}
			if resolved.Predicate == nil && p.PredicateVar != "" {
				if v, ok := b[p.PredicateVar]; ok {
					resolved.Predicate = &v
				}
			}
			if resolved.Object == nil && p.ObjectVar != "" {
				if v, ok := b[p.ObjectVar]; ok {
					resolved.Object = &v
				}
			}

			triples, err := s.Query(resolved)
			if err != nil {
				continue
			}
			for _, t := range triples {
				newBinding := copyMap(b)
				if p.Subject == nil && p.SubjectVar != "" {
					newBinding[p.SubjectVar] = t.Subject
				}
				if p.Predicate == nil && p.PredicateVar != "" {
					newBinding[p.PredicateVar] = t.Predicate
				}
				if p.Object == nil && p.ObjectVar != "" {
					newBinding[p.ObjectVar] = t.Object
				}
				next = append(next, newBinding)
			}
		}
		bindings = next
	}

	// Project only requested variables.
	if len(variables) > 0 {
		for i, b := range bindings {
			proj := make(map[string]Term)
			for _, v := range variables {
				if val, ok := b[v]; ok {
					proj[v] = val
				}
			}
			bindings[i] = proj
		}
	}

	// Apply solution modifiers: FILTER, then ORDER BY, then LIMIT.
	if mods.FilterVal != nil && mods.FilterVar != "" {
		filtered := bindings[:0]
		for _, b := range bindings {
			if t, ok := b[mods.FilterVar]; ok && evalFilter(t, mods.FilterOp, *mods.FilterVal) {
				filtered = append(filtered, b)
			}
		}
		bindings = filtered
	}
	if mods.OrderVar != "" {
		bindings = sortBindings(bindings, mods.OrderVar, mods.OrderDesc)
	}
	if mods.Limit > 0 && len(bindings) > mods.Limit {
		bindings = bindings[:mods.Limit]
	}

	return bindings, nil
}

// evalFilter evaluates a single comparison between a bound term and a filter
// value. Numeric terms compare numerically when both sides parse as numbers;
// otherwise they compare as strings.
func evalFilter(got Term, op string, want Term) bool {
	cmp := compareTerms(got, want)
	switch op {
	case "=":
		return cmp == 0
	case "!=":
		return cmp != 0
	case "<":
		return cmp < 0
	case "<=":
		return cmp <= 0
	case ">":
		return cmp > 0
	case ">=":
		return cmp >= 0
	}
	return false
}

// compareTerms returns -1, 0 or 1 comparing two terms. When both values parse
// as numbers they compare numerically; otherwise they compare as strings.
func compareTerms(a, b Term) int {
	af, aok := parseFloat(a.Value)
	bf, bok := parseFloat(b.Value)
	if aok && bok {
		switch {
		case af < bf:
			return -1
		case af > bf:
			return 1
		default:
			return 0
		}
	}
	return strings.Compare(a.Value, b.Value)
}

// parseFloat parses a value as a float64 if it looks numeric.
func parseFloat(v string) (float64, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

// sortBindings orders bindings by the value of a bound variable, ascending or
// descending.
func sortBindings(bindings []map[string]Term, varName string, desc bool) []map[string]Term {
	sort.SliceStable(bindings, func(i, j int) bool {
		ti, iok := bindings[i][varName]
		tj, jok := bindings[j][varName]
		if !iok || !jok {
			return false
		}
		cmp := compareTerms(ti, tj)
		if desc {
			return cmp > 0
		}
		return cmp < 0
	})
	return bindings
}

// SPARQLAsk executes a simplified SPARQL ASK query.
func (s *Store) SPARQLAsk(query string) (bool, error) {
	results, err := s.SPARQLSelect(query)
	if err != nil {
		return false, err
	}
	return len(results) > 0, nil
}

// RegisterNamespace adds a prefix-to-URI mapping.
func (s *Store) RegisterNamespace(prefix, uri string) {
	s.namespaces[prefix] = uri
}

// ExpandPrefix expands a prefixed name to full IRI.
func (s *Store) ExpandPrefix(prefixed string) string {
	parts := strings.SplitN(prefixed, ":", 2)
	if len(parts) != 2 {
		return prefixed
	}
	if uri, ok := s.namespaces[parts[0]]; ok {
		return uri + parts[1]
	}
	return prefixed
}

// Count returns the number of triples.
func (s *Store) Count() (int, error) {
	count := 0
	err := s.kv.View(func(tx store.KVTxn) error {
		it := tx.NewIterator([]byte(triplePrefix))
		defer it.Close()
		for ; it.Valid(); it.Next() {
			count++
		}
		return nil
	})
	return count, err
}

// ImportNTriples imports N-Triples format data.
func (s *Store) ImportNTriples(data string) (int, error) {
	lines := strings.Split(data, "\n")
	count := 0
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		t, err := parseNTriplesLine(line)
		if err != nil {
			return count, fmt.Errorf("parse line: %w", err)
		}
		if err := s.UpsertTriple(t); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

// ExportNTriples exports all triples in N-Triples format.
func (s *Store) ExportNTriples() (string, error) {
	triples, err := s.Query(TriplePattern{})
	if err != nil {
		return "", err
	}
	var lines []string
	for _, t := range triples {
		lines = append(lines, formatNTriples(t))
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n"), nil
}

func (s *Store) scanIndex(tx store.KVTxn, prefix string, pattern TriplePattern, results *[]Triple) error {
	it := tx.NewIterator([]byte(prefix))
	defer it.Close()

	for ; it.Valid(); it.Next() {
		key := it.Key()
		id := string(key[len(prefix):])

		val, err := tx.Get([]byte(triplePrefix + id))
		if err != nil {
			continue
		}
		var t Triple
		if err := json.Unmarshal(val, &t); err != nil {
			return err
		}
		if matchesPattern(t, pattern) {
			*results = append(*results, t)
		}
		if pattern.Limit > 0 && len(*results) >= pattern.Limit {
			break
		}
	}
	return nil
}

func matchesPattern(t Triple, p TriplePattern) bool {
	if p.Subject != nil && !termsEqual(t.Subject, *p.Subject) {
		return false
	}
	if p.Predicate != nil && !termsEqual(t.Predicate, *p.Predicate) {
		return false
	}
	if p.Object != nil && !termsEqual(t.Object, *p.Object) {
		return false
	}
	if p.Graph != "" && t.Graph != p.Graph {
		return false
	}
	if p.Inferred != nil && t.Inferred != *p.Inferred {
		return false
	}
	return true
}

func resolvePattern(p TriplePattern, bindings map[string]Term) TriplePattern {
	resolved := p
	if p.Subject != nil && p.Subject.Kind == "" {
		if b, ok := bindings["?s"]; ok {
			resolved.Subject = &Term{Kind: b.Kind, Value: b.Value}
		}
	}
	if p.Object != nil && p.Object.Kind == "" {
		if b, ok := bindings["?o"]; ok {
			resolved.Object = &Term{Kind: b.Kind, Value: b.Value}
		}
	}
	return resolved
}

func termsEqual(a, b Term) bool {
	if a.Kind != b.Kind {
		return false
	}
	if a.Datatype != b.Datatype {
		return false
	}
	if a.Language != b.Language {
		return false
	}
	return a.Value == b.Value
}

func termKey(t Term) string {
	if t.Language != "" {
		return t.Value + "@" + t.Language
	}
	return t.Value
}

// hashTerm yields a stable string that distinguishes two RDF terms even when
// they share a Value but differ in Kind, Datatype, or Language — e.g. the
// plain literal "5", the typed literal "5"^^xsd:integer, and the
// language-tagged literal "5"@en. Folding every facet into the hash prevents
// distinct triples from silently colliding to the same ID.
func hashTerm(t Term) string {
	return fmt.Sprintf("%s|%s|%s|%s", t.Kind, t.Datatype, t.Language, t.Value)
}

func hashTriple(t *Triple) string {
	h := sha256.Sum256([]byte(hashTerm(t.Subject) + "|" + hashTerm(t.Predicate) + "|" + hashTerm(t.Object)))
	return hex.EncodeToString(h[:8])
}

func copyMap(m map[string]Term) map[string]Term {
	out := make(map[string]Term)
	for k, v := range m {
		out[k] = v
	}
	return out
}

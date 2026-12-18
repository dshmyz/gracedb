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
	"sync"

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
	nsMu       sync.RWMutex
	namespaces map[string]string
}

// NewStore creates an RDF store.
func NewStore(kv store.KVBackend) *Store {
	s := &Store{
		kv:         kv,
		namespaces: builtinNamespaces(),
	}
	// Restore user-registered namespaces persisted in the KV backend.
	_ = s.ReloadNamespaces()
	return s
}

func builtinNamespaces() map[string]string {
	return map[string]string{
		"rdf":    "http://www.w3.org/1999/02/22-rdf-syntax-ns#",
		"rdfs":   "http://www.w3.org/2000/01/rdf-schema#",
		"xsd":    "http://www.w3.org/2001/XMLSchema#",
		"owl":    "http://www.w3.org/2002/07/owl#",
		"schema": "https://schema.org/",
		"foaf":   "http://xmlns.com/foaf/0.1/",
	}
}

// ReloadNamespaces replaces the in-memory namespace table with the builtin
// defaults plus the user-registered mappings currently stored in the KV
// backend. It is safe to call concurrently with ExpandPrefix and
// RegisterNamespace; on read error the existing table is left untouched.
func (s *Store) ReloadNamespaces() error {
	s.nsMu.Lock()
	defer s.nsMu.Unlock()

	namespaces := builtinNamespaces()
	if err := s.kv.View(func(tx store.KVTxn) error {
		it := tx.NewIterator([]byte(nsPrefix))
		defer it.Close()
		for ; it.Valid(); it.Next() {
			key := it.Key()
			prefix := string(key[len(nsPrefix):])
			namespaces[prefix] = string(it.Value())
		}
		return nil
	}); err != nil {
		return err
	}
	s.namespaces = namespaces
	return nil
}

// tripleIndexKeys returns the secondary index keys for a triple.
func tripleIndexKeys(t *Triple) [][]byte {
	var keys [][]byte
	if t.Subject.Kind == TermIRI {
		keys = append(keys, []byte(subjIndex+t.Subject.Value+":"+t.ID))
	}
	if t.Predicate.Kind == TermIRI {
		keys = append(keys, []byte(predIndex+t.Predicate.Value+":"+t.ID))
	}
	if t.Object.Kind == TermIRI || t.Object.Kind == TermLiteral {
		keys = append(keys, []byte(objIndex+termKey(t.Object)+":"+t.ID))
	}
	return keys
}

// UpsertTriple inserts or replaces a triple.
func (s *Store) UpsertTriple(t *Triple) error {
	if t.ID == "" {
		t.ID = hashTriple(t)
	}

	return s.kv.Update(func(tx store.KVTxn) error {
		key := []byte(triplePrefix + t.ID)
		// Remove the previous version's index keys before writing the new
		// ones so a changed subject/predicate/object cannot leave stale keys.
		if val, err := tx.Get(key); err == nil {
			var old Triple
			if err := json.Unmarshal(val, &old); err != nil {
				return err
			}
			for _, k := range tripleIndexKeys(&old) {
				if err := tx.Delete(k); err != nil {
					return err
				}
			}
		} else if err != store.ErrKVNotFound {
			return err
		}

		data, err := json.Marshal(t)
		if err != nil {
			return err
		}
		if err := tx.Set(key, data); err != nil {
			return err
		}

		// Indexes for fast lookup.
		for _, k := range tripleIndexKeys(t) {
			if err := tx.Set(k, nil); err != nil {
				return err
			}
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
		for _, k := range tripleIndexKeys(&t) {
			if err := tx.Delete(k); err != nil {
				return err
			}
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
	groups, variables, mods, err := parseSimplifiedSPARQL(query)
	if err != nil {
		return nil, err
	}
	if len(groups) == 0 {
		return nil, nil
	}

	// Evaluate each union branch independently from an empty seed, applying any
	// OPTIONAL groups inside, then merge: the result set is the union of all
	// branches' bindings (deduplicated).
	var bindings []map[string]Term
	for _, g := range groups {
		groupResult, err := s.evalGroup(g)
		if err != nil {
			return nil, err
		}
		bindings = mergeBindings(bindings, groupResult)
	}

	// GROUP BY + aggregation happens before solution-modifier filtering: the
	// aggregate bindings must exist before FILTER/ORDER BY/OFFSET/LIMIT apply.
	bindings, err = s.execGrouped(bindings, variables, mods)
	if err != nil {
		return nil, err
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

	// Apply solution modifiers: FILTER, then ORDER BY, then OFFSET, then LIMIT.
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
	if mods.Offset > 0 {
		if mods.Offset >= len(bindings) {
			return []map[string]Term{}, nil
		}
		bindings = bindings[mods.Offset:]
	}
	if mods.Limit > 0 && len(bindings) > mods.Limit {
		bindings = bindings[:mods.Limit]
	}

	return bindings, nil
}

// evalGroup evaluates one WHERE branch: the main conjunctive patterns, then each
// OPTIONAL { ... } group as a left outer join (rows are kept even when the
// optional patterns do not match, with the optional variables left unbound).
func (s *Store) evalGroup(g whereGroup) ([]map[string]Term, error) {
	bindings, err := s.evalPatternGroup(g.main)
	if err != nil {
		return nil, err
	}
	for _, opt := range g.optional {
		bindings = s.applyOptional(bindings, opt)
	}
	return bindings, nil
}

// applyOptional performs a left outer join of each input binding with an
// OPTIONAL group: every way to extend the binding that satisfies the optional
// patterns is emitted; if none exists, the original binding is kept as-is.
func (s *Store) applyOptional(bindings []map[string]Term, opt []TriplePattern) []map[string]Term {
	var out []map[string]Term
	for _, b := range bindings {
		extended, ok := s.tryExtend(b, opt)
		if ok {
			out = append(out, extended...)
		} else {
			out = append(out, b)
		}
	}
	return out
}

// tryExtend returns every binding that extends seed by satisfying the given
// conjunctive patterns, and whether at least one extension exists.
func (s *Store) tryExtend(seed map[string]Term, patterns []TriplePattern) ([]map[string]Term, bool) {
	results := []map[string]Term{seed}
	for _, p := range patterns {
		var next []map[string]Term
		for _, b := range results {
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
		if len(next) == 0 {
			return nil, false // no extension satisfies this pattern
		}
		results = next
	}
	return results, true
}

// evalPatternGroup runs a single conjunctive group of triple patterns against an
// empty seed binding, returning every satisfying binding (SPARQL join semantics).
// Each union branch is evaluated through this function.
func (s *Store) evalPatternGroup(patterns []TriplePattern) ([]map[string]Term, error) {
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

	return bindings, nil
}

// execGrouped applies GROUP BY aggregation to a full result set. When there are
// aggregation expressions, each group collapses to a single binding holding its
// group-key variable values plus one value per aggregate alias. With no
// GROUP BY, the whole set is a single implicit group. When there is a GROUP BY
// but no aggregates, bindings are deduplicated by group key. The caller then
// projects only the requested variables.
func (s *Store) execGrouped(bindings []map[string]Term, variables []string, mods solutionModifiers) ([]map[string]Term, error) {
	if len(mods.Aggregates) == 0 && len(mods.GroupVars) == 0 {
		return bindings, nil
	}

	// Constraint: every GROUP BY variable must be projected (appear either as a
	// bare select var or an aggregate alias). Otherwise the result would expose
	// an unprojected grouping column.
	for _, gv := range mods.GroupVars {
		found := false
		for _, v := range variables {
			if v == gv {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("SPARQL: GROUP BY variable %s must appear in SELECT", gv)
		}
	}

	groups := map[string][]map[string]Term{}
	order := []string{}
	for _, b := range bindings {
		key := groupKey(b, mods.GroupVars)
		if _, ok := groups[key]; !ok {
			order = append(order, key)
		}
		groups[key] = append(groups[key], b)
	}

	out := make([]map[string]Term, 0, len(order))
	outMembers := make([][]map[string]Term, 0, len(order))
	for _, key := range order {
		members := groups[key]
		row := map[string]Term{}
		// Group-key variables take their value from the first member's binding.
		for _, gv := range mods.GroupVars {
			if t, ok := members[0][gv]; ok {
				row[gv] = t
			}
		}
		// Aggregate aliases.
		for _, ag := range mods.Aggregates {
			row["?"+ag.asVar] = evalAggregate(members, ag)
		}
		out = append(out, row)
		outMembers = append(outMembers, members)
	}

	// HAVING filters group rows, referencing either a recomputed aggregate
	// (over the group's members) or a projected alias.
	if mods.Having != nil {
		h := mods.Having
		filtered := out[:0]
		for i, row := range out {
			var got *Term
			if h.isAggregate {
				t := evalAggregate(outMembers[i], h.aggExpr)
				got = &t
			} else if t, ok := row[h.varName]; ok {
				cp := t
				got = &cp
			}
			if got != nil && evalFilter(*got, h.op, h.rhs) {
				filtered = append(filtered, row)
			}
		}
		out = filtered
	}
	return out, nil
}

// groupKey renders a stable key for a binding across the given GROUP BY vars.
// With no vars, every binding shares the empty key (single implicit group).
func groupKey(b map[string]Term, groupVars []string) string {
	var sb strings.Builder
	for _, gv := range groupVars {
		if t, ok := b[gv]; ok {
			sb.WriteString(t.Kind)
			sb.WriteByte('|')
			sb.WriteString(t.Value)
		}
		sb.WriteByte(0)
	}
	return sb.String()
}

// evalAggregate computes one aggregate expression over a group's members.
func evalAggregate(members []map[string]Term, ag aggregateExpr) Term {
	switch ag.fn {
	case "COUNT":
		return countAgg(members, ag.varOr)
	case "SUM":
		return numericFold(members, ag.varOr, false)
	case "AVG":
		return numericFold(members, ag.varOr, true)
	case "MIN":
		return extremum(members, ag.varOr, false)
	case "MAX":
		return extremum(members, ag.varOr, true)
	case "GROUP_CONCAT":
		return groupConcat(members, ag.varOr)
	case "SAMPLE":
		return sample(members, ag.varOr)
	}
	return Term{}
}

// countAgg counts group members: COUNT(*) counts every row; COUNT(?v) counts
// only rows where the variable is bound.
func countAgg(members []map[string]Term, varOr string) Term {
	if varOr == "*" {
		return NewTypedLiteral(strconv.Itoa(len(members)), "")
	}
	n := 0
	for _, b := range members {
		if _, ok := b[varOr]; ok {
			n++
		}
	}
	return NewTypedLiteral(strconv.Itoa(n), "")
}

// numericFold sums (avg=false) or averages (avg=true) the bound numeric values
// in a group, skipping non-numeric values silently.
func numericFold(members []map[string]Term, varOr string, avg bool) Term {
	var sum float64
	n := 0
	for _, b := range members {
		t, ok := b[varOr]
		if !ok {
			continue
		}
		if f, ok := parseFloat(t.Value); ok {
			sum += f
			n++
		}
	}
	if avg {
		if n == 0 {
			return NewLiteral("0")
		}
		return NewLiteral(formatFloat(sum / float64(n)))
	}
	return NewLiteral(formatFloat(sum))
}

// extremum returns the min (max=false) or max (max=true) bound value in a
// group, using the same term ordering as compareTerms.
func extremum(members []map[string]Term, varOr string, max bool) Term {
	var best *Term
	for _, b := range members {
		t, ok := b[varOr]
		if !ok {
			continue
		}
		if best == nil {
			cp := t
			best = &cp
			continue
		}
		cmp := compareTerms(t, *best)
		if max && cmp > 0 || !max && cmp < 0 {
			cp := t
			best = &cp
		}
	}
	if best == nil {
		return Term{}
	}
	return *best
}

// groupConcat joins the bound values in a group with a space separator.
func groupConcat(members []map[string]Term, varOr string) Term {
	var parts []string
	for _, b := range members {
		if t, ok := b[varOr]; ok {
			parts = append(parts, t.Value)
		}
	}
	return NewLiteral(strings.Join(parts, " "))
}

// sample returns the first member's bound value.
func sample(members []map[string]Term, varOr string) Term {
	for _, b := range members {
		if t, ok := b[varOr]; ok {
			return t
		}
	}
	return Term{}
}

// formatFloat renders a float compactly, avoiding trailing ".000000".
func formatFloat(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// mergeBindings appends the bindings in add into acc, dropping full duplicates
// (two bindings equal on every bound variable) so the UNION result is a set.
func mergeBindings(acc, add []map[string]Term) []map[string]Term {
	seen := make(map[string]bool, len(acc))
	for _, b := range acc {
		seen[bindingKey(b)] = true
	}
	for _, b := range add {
		k := bindingKey(b)
		if seen[k] {
			continue
		}
		seen[k] = true
		acc = append(acc, b)
	}
	return acc
}

// bindingKey renders a stable unique key for a binding so full duplicates can be
// detected during UNION merging.
func bindingKey(b map[string]Term) string {
	vars := make([]string, 0, len(b))
	for v := range b {
		vars = append(vars, v)
	}
	sort.Strings(vars)
	var sb strings.Builder
	for _, v := range vars {
		sb.WriteString(v)
		sb.WriteByte('=')
		sb.WriteString(b[v].Kind)
		sb.WriteByte('|')
		sb.WriteString(b[v].Value)
		sb.WriteByte(0)
	}
	return sb.String()
}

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

// RegisterNamespace persists a prefix-to-URI mapping and updates the in-memory
// lookup table. Registered namespaces survive store re-creation over the same
// KV backend.
func (s *Store) RegisterNamespace(prefix, uri string) error {
	s.nsMu.Lock()
	defer s.nsMu.Unlock()
	if err := s.kv.Update(func(tx store.KVTxn) error {
		return tx.Set([]byte(nsPrefix+prefix), []byte(uri))
	}); err != nil {
		return err
	}
	s.namespaces[prefix] = uri
	return nil
}

// ExpandPrefix expands a prefixed name to full IRI.
func (s *Store) ExpandPrefix(prefixed string) string {
	parts := strings.SplitN(prefixed, ":", 2)
	if len(parts) != 2 {
		return prefixed
	}
	s.nsMu.RLock()
	uri, ok := s.namespaces[parts[0]]
	s.nsMu.RUnlock()
	if ok {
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

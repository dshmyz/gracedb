package rdf

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// solutionModifiers carries the post-query solution modifiers we support on a
// simplified subset: FILTER (comparison on one projected variable), ORDER BY
// (one variable, ASC/DESC), GROUP BY (one or more variables), aggregation
// expressions projected via AS, OFFSET and LIMIT. Zero values mean "not
// present".
type solutionModifiers struct {
	FilterVar string // variable being filtered, e.g. "?n"
	FilterOp  string // "=", "!=", "<", "<=", ">", ">="
	FilterVal *Term  // literal/IRI the variable is compared against

	OrderVar  string // variable to order by, e.g. "?n" ("" = no ORDER BY)
	OrderDesc bool

	GroupVars  []string        // GROUP BY ?a ?b (normalized, with leading '?')
	Aggregates []aggregateExpr // projected aggregation expressions (SELECT (fn(?) AS ?alias))
	Having     *havingClause   // HAVING <cond> on aggregated groups (optional)

	Offset int // >0 = skip this many leading rows
	Limit  int // >0 = apply LIMIT
}

// aggregateExpr is one `(fn(arg) AS ?alias)` aggregation projected in SELECT.
type aggregateExpr struct {
	fn    string // COUNT | SUM | MIN | MAX | AVG | GROUP_CONCAT | SAMPLE
	varOr string // input variable "?o", or "*" (COUNT only)
	asVar string // alias without the leading '?', e.g. "c"
}

// havingClause is a post-group filter. Its left side is either an aggregate
// call (isAggregate, recomputed over each group's members) or a projected alias
// variable (varName, looked up in the assembled group row).
type havingClause struct {
	isAggregate bool
	aggExpr     aggregateExpr
	varName     string // normalized alias with leading '?', when !isAggregate
	op          string // "=", "!=", "<", "<=", ">", ">="
	rhs         Term
}

// whereGroup is one alternation branch of the WHERE clause: a conjunctive run of
// triple patterns plus any OPTIONAL { ... } groups that extend matching rows via
// a left outer join.
type whereGroup struct {
	main     []TriplePattern   // conjunctive patterns (must match)
	optional [][]TriplePattern // OPTIONAL groups, each a left-outer-join extension
}

// parseSimplifiedSPARQL parses a simplified SPARQL query.
// Supports: SELECT ?var WHERE { ... } and ASK WHERE { ... }, with optional
// FILTER(...) inside the WHERE block, a top-level `{ ... } UNION { ... }`
// alternation, OPTIONAL { ... } left-outer-join groups, and trailing
// ORDER BY / OFFSET / LIMIT solution modifiers.
// The returned groups are the union branches: each group is a whereGroup whose
// main patterns are joined conjunctively and whose optional groups extend rows.
func parseSimplifiedSPARQL(query string) ([]whereGroup, []string, solutionModifiers, error) {
	query = strings.TrimSpace(query)
	upper := strings.ToUpper(query)

	var vars []string
	var mods solutionModifiers

	if strings.HasPrefix(upper, "SELECT") {
		// Extract variables (and any aggregation expressions) from SELECT.
		whereIdx := strings.Index(query, "WHERE")
		if whereIdx < 0 {
			whereIdx = strings.Index(query, "{")
		}
		if whereIdx >= 0 {
			selectPart := strings.TrimSpace(query[7:whereIdx])
			vars, mods.Aggregates = parseSelectProjections(selectPart)
		}
	} else if strings.HasPrefix(upper, "ASK") {
		// ASK has no variables to project.
	}

	// Extract WHERE clause.
	whereStart := strings.Index(query, "{")
	if whereStart < 0 {
		return nil, vars, solutionModifiers{}, fmt.Errorf("invalid SPARQL: missing WHERE { } block")
	}

	// Solution modifiers can appear after the closing brace (ORDER BY/LIMIT).
	// Find the matching close by scanning for the FIRST '}' that follows ANY
	// FILTER(...) group, so quoted/grouped braces inside FILTER don't confuse it.
	tailMods, bodyEnd, err := parseTailModifiers(query)
	if err != nil {
		return nil, vars, solutionModifiers{}, err
	}
	tailMods.Aggregates = mods.Aggregates
	mods = tailMods
	whereClause := query[whereStart+1 : bodyEnd]

	// Pull the FILTER(...) predicate out of the WHERE body, then split any
	// top-level UNION branches before triple parsing.
	body, filter, err := extractFilterAndSplitUnion(whereClause)
	if err != nil {
		return nil, vars, solutionModifiers{}, err
	}
	if filter != nil {
		mods.FilterVar, mods.FilterOp, mods.FilterVal = filter.Var, filter.Op, filter.Val
	}

	var groups []whereGroup
	for _, branch := range body {
		g, err := parseWhereBranch(branch)
		if err != nil {
			return nil, vars, solutionModifiers{}, err
		}
		groups = append(groups, g)
	}

	return groups, vars, mods, nil
}

// parseWhereBranch parses one union branch into a whereGroup, splitting out any
// top-level OPTIONAL { ... } groups from the main conjunctive patterns.
func parseWhereBranch(branch string) (whereGroup, error) {
	parts := splitOptionalGroups(branch)
	mainPatterns, err := parseTriplePatterns(parts.main)
	if err != nil {
		return whereGroup{}, err
	}
	g := whereGroup{main: mainPatterns}
	for _, opt := range parts.optional {
		p, err := parseTriplePatterns(opt)
		if err != nil {
			return whereGroup{}, err
		}
		g.optional = append(g.optional, p)
	}
	return g, nil
}

// optionalParts carries the result of splitting a branch: the main triple
// section and each OPTIONAL group's inner contents, in order.
type optionalParts struct {
	main     string
	optional []string
}

// splitOptionalGroups splits a branch body on top-level OPTIONAL { ... } groups,
// returning the main patterns (with the groups removed) and each OPTIONAL
// group's inner content in order.
func splitOptionalGroups(branch string) optionalParts {
	trimmed := strings.TrimSpace(branch)
	if trimmed == "" {
		return optionalParts{}
	}

	upper := strings.ToUpper(trimmed)
	inQuotes, inAngle := false, false
	depth := 0

	var optOpen []struct{ kw, brace int } // in-flight OPTIONAL groups (stack)

	// Build the main text by dropping the OPTIONAL groups. We record the raw
	// spans to excise and remember their inner contents.
	type span struct{ start, end int }
	var drop []span
	innerOf := map[int]string{} // open index -> inner content

	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		switch {
		case c == '"':
			inQuotes = !inQuotes
		case c == '<':
			inAngle = true
		case c == '>':
			inAngle = false
		case (c == '{' || c == '(') && !inQuotes && !inAngle:
			if depth == 0 && c == '{' {
				if ks, ok := keywordStart(upper, i, "OPTIONAL"); ok {
					optOpen = append(optOpen, struct{ kw, brace int }{ks, i}) // span starts at the keyword
				}
			}
			depth++
		case (c == '}' || c == ')') && !inQuotes && !inAngle:
			depth--
			if depth == 0 && len(optOpen) > 0 {
				g := optOpen[len(optOpen)-1]
				optOpen = optOpen[:len(optOpen)-1]
				innerOf[g.kw] = trimmed[g.brace+1 : i] // inner content (excl. braces)
				drop = append(drop, span{g.kw, i})
			}
		}
	}

	var main strings.Builder
	pos := 0
	for _, sp := range drop {
		if sp.start > pos {
			main.WriteString(trimmed[pos:sp.start])
		}
		pos = sp.end + 1
	}
	if pos < len(trimmed) {
		main.WriteString(trimmed[pos:])
	}
	// Rebuild optional list in original order.
	ordered := make([]string, 0, len(drop))
	for _, sp := range drop {
		ordered = append(ordered, strings.TrimSpace(innerOf[sp.start]))
	}

	return optionalParts{main: strings.TrimSpace(main.String()), optional: ordered}
}

// keywordStart reports whether the standalone keyword kw immediately precedes
// offset i (i points just beyond the keyword-slot, at the following `{`) in s,
// after skipping whitespace, and returns the keyword's start index. It rejects
// alphanumeric-prefixed tokens such as "XOPTIONAL" so they do not match.
func keywordStart(s string, i int, kw string) (int, bool) {
	// Skip whitespace immediately before i.
	j := i - 1
	for j >= 0 {
		switch s[j] {
		case ' ', '\t', '\n', '\r':
			j--
			continue
		}
		break
	}
	start := j - len(kw) + 1
	if start < 0 {
		return 0, false
	}
	if s[start:j+1] != kw {
		return 0, false
	}
	if start-1 >= 0 {
		prev := s[start-1]
		if prev >= 'A' && prev <= 'Z' || prev >= 'a' && prev <= 'z' || prev >= '0' && prev <= '9' || prev == '_' {
			return 0, false
		}
	}
	return start, true
}

func parseTriplePatterns(clause string) ([]TriplePattern, error) {
	var patterns []TriplePattern
	clause = strings.TrimSpace(clause)

	// Split by '.' to get individual triple patterns.
	parts := splitByDot(clause)
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		p, err := parseTriplePattern(part)
		if err != nil {
			return nil, err
		}
		patterns = append(patterns, p)
	}
	return patterns, nil
}

func parseTriplePattern(s string) (TriplePattern, error) {
	tokens := tokenizeSPARQL(s)
	if len(tokens) < 3 {
		return TriplePattern{}, fmt.Errorf("invalid triple pattern: %s", s)
	}

	subj := parseTerm(tokens[0])
	pred := parseTerm(tokens[1])
	obj := parseTerm(tokens[2])

	p := TriplePattern{}
	// Variables (empty Kind) become nil in pattern (wildcard); remember the
	// bound variable name so SPARQLSelect can project under the user's name.
	// Normalize '$' to '?' so WHERE and SELECT agree on the key.
	varName := func(tok string) string {
		if strings.HasPrefix(tok, "?") || strings.HasPrefix(tok, "$") {
			return "?" + tok[1:]
		}
		return tok
	}
	if subj.Kind != "" {
		p.Subject = &subj
	} else {
		p.SubjectVar = varName(tokens[0])
	}
	if pred.Kind != "" {
		p.Predicate = &pred
	} else {
		p.PredicateVar = varName(tokens[1])
	}
	if obj.Kind != "" {
		p.Object = &obj
	} else {
		p.ObjectVar = varName(tokens[2])
	}

	return p, nil
}

func tokenizeSPARQL(s string) []string {
	var tokens []string
	var current strings.Builder
	inQuotes := false
	inAngle := false

	for _, r := range s {
		switch {
		case r == '"':
			inQuotes = !inQuotes
			current.WriteRune(r)
		case r == '<':
			inAngle = true
			current.WriteRune(r)
		case r == '>':
			inAngle = false
			current.WriteRune(r)
		case unicode.IsSpace(r) && !inQuotes && !inAngle:
			if current.Len() > 0 {
				tokens = append(tokens, current.String())
				current.Reset()
			}
		default:
			current.WriteRune(r)
		}
	}
	if current.Len() > 0 {
		tokens = append(tokens, current.String())
	}
	return tokens
}

func parseTerm(s string) Term {
	s = strings.TrimSpace(s)

	// Variable.
	if strings.HasPrefix(s, "?") || strings.HasPrefix(s, "$") {
		return Term{Kind: "", Value: s} // Empty kind = variable
	}

	// IRI.
	if strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">") {
		return NewIRI(s[1 : len(s)-1])
	}

	// Prefixed name.
	if idx := strings.Index(s, ":"); idx > 0 {
		return Term{Kind: TermIRI, Value: s}
	}

	// Literal.
	if strings.HasPrefix(s, "\"") {
		val := strings.Trim(s, "\"")
		return NewLiteral(val)
	}

	return Term{Kind: TermIRI, Value: s}
}

func splitByDot(s string) []string {
	var parts []string
	var current strings.Builder
	inQuotes := false
	inAngle := false

	for _, r := range s {
		switch {
		case r == '"':
			inQuotes = !inQuotes
			current.WriteRune(r)
		case r == '<':
			inAngle = true
			current.WriteRune(r)
		case r == '>':
			inAngle = false
			current.WriteRune(r)
		case r == '.' && !inQuotes && !inAngle:
			parts = append(parts, current.String())
			current.Reset()
		default:
			current.WriteRune(r)
		}
	}
	if current.Len() > 0 {
		parts = append(parts, current.String())
	}
	return parts
}

// filterExpr is a single-variable comparison FILTER.
type filterExpr struct {
	Var string // normalized variable, e.g. "?n"
	Op  string // "=", "!=", "<", "<=", ">", ">="
	Val *Term  // literal/IRI term the variable is compared against
}

// parseSelectProjections scans the SELECT projection list, extracting bare
// variables into vars and `(fn(arg) AS ?alias)` aggregation expressions into
// aggs. Aggregation aliases are also appended to vars so they are projected,
// with the leading '?' prefix (the aggregate assembles the value under that key).
func parseSelectProjections(selectPart string) (vars []string, aggs []aggregateExpr) {
	selectPart = strings.TrimSpace(selectPart)
	i := 0
	for i < len(selectPart) {
		c := selectPart[i]
		switch {
		case c == '(':
			// Parse an aggregation expression group: (FN(arg) AS ?alias).
			close := findCloseBrace(selectPart, i)
			if close < 0 {
				return vars, aggs // malformed; bail out, caller sees no group
			}
			inner := selectPart[i+1 : close]
			ag, ok := parseAggregateExpr(inner)
			if ok {
				aggs = append(aggs, ag)
				vars = append(vars, "?"+ag.asVar)
			}
			i = close + 1
		case c == '?' || c == '$':
			// A bare variable token.
			j := i + 1
			for j < len(selectPart) && isVarChar(selectPart[j]) {
				j++
			}
			vars = append(vars, "?"+selectPart[i+1:j])
			i = j
		default:
			// Skip whitespace and other punctuation.
			i++
		}
	}
	return vars, aggs
}

// isVarChar reports whether r is a valid SPARQL variable name character.
func isVarChar(r byte) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_'
}

// parseAggregateExpr parses the inner content of an aggregation projection,
// e.g. `COUNT(?o) AS ?c` or `COUNT(*) AS ?t`, into an aggregateExpr. Returns ok
// false when the shape does not match a supported aggregation.
func parseAggregateExpr(inner string) (aggregateExpr, bool) {
	// Split at the case-insensitive " AS " separator.
	up := strings.ToUpper(inner)
	asIdx := strings.Index(up, " AS ")
	if asIdx < 0 {
		return aggregateExpr{}, false
	}
	expr := strings.TrimSpace(inner[:asIdx])
	alias := strings.TrimSpace(inner[asIdx+4:])
	if !isVar(alias) {
		return aggregateExpr{}, false
	}

	// expr = FN(arg). Find the open paren for the function call.
	open := strings.Index(expr, "(")
	close := strings.LastIndex(expr, ")")
	if open < 0 || close < 0 || close != len(expr)-1 {
		return aggregateExpr{}, false
	}
	fn := strings.ToUpper(strings.TrimSpace(expr[:open]))
	arg := strings.TrimSpace(expr[open+1 : close])

	switch fn {
	case "COUNT", "SUM", "MIN", "MAX", "AVG", "GROUP_CONCAT", "SAMPLE":
	default:
		return aggregateExpr{}, false
	}
	if arg == "*" {
		if fn != "COUNT" {
			return aggregateExpr{}, false // only COUNT(*) is meaningful
		}
		return aggregateExpr{fn: fn, varOr: "*", asVar: alias[1:]}, true
	}
	if !isVar(arg) {
		return aggregateExpr{}, false
	}
	return aggregateExpr{fn: fn, varOr: normalizeVar(arg), asVar: alias[1:]}, true
}

// tailModifiers are parsed from the text that trails the WHERE block.
var (
	orderByRe = regexp.MustCompile(`(?i)ORDER\s+BY\s+(DESC\s*\(\s*)?(\?|\$)([A-Za-z0-9_]+)\s*\)?`)
	offsetRe  = regexp.MustCompile(`(?i)OFFSET\s+(\d+)`)
	limitRe   = regexp.MustCompile(`(?i)LIMIT\s+(\d+)`)
)

// splitGroupBy parses a `GROUP BY <var>[,<var>...]` clause from the modifier
// tail, returning the normalized variable names.
func splitGroupBy(tail string) []string {
	up := strings.ToUpper(tail)
	idx := strings.Index(up, "GROUP BY")
	if idx < 0 {
		return nil
	}
	rest := tail[idx+len("GROUP BY"):]
	// Stop at the next solution modifier keyword.
	end := len(rest)
	for _, kw := range []string{" HAVING ", " ORDER ", " OFFSET ", " LIMIT "} {
		if k := strings.Index(strings.ToUpper(rest), kw); k >= 0 && k < end {
			end = k
		}
	}
	rest = rest[:end]
	var vars []string
	for _, f := range strings.Fields(rest) {
		f = strings.TrimSuffix(f, ",")
		if isVar(f) {
			vars = append(vars, normalizeVar(f))
		}
	}
	return vars
}

// findCloseBrace returns the index of the matching closing brace/paren for the
// opening bracket at open, skipping brackets inside quoted strings and
// angle-bracket IRIs. Opening braces/parens increment depth; their closing
// counterparts decrement it, so a FILTER(...) group nested in the WHERE block
// is balanced rather than mistaken for the block close.
func findCloseBrace(s string, open int) int {
	inQuotes, inAngle := false, false
	depth := 0
	for i := open; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"':
			inQuotes = !inQuotes
		case c == '<':
			inAngle = true
		case c == '>':
			inAngle = false
		case (c == '{' || c == '(') && !inQuotes && !inAngle:
			depth++
		case (c == '}' || c == ')') && !inQuotes && !inAngle:
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// parseTailModifiers parses optional ORDER BY / OFFSET / LIMIT solution
// modifiers that trail the WHERE block. It returns the modifiers and the index
// of the WHERE closing brace (so the caller can slice out the WHERE body).
func parseTailModifiers(query string) (solutionModifiers, int, error) {
	open := strings.Index(query, "{")
	if open < 0 {
		return solutionModifiers{}, 0, fmt.Errorf("invalid SPARQL: missing WHERE { } block")
	}
	close := findCloseBrace(query, open)
	if close < 0 {
		return solutionModifiers{}, 0, fmt.Errorf("invalid SPARQL: missing closing }")
	}

	var mods solutionModifiers
	tail := query[close+1:]

	if m := offsetRe.FindStringSubmatch(tail); m != nil {
		if n, err := strconv.Atoi(strings.TrimSpace(m[1])); err == nil && n > 0 {
			mods.Offset = n
		}
	}

	if m := limitRe.FindStringSubmatch(tail); m != nil {
		if n, err := strconv.Atoi(strings.TrimSpace(m[1])); err == nil && n > 0 {
			mods.Limit = n
		}
	}
	if m := orderByRe.FindStringSubmatch(tail); m != nil {
		mods.OrderVar = "?" + m[3]
		mods.OrderDesc = m[1] != ""
	}

	mods.GroupVars = splitGroupBy(tail)

	// HAVING <cond> — a parenthesized comparison on aggregated groups.
	if idx := strings.Index(strings.ToUpper(tail), "HAVING"); idx >= 0 {
		if h := parseHavingClause(tail[idx:]); h != nil {
			mods.Having = h
		}
	}

	return mods, close, nil
}

// parseHavingClause parses a `HAVING (<cond>)` clause. The condition's left
// side may be an aggregate call (COUNT(?x)) or a projected alias variable
// (?c); the right side is a literal/IRI compared with the standard operators.
func parseHavingClause(rest string) *havingClause {
	open := strings.Index(rest, "(")
	if open < 0 {
		return nil
	}
	openIdx := open
	closeIdx := findCloseBrace(rest, openIdx)
	if closeIdx < 0 {
		return nil
	}
	inner := strings.TrimSpace(rest[openIdx+1 : closeIdx])
	if inner == "" {
		return nil
	}

	// Locate the comparison operator (longest first).
	opIdx, op := -1, ""
	for _, cand := range []string{"<=", ">=", "!=", "=", "<", ">"} {
		if i := strings.Index(inner, cand); i > 0 {
			// Prefer the earliest operator to keep aggregate calls intact when
			// the fn name itself contains no operator symbols (it won't).
			if opIdx < 0 || i < opIdx {
				opIdx, op = i, cand
			}
		}
	}
	if opIdx < 0 {
		return nil
	}
	left := strings.TrimSpace(inner[:opIdx])
	right := strings.TrimSpace(inner[opIdx+len(op):])

	h := &havingClause{op: op}
	if ag, ok := parseBareAggregate(left); ok {
		h.isAggregate = true
		h.aggExpr = ag
	} else if isVar(left) {
		h.varName = normalizeVar(left)
	} else {
		return nil // unsupported left side
	}

	rhs := parseTerm(right)
	if rhs.Kind == "" {
		return nil // right side must be a constant
	}
	h.rhs = rhs
	return h
}

// parseBareAggregate parses a bare aggregate call like `COUNT(?x)` (no AS
// alias) into an aggregateExpr, with empty asVar. Returns ok false when the
// shape is not a supported aggregate call.
func parseBareAggregate(s string) (aggregateExpr, bool) {
	open := strings.Index(s, "(")
	close := strings.LastIndex(s, ")")
	if open < 0 || close < 0 || close != len(s)-1 {
		return aggregateExpr{}, false
	}
	fn := strings.ToUpper(strings.TrimSpace(s[:open]))
	arg := strings.TrimSpace(s[open+1 : close])
	switch fn {
	case "COUNT", "SUM", "MIN", "MAX", "AVG", "GROUP_CONCAT", "SAMPLE":
	default:
		return aggregateExpr{}, false
	}
	if arg == "*" {
		if fn != "COUNT" {
			return aggregateExpr{}, false
		}
		return aggregateExpr{fn: fn, varOr: "*"}, true
	}
	if !isVar(arg) {
		return aggregateExpr{}, false
	}
	return aggregateExpr{fn: fn, varOr: normalizeVar(arg)}, true
}

// extractFilterAndSplitUnion removes an optional top-level FILTER(...) group
// from the WHERE body and then splits the body into top-level UNION branches.
// When there is no UNION, body contains a single branch holding the whole
// (filter-stripped) clause. Each returned branch is the inner content of one
// `{ ... }` alternation member, ready for triple-pattern parsing.
func extractFilterAndSplitUnion(clause string) ([]string, *filterExpr, error) {
	// Pull out a single FILTER(...) comparison group first (shared across branches).
	filter, rest := extractFilter(clause)

	// Split on top-level `} UNION {` boundaries (brace-depth 0). The legacy
	// non-union body has no wrapping braces, so it stays a single branch.
	branches := splitUnionBranches(rest)
	if len(branches) == 0 {
		return nil, nil, fmt.Errorf("invalid SPARQL: empty WHERE body")
	}
	return branches, filter, nil
}

// splitUnionBranches splits a WHERE body on top-level UNION alternations. Each
// branch is a `{ ... }` group; the returned strings are the groups' inner
// contents, or the whole body unchanged when it is a single ungrouped clause.
func splitUnionBranches(clause string) []string {
	trimmed := strings.TrimSpace(clause)
	if trimmed == "" {
		return nil
	}

	// Collect the byte start of each top-level UNION keyword. At brace-depth 0,
	// a `}` followed (over whitespace) by the UNION keyword marks a boundary;
	// branches are sliced between consecutive keyword positions.
	upper := strings.ToUpper(trimmed)
	var unions []int
	inQuotes, inAngle := false, false
	depth := 0
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		switch {
		case c == '"':
			inQuotes = !inQuotes
		case c == '<':
			inAngle = true
		case c == '>':
			inAngle = false
		case (c == '{' || c == '(') && !inQuotes && !inAngle:
			depth++
		case (c == '}' || c == ')') && !inQuotes && !inAngle:
			depth--
			if depth == 0 && unionFollows(upper, trimmed, i+1) {
				unions = append(unions, nextNonSpace(trimmed, i+1))
			}
		}
	}

	if len(unions) == 0 {
		// No UNION: a single group. Strip one level of wrapping braces if present
		// (they appear when the whole body is bracketed), else return as-is.
		return []string{unwrapSingleGroup(trimmed)}
	}

	const kwLen = len("UNION")
	branches := make([]string, 0, len(unions)+1)
	branches = append(branches, unwrapSingleGroup(trimmed[:unions[0]]))
	for k := 0; k < len(unions)-1; k++ {
		branches = append(branches, unwrapSingleGroup(trimmed[unions[k]+kwLen:unions[k+1]]))
	}
	branches = append(branches, unwrapSingleGroup(trimmed[unions[len(unions)-1]+kwLen:]))
	return branches
}

// unionFollows reports whether the next non-whitespace token at or after from
// (in the case-normalized s) is the standalone UNION keyword, delimited so that
// e.g. "UNIONIZED" or "XUNION" do not match.
func unionFollows(s, raw string, from int) bool {
	i := nextNonSpace(raw, from)
	if i < 0 || i+5 > len(s) {
		return false
	}
	if s[i:i+5] != "UNION" {
		return false
	}
	after := i + 5
	if after < len(s) {
		next := s[after]
		if next >= 'A' && next <= 'Z' || next >= 'a' && next <= 'z' || next >= '0' && next <= '9' || next == '_' {
			return false // part of a longer identifier
		}
	}
	return true
}

// nextNonSpace returns the index of the first non-space rune at or after from
// in s, or -1 when none exists.
func nextNonSpace(s string, from int) int {
	for i := from; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\n', '\r':
			continue
		}
		return i
	}
	return -1
}

// unwrapSingleGroup strips one level of wrapping `{ ... }` from a branch when
// present, so triple-pattern parsing sees the inner content. Trims the result.
func unwrapSingleGroup(branch string) string {
	branch = strings.TrimSpace(branch)
	if strings.HasPrefix(branch, "{") {
		if c := findCloseBrace(branch, 0); c == len(branch)-1 {
			return strings.TrimSpace(branch[1:c])
		}
	}
	return branch
}

// extractFilter finds a FILTER(<var> <op> <value>) group in the WHERE body and
// returns it. The remaining body (with the group removed) is returned as rest.
func extractFilter(clause string) (*filterExpr, string) {
	upper := strings.ToUpper(clause)
	idx := strings.Index(upper, "FILTER")
	if idx < 0 {
		return nil, clause
	}
	open := strings.Index(clause[idx:], "(")
	if open < 0 {
		return nil, clause
	}
	openIdx := idx + open
	closeIdx := findCloseBrace(clause, openIdx)
	if closeIdx < 0 {
		return nil, clause
	}
	inner := strings.TrimSpace(clause[openIdx+1 : closeIdx])
	if expr, ok := parseFilterExpr(inner); ok {
		rest := strings.TrimSpace(clause[:idx] + clause[closeIdx+1:])
		// If the FILTER sat between two triple patterns, the join can leave a
		// stray ". ." — collapse it so pattern splitting stays sane.
		rest = strings.ReplaceAll(rest, ". .", ".")
		rest = strings.ReplaceAll(rest, "..", ".")
		return expr, rest
	}
	// Malformed filter: drop the group but keep the rest parseable.
	return nil, strings.TrimSpace(clause[:idx] + clause[closeIdx+1:])
}

// parseFilterExpr parses "<var> <op> <value>" into a filterExpr. Only a literal
// or IRI right-hand side is supported (a variable RHS is rejected).
func parseFilterExpr(inner string) (*filterExpr, bool) {
	for _, op := range []string{"<=", ">=", "!=", "=", "<", ">"} {
		if i := strings.Index(inner, op); i > 0 {
			left := strings.TrimSpace(inner[:i])
			right := strings.TrimSpace(inner[i+len(op):])
			if !isVar(left) {
				continue
			}
			val := parseTerm(right)
			if val.Kind == "" { // right side is a variable: unsupported
				return nil, false
			}
			return &filterExpr{Var: normalizeVar(left), Op: op, Val: &val}, true
		}
	}
	return nil, false
}

func isVar(s string) bool {
	return strings.HasPrefix(s, "?") || strings.HasPrefix(s, "$")
}

func normalizeVar(s string) string {
	if strings.HasPrefix(s, "?") || strings.HasPrefix(s, "$") {
		return "?" + s[1:]
	}
	return s
}

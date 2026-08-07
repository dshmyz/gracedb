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
// (one variable, ASC/DESC) and LIMIT. Their zero values mean "not present".
type solutionModifiers struct {
	FilterVar string // variable being filtered, e.g. "?n"
	FilterOp  string // "=", "!=", "<", "<=", ">", ">="
	FilterVal *Term  // literal/IRI the variable is compared against

	OrderVar  string // variable to order by, e.g. "?n" ("" = no ORDER BY)
	OrderDesc bool

	Limit int // >0 = apply LIMIT
}

// parseSimplifiedSPARQL parses a simplified SPARQL query.
// Supports: SELECT ?var WHERE { ... } and ASK WHERE { ... }, with optional
// FILTER(...) inside the WHERE block and trailing ORDER BY ?var / LIMIT N
// solution modifiers.
func parseSimplifiedSPARQL(query string) ([]TriplePattern, []string, solutionModifiers, error) {
	query = strings.TrimSpace(query)
	upper := strings.ToUpper(query)

	var vars []string

	if strings.HasPrefix(upper, "SELECT") {
		// Extract variables from SELECT.
		whereIdx := strings.Index(query, "WHERE")
		if whereIdx < 0 {
			whereIdx = strings.Index(query, "{")
		}
		if whereIdx >= 0 {
			selectPart := strings.TrimSpace(query[7:whereIdx])
			for _, v := range strings.Fields(selectPart) {
				if strings.HasPrefix(v, "?") || strings.HasPrefix(v, "$") {
					// Normalize both '$' and '?' to '?' so the projection key
					// matches the variable names used in the WHERE clause.
					vars = append(vars, "?"+v[1:])
				}
			}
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
	mods, bodyEnd, err := parseTailModifiers(query)
	if err != nil {
		return nil, vars, solutionModifiers{}, err
	}
	whereClause := query[whereStart+1 : bodyEnd]

	// Pull the FILTER(...) predicate out of the WHERE body before triple parsing.
	patterns, filter, err := parseWhereClause(whereClause)
	if err != nil {
		return nil, vars, solutionModifiers{}, err
	}
	if filter != nil {
		mods.FilterVar, mods.FilterOp, mods.FilterVal = filter.Var, filter.Op, filter.Val
	}

	return patterns, vars, mods, nil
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

// tailModifiers are parsed from the text that trails the WHERE block.
var (
	orderByRe = regexp.MustCompile(`(?i)ORDER\s+BY\s+(DESC\s*\(\s*)?(\?|\$)([A-Za-z0-9_]+)\s*\)?`)
	limitRe   = regexp.MustCompile(`(?i)LIMIT\s+(\d+)`)
)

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

// parseTailModifiers parses optional ORDER BY / LIMIT solution modifiers that
// trail the WHERE block. It returns the modifiers and the index of the WHERE
// closing brace (so the caller can slice out the WHERE body).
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

	if m := limitRe.FindStringSubmatch(tail); m != nil {
		if n, err := strconv.Atoi(strings.TrimSpace(m[1])); err == nil && n > 0 {
			mods.Limit = n
		}
	}
	if m := orderByRe.FindStringSubmatch(tail); m != nil {
		mods.OrderVar = "?" + m[3]
		mods.OrderDesc = m[1] != ""
	}

	return mods, close, nil
}

// parseWhereClause splits a WHERE body into its triple patterns and an optional
// FILTER(...) comparison group.
func parseWhereClause(clause string) ([]TriplePattern, *filterExpr, error) {
	filter, rest := extractFilter(clause)
	patterns, err := parseTriplePatterns(rest)
	if err != nil {
		return nil, nil, err
	}
	return patterns, filter, nil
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

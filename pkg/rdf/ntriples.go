package rdf

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// parseNTriplesLine parses a single N-Triples line.
// Format: <subject> <predicate> <object> .
// or: <subject> <predicate> "literal" .
// or: <subject> <predicate> "literal"@lang .
// or: <subject> <predicate> "literal"^^<datatype> .
func parseNTriplesLine(line string) (*Triple, error) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return nil, nil
	}
	if !strings.HasSuffix(line, " .") {
		return nil, fmt.Errorf("n-triples line must end with ' .': %s", line)
	}
	line = strings.TrimSpace(line[:len(line)-2])

	tokens := parseNTriplesTokens(line)
	if len(tokens) < 3 {
		return nil, fmt.Errorf("expected 3 tokens, got %d", len(tokens))
	}

	subj, err := parseNTerm(tokens[0])
	if err != nil {
		return nil, fmt.Errorf("parse subject: %w", err)
	}
	pred, err := parseNTerm(tokens[1])
	if err != nil {
		return nil, fmt.Errorf("parse predicate: %w", err)
	}
	obj, err := parseNTerm(tokens[2])
	if err != nil {
		return nil, fmt.Errorf("parse object: %w", err)
	}

	return &Triple{
		ID:        tripleID(subj, pred, obj),
		Subject:   subj,
		Predicate: pred,
		Object:    obj,
	}, nil
}

func tripleID(s, p, o Term) string {
	h := sha256.Sum256([]byte(hashTerm(s) + "|" + hashTerm(p) + "|" + hashTerm(o)))
	return hex.EncodeToString(h[:8])
}

func parseNTriplesTokens(line string) []string {
	var tokens []string
	i := 0
	for i < len(line) {
		// Skip whitespace.
		for i < len(line) && line[i] == ' ' {
			i++
		}
		if i >= len(line) {
			break
		}

		if line[i] == '<' {
			// IRI.
			j := strings.Index(line[i:], ">")
			if j < 0 {
				break
			}
			tokens = append(tokens, line[i:i+j+1])
			i += j + 1
		} else if line[i] == '"' {
			// Literal. The closing quote is a real terminator only when it is
			// not escaped (preceded by an even number of backslashes).
			j := i + 1
			for j < len(line) {
				if line[j] == '"' {
					slashes := 0
					for k := j - 1; k >= i && line[k] == '\\'; k-- {
						slashes++
					}
					if slashes%2 == 0 {
						j++
						break
					}
				}
				j++
			}
			// Check for language tag or datatype.
			if j < len(line) && line[j] == '@' {
				k := j + 1
				for k < len(line) && (line[k] >= 'a' && line[k] <= 'z' || line[k] >= 'A' && line[k] <= 'Z' || line[k] >= '0' && line[k] <= '9' || line[k] == '-') {
					k++
				}
				tokens = append(tokens, line[i:k])
				i = k
			} else if j < len(line) && line[j:j+2] == "^^" {
				k := j + 2
				if k < len(line) && line[k] == '<' {
					end := strings.Index(line[k:], ">")
					if end >= 0 {
						k += end + 1
						tokens = append(tokens, line[i:k])
						i = k
					} else {
						tokens = append(tokens, line[i:])
						i = len(line)
					}
				} else {
					tokens = append(tokens, line[i:])
					i = len(line)
				}
			} else {
				tokens = append(tokens, line[i:j])
				i = j
			}
		} else {
			// Unknown token.
			j := i
			for j < len(line) && line[j] != ' ' {
				j++
			}
			tokens = append(tokens, line[i:j])
			i = j
		}
	}
	return tokens
}

func parseNTerm(s string) (Term, error) {
	if strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">") {
		return NewIRI(s[1 : len(s)-1]), nil
	}
	if strings.HasPrefix(s, "\"") {
		// Locate the closing quote that is not part of an escape sequence.
		// A quote is a real terminator only when preceded by an even number of
		// backslashes (""\" -> escaped quote inside the value, "\\\"" -> end).
		i := 1
		for i < len(s) {
			if s[i] == '"' {
				slashes := 0
				for j := i - 1; j >= 1 && s[j] == '\\'; j-- {
					slashes++
				}
				if slashes%2 == 0 {
					break
				}
			}
			i++
		}
		if i >= len(s) {
			return Term{}, fmt.Errorf("unterminated literal: %s", s)
		}

		val := unescapeLiteral(s[1:i])
		rest := s[i+1:]

		switch {
		case rest == "":
			return NewLiteral(val), nil
		case strings.HasPrefix(rest, "@"):
			return NewLangLiteral(val, strings.TrimPrefix(rest, "@")), nil
		case strings.HasPrefix(rest, "^^"):
			dt := strings.TrimPrefix(rest, "^^")
			dt = strings.TrimPrefix(dt, "<")
			dt = strings.TrimSuffix(dt, ">")
			return NewTypedLiteral(val, dt), nil
		default:
			return Term{}, fmt.Errorf("unexpected literal suffix: %s", rest)
		}
	}
	return Term{}, fmt.Errorf("unknown term format: %s", s)
}

// unescapeLiteral converts N-Triples escape sequences back into the characters
// they represent. It processes a single pass so that "\\" (which represents a
// literal backslash) is not re-escaped when followed by '"' or another '\'.
func unescapeLiteral(s string) string {
	if !strings.Contains(s, "\\") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case '\\':
				b.WriteByte('\\')
				i++
			case '"':
				b.WriteByte('"')
				i++
			case 'n':
				b.WriteByte('\n')
				i++
			case 'r':
				b.WriteByte('\r')
				i++
			case 't':
				b.WriteByte('\t')
				i++
			default:
				b.WriteByte(s[i])
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// formatNTriples formats a triple in N-Triples syntax.
func formatNTriples(t Triple) string {
	subj := formatNTerm(t.Subject)
	pred := formatNTerm(t.Predicate)
	obj := formatNTerm(t.Object)
	return fmt.Sprintf("%s %s %s .", subj, pred, obj)
}

func formatNTerm(t Term) string {
	switch t.Kind {
	case TermIRI:
		return "<" + t.Value + ">"
	case TermBNode:
		return "_:" + t.Value
	case TermLiteral:
		if t.Language != "" {
			return fmt.Sprintf("\"%s\"@%s", escapeLiteral(t.Value), t.Language)
		}
		if t.Datatype != "" {
			return fmt.Sprintf("\"%s\"^^<%s>", escapeLiteral(t.Value), t.Datatype)
		}
		return fmt.Sprintf("\"%s\"", escapeLiteral(t.Value))
	default:
		return fmt.Sprintf("\"%s\"", t.Value)
	}
}

func escapeLiteral(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\"", "\\\"")
	s = strings.ReplaceAll(s, "\n", "\\n")
	s = strings.ReplaceAll(s, "\r", "\\r")
	s = strings.ReplaceAll(s, "\t", "\\t")
	return s
}

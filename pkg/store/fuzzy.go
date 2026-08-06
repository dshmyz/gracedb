package store

// levenshtein computes the edit distance between two strings. It operates on
// Unicode code points (runes) rather than bytes, so a single CJK character
// counts as one edit instead of three.
func levenshtein(a, b string) int {
	ar, br := []rune(a), []rune(b)
	if len(ar) == 0 {
		return len(br)
	}
	if len(br) == 0 {
		return len(ar)
	}

	// Only need last two rows.
	prev := make([]int, len(br)+1)
	curr := make([]int, len(br)+1)

	for j := 0; j <= len(br); j++ {
		prev[j] = j
	}

	for i := 1; i <= len(ar); i++ {
		curr[0] = i
		for j := 1; j <= len(br); j++ {
			cost := 1
			if ar[i-1] == br[j-1] {
				cost = 0
			}
			curr[j] = min3(curr[j-1]+1, prev[j]+1, prev[j-1]+cost)
		}
		prev, curr = curr, prev
	}

	return prev[len(br)]
}

func min3(a, b, c int) int {
	if a < b && a < c {
		return a
	}
	if b < c {
		return b
	}
	return c
}

// fuzzyMatch finds tokens in candidates within edit distance of maxDist.
func fuzzyMatch(query string, candidates []string, maxDist int) []string {
	var matches []string
	seen := make(map[string]bool)
	for _, c := range candidates {
		if seen[c] {
			continue
		}
		if levenshtein(query, c) <= maxDist {
			matches = append(matches, c)
			seen[c] = true
		}
	}
	return matches
}

package store

import "testing"

// TestLevenshtein_UnicodeRuneDistance verifies the edit distance is computed
// over runes (characters) rather than bytes. A one-character difference between
// two CJK strings should cost 1, not len(utf8 char) = 3.
func TestLevenshtein_UnicodeRuneDistance(t *testing.T) {
	// "你好" vs "你好吗": one extra character.
	if d := levenshtein("你好", "你好吗"); d != 1 {
		t.Errorf("expected distance 1 between 你好 and 你好吗, got %d", d)
	}
	// "苹果" vs "香蕉": both characters differ -> distance 2.
	if d := levenshtein("苹果", "香蕉"); d != 2 {
		t.Errorf("expected distance 2 between 苹果 and 香蕉, got %d", d)
	}
	// One substitution of a multi-byte character -> 1.
	if d := levenshtein("好", "坏"); d != 1 {
		t.Errorf("expected distance 1 between 好 and 坏, got %d", d)
	}
	// ASCII sanity: unchanged behavior.
	if d := levenshtein("kitten", "sitting"); d != 3 {
		t.Errorf("expected distance 3 (ASCII), got %d", d)
	}
}

// TestFuzzyMatch_UnicodeMaxDist drives the fix through fuzzyMatch: a single
// character substitution between two CJK words must be within maxDist 1.
func TestFuzzyMatch_UnicodeMaxDist(t *testing.T) {
	got := fuzzyMatch("苹国", []string{"苹果"}, 1)
	if len(got) != 1 {
		t.Errorf("expected fuzzyMatch to find 苹果 within dist 1, got %v", got)
	}
}

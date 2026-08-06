package store

import "testing"

// TestPhraseSearch_RequiresAdjacency verifies that a quoted phrase does not
// match a document that merely contains all the words in a different order or
// with other words in between. Previously searchPhrase only intersected the
// per-term document sets, so "quick fox" would match a doc containing
// "quick dog then fox" even though the words are not adjacent.
func TestPhraseSearch_RequiresAdjacency(t *testing.T) {
	s := newFTSStore(t)
	coll, _ := s.CreateCollection("phrase")

	// Adjacent: "quick fox" — should match the quoted phrase.
	adjID, _ := s.Upsert("phrase", "adj", []float32{0.1}, "the quick fox runs fast", nil, nil)
	_ = s.IndexFTS(coll.ID, adjID, "the quick fox runs fast")

	// Non-adjacent: both words present but separated — must NOT match.
	sepID, _ := s.Upsert("phrase", "sep", []float32{0.2}, "quick dog then fox", nil, nil)
	_ = s.IndexFTS(coll.ID, sepID, "quick dog then fox")

	ids, err := s.SearchFTSWithOptions(coll.ID, "\"quick fox\"", FTSSearchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if contains(ids, sepID) {
		t.Errorf("phrase matched non-adjacent doc %q (content 'quick dog then fox')", sepID)
	}
	if !contains(ids, adjID) {
		t.Errorf("phrase did not match adjacent doc %q (content 'the quick fox runs fast')", adjID)
	}
}

func contains(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

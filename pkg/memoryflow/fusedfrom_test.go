package memoryflow

import (
	"testing"
)

// TestExistingMergedFrom_JSONDecodedSlice reproduces the real-store integration
// gap: a merged_from list stored as []string comes back from JSON decoding as
// []any. existingMergedFrom must tolerate both shapes, otherwise
// ConsolidationTrace sees no members over a real badger-backed DB.
func TestExistingMergedFrom_JSONDecodedSlice(t *testing.T) {
	// Shape produced by json.Unmarshal of {"merged_from":["a2","a3"]}.
	meta := map[string]any{"merged_from": []any{"a2", "a3"}}
	got := existingMergedFrom(meta)
	if len(got) != 2 || got[0] != "a2" || got[1] != "a3" {
		t.Errorf("expected [a2 a3] from JSON-decoded []any, got %v", got)
	}
}

// TestExistingMergedFrom_NativeSlice keeps the in-memory (fake-DB) path working.
func TestExistingMergedFrom_NativeSlice(t *testing.T) {
	meta := map[string]any{"merged_from": []string{"a2", "a3"}}
	got := existingMergedFrom(meta)
	if len(got) != 2 || got[0] != "a2" || got[1] != "a3" {
		t.Errorf("expected [a2 a3] from native []string, got %v", got)
	}
}

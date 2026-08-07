package store

import (
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

// saveMeta is a helper saving a memory into the u/ns bucket with the given
// caller metadata and a stable ID.
func saveMeta(t *testing.T, s *BadgerStore, id string, meta map[string]any) {
	t.Helper()
	if _, err := s.SaveMemory(types.MemorySaveRequest{
		MemoryID: id, UserID: "u", Namespace: "ns", Content: "content " + id, Metadata: meta,
	}); err != nil {
		t.Fatal(err)
	}
}

// TestSearchMemory_MetadataFilter verifies MetadataFilter restricts results to
// memories whose Metadata matches every key/value in the filter (AND), across
// both the query path and the empty-query list path.
func TestSearchMemory_MetadataFilter(t *testing.T) {
	s := newTestStore(t)
	saveMeta(t, s, "m-pref", map[string]any{"category": "preference"})
	saveMeta(t, s, "m-fact", map[string]any{"category": "fact"})
	saveMeta(t, s, "m-pref-diary", map[string]any{"category": "preference", "source": "diary"})

	tests := []struct {
		name   string
		filter map[string]any
		want   []string // expected returned IDs, in any order
	}{
		{"nil filter returns all", nil, []string{"m-pref", "m-fact", "m-pref-diary"}},
		{"single key", map[string]any{"category": "preference"},
			[]string{"m-pref", "m-pref-diary"}},
		{"AND of two keys", map[string]any{"category": "preference", "source": "diary"},
			[]string{"m-pref-diary"}},
		{"no match", map[string]any{"category": "nonexistent"}, []string{}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := s.SearchMemory(types.MemorySearchRequest{
				Query: "content", UserID: "u", Namespace: "ns", TopK: 10,
				MetadataFilter: tc.filter,
			})
			if err != nil {
				t.Fatal(err)
			}
			assertIDs(t, resp, tc.want)
		})
	}
}

// TestSearchMemory_MetadataFilter_ListPath verifies the empty-query (list)
// path applies the same metadata filter.
func TestSearchMemory_MetadataFilter_ListPath(t *testing.T) {
	s := newTestStore(t)
	saveMeta(t, s, "m-a", map[string]any{"category": "a"})
	saveMeta(t, s, "m-b", map[string]any{"category": "b"})

	resp, err := s.SearchMemory(types.MemorySearchRequest{
		Query: "", UserID: "u", Namespace: "ns", TopK: 10,
		MetadataFilter: map[string]any{"category": "b"},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertIDs(t, resp, []string{"m-b"})
}

// assertIDs asserts the response's result IDs equal want (order-insensitive).
func assertIDs(t *testing.T, resp *types.MemorySearchResponse, want []string) {
	t.Helper()
	got := make([]string, 0, len(resp.Results))
	for _, h := range resp.Results {
		got = append(got, h.Memory.ID)
	}
	if !sameSet(got, want) {
		t.Errorf("results %v, want %v", got, want)
	}
}

func sameSet(got, want []string) bool {
	m := make(map[string]int, len(got))
	for _, v := range got {
		m[v]++
	}
	for _, v := range want {
		m[v]--
		if m[v] < 0 {
			return false
		}
	}
	for _, c := range m {
		if c != 0 {
			return false
		}
	}
	return true
}

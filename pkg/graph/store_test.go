package graph

import (
	"os"
	"testing"

	"github.com/dshmyz/gracedb/pkg/store"
	"github.com/dshmyz/gracedb/pkg/types"
)

// gradi backend providers for the homogeneous fixture: the same graph suite is
// run against the default badger backend and against the in-memory engine so a
// storage swap cannot silently change graph semantics.
var graphBackends = map[string]func(t *testing.T) *GraphStore{
	"badger": func(t *testing.T) *GraphStore {
		dir, err := os.MkdirTemp("", "graph-test-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })

		st, err := store.New(&types.Config{Path: dir})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		return NewGraphStore(st.KV())
	},
	"memkv": func(t *testing.T) *GraphStore {
		return NewGraphStore(store.NewMemKV())
	},
}

// TestGraphStore_badger runs the graph suite on the default badger backend.
func TestGraphStore_badger(t *testing.T) { runGraphSuite(t, graphBackends["badger"]) }

// TestGraphStore_memkv runs the same graph suite on the in-memory backend.
func TestGraphStore_memkv(t *testing.T) { runGraphSuite(t, graphBackends["memkv"]) }

// Each test obtains a fresh store from the provider so cases stay isolated.
func runGraphSuite(t *testing.T, make func(*testing.T) *GraphStore) {
	t.Run("upsertAndGetNode", func(t *testing.T) { testUpsertAndGetNode(t, make(t)) })
	t.Run("upsertAndGetEdge", func(t *testing.T) { testUpsertAndGetEdge(t, make(t)) })
	t.Run("getNeighbors", func(t *testing.T) { testGetNeighbors(t, make(t)) })
	t.Run("getNeighborsOutInBoth", func(t *testing.T) { testGetNeighborsOutInBoth(t, make(t)) })
	t.Run("deleteNodeCleansTypeIndex", func(t *testing.T) { testDeleteNodeCleansTypeIndex(t, make(t)) })
	t.Run("deleteNode", func(t *testing.T) { testDeleteNode(t, make(t)) })
	t.Run("bfs", func(t *testing.T) { testBFS(t, make(t)) })
	t.Run("shortestPath", func(t *testing.T) { testShortestPath(t, make(t)) })
}

func testUpsertAndGetNode(t *testing.T, g *GraphStore) {
	node := &GraphNode{
		ID:   "node-1",
		Type: "person",
		Properties: map[string]string{
			"name": "Alice",
		},
	}

	if err := g.UpsertNode(node); err != nil {
		t.Fatal(err)
	}

	got, err := g.GetNode("node-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != "person" {
		t.Fatalf("expected type 'person', got %q", got.Type)
	}
	if got.Properties["name"] != "Alice" {
		t.Fatalf("expected name 'Alice', got %q", got.Properties["name"])
	}
}

func testUpsertAndGetEdge(t *testing.T, g *GraphStore) {
	_ = g.UpsertNode(&GraphNode{ID: "a", Type: "person"})
	_ = g.UpsertNode(&GraphNode{ID: "b", Type: "person"})

	edge := &GraphEdge{
		ID:         "edge-1",
		FromNodeID: "a",
		ToNodeID:   "b",
		Type:       "knows",
		Weight:     1.0,
	}

	if err := g.UpsertEdge(edge); err != nil {
		t.Fatal(err)
	}

	got, err := g.GetEdge("edge-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.FromNodeID != "a" {
		t.Fatalf("expected from 'a', got %q", got.FromNodeID)
	}
	if got.ToNodeID != "b" {
		t.Fatalf("expected to 'b', got %q", got.ToNodeID)
	}
}

func testGetNeighbors(t *testing.T, g *GraphStore) {
	_ = g.UpsertNode(&GraphNode{ID: "center", Type: "hub"})
	_ = g.UpsertNode(&GraphNode{ID: "n1", Type: "leaf"})
	_ = g.UpsertNode(&GraphNode{ID: "n2", Type: "leaf"})

	_ = g.UpsertEdge(&GraphEdge{ID: "e1", FromNodeID: "center", ToNodeID: "n1", Type: "connected"})
	_ = g.UpsertEdge(&GraphEdge{ID: "e2", FromNodeID: "center", ToNodeID: "n2", Type: "connected"})

	nodes, edges, err := g.GetNeighbors("center", NeighborOptions{Direction: "out"})
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 {
		t.Fatalf("expected 2 neighbors, got %d", len(nodes))
	}
	if len(edges) != 2 {
		t.Fatalf("expected 2 edges, got %d", len(edges))
	}
}

func testGetNeighborsOutInBoth(t *testing.T, g *GraphStore) {
	// A --e1--> B ; C --e2--> A
	_ = g.UpsertNode(&GraphNode{ID: "A"})
	_ = g.UpsertNode(&GraphNode{ID: "B"})
	_ = g.UpsertNode(&GraphNode{ID: "C"})
	_ = g.UpsertEdge(&GraphEdge{ID: "e1", FromNodeID: "A", ToNodeID: "B", Type: "rel"})
	_ = g.UpsertEdge(&GraphEdge{ID: "e2", FromNodeID: "C", ToNodeID: "A", Type: "rel"})

	// out: only B.
	nodes, edges, err := g.GetNeighbors("A", NeighborOptions{Direction: "out"})
	if err != nil {
		t.Fatal(err)
	}
	if got := neighborIDs(nodes); !equalStrings(got, []string{"B"}) {
		t.Errorf("out neighbors = %v, want [B]", got)
	}
	if len(edges) != 1 {
		t.Errorf("out edges = %d, want 1", len(edges))
	}

	// in: only C.
	nodes, _, err = g.GetNeighbors("A", NeighborOptions{Direction: "in"})
	if err != nil {
		t.Fatal(err)
	}
	if got := neighborIDs(nodes); !equalStrings(got, []string{"C"}) {
		t.Errorf("in neighbors = %v, want [C]", got)
	}

	// both: B and C (regression: previously returned A as its own neighbor
	// and dropped C for the incoming edge).
	nodes, edges, err = g.GetNeighbors("A", NeighborOptions{Direction: "both"})
	if err != nil {
		t.Fatal(err)
	}
	if got := neighborIDs(nodes); !equalStrings(got, []string{"B", "C"}) {
		t.Errorf("both neighbors = %v, want [B C]", got)
	}
	for _, n := range nodes {
		if n.ID == "A" {
			t.Errorf("both neighbors must not include self (A), got %v", neighborIDs(nodes))
		}
	}
	if len(edges) != 2 {
		t.Errorf("both edges = %d, want 2", len(edges))
	}
}

func testDeleteNodeCleansTypeIndex(t *testing.T, g *GraphStore) {
	_ = g.UpsertNode(&GraphNode{ID: "A"})
	_ = g.UpsertNode(&GraphNode{ID: "B"})
	_ = g.UpsertEdge(&GraphEdge{ID: "e1", FromNodeID: "A", ToNodeID: "B", Type: "rel"})
	_ = g.UpsertEdge(&GraphEdge{ID: "e2", FromNodeID: "B", ToNodeID: "A", Type: "rel"})

	if err := g.DeleteNode("A"); err != nil {
		t.Fatal(err)
	}

	left := scanTypeIndexKeys(g)
	if len(left) != 0 {
		t.Errorf("DeleteNode left orphaned edge-type index keys: %v", left)
	}
}

func neighborIDs(nodes []*GraphNode) []string {
	ids := make([]string, 0, len(nodes))
	for _, n := range nodes {
		ids = append(ids, n.ID)
	}
	return ids
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	setB := make(map[string]bool, len(b))
	for _, s := range b {
		setB[s] = true
	}
	for _, s := range a {
		if !setB[s] {
			return false
		}
	}
	return true
}

func scanTypeIndexKeys(g *GraphStore) []string {
	var out []string
	_ = g.kv.View(func(tx store.KVTxn) error {
		it := tx.NewIterator([]byte(edgeTypePrefix))
		defer it.Close()
		for ; it.Valid(); it.Next() {
			out = append(out, string(it.Key()))
		}
		return nil
	})
	return out
}

func testDeleteNode(t *testing.T, g *GraphStore) {
	_ = g.UpsertNode(&GraphNode{ID: "to-del", Type: "temp"})
	_ = g.UpsertNode(&GraphNode{ID: "other", Type: "temp"})
	_ = g.UpsertEdge(&GraphEdge{ID: "e-del", FromNodeID: "to-del", ToNodeID: "other", Type: "x"})

	if err := g.DeleteNode("to-del"); err != nil {
		t.Fatal(err)
	}

	_, err := g.GetNode("to-del")
	if err == nil {
		t.Fatal("expected node to be deleted")
	}

	// Edge should be deleted (from-prefix cleanup).
	_, err = g.GetEdge("e-del")
	if err == nil {
		t.Fatal("expected edge to be deleted with node")
	}
}

func testBFS(t *testing.T, g *GraphStore) {
	// Create a chain: A -> B -> C -> D
	_ = g.UpsertNode(&GraphNode{ID: "A"})
	_ = g.UpsertNode(&GraphNode{ID: "B"})
	_ = g.UpsertNode(&GraphNode{ID: "C"})
	_ = g.UpsertNode(&GraphNode{ID: "D"})

	_ = g.UpsertEdge(&GraphEdge{ID: "ab", FromNodeID: "A", ToNodeID: "B", Type: "next"})
	_ = g.UpsertEdge(&GraphEdge{ID: "bc", FromNodeID: "B", ToNodeID: "C", Type: "next"})
	_ = g.UpsertEdge(&GraphEdge{ID: "cd", FromNodeID: "C", ToNodeID: "D", Type: "next"})

	result, err := g.BFS("A", NeighborOptions{MaxDepth: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Nodes) < 2 {
		t.Fatalf("expected at least 2 nodes from BFS depth=2, got %d", len(result.Nodes))
	}

	// No duplicate edges (regression: the same edge was appended multiple times).
	seen := make(map[string]bool)
	for _, e := range result.Edges {
		if seen[e.ID] {
			t.Fatalf("BFS returned duplicate edge %q in %v", e.ID, edgeIDsOf(result.Edges))
		}
		seen[e.ID] = true
	}
}

func edgeIDsOf(edges []*GraphEdge) []string {
	ids := make([]string, 0, len(edges))
	for _, e := range edges {
		ids = append(ids, e.ID)
	}
	return ids
}

func testShortestPath(t *testing.T, g *GraphStore) {
	_ = g.UpsertNode(&GraphNode{ID: "start"})
	_ = g.UpsertNode(&GraphNode{ID: "mid"})
	_ = g.UpsertNode(&GraphNode{ID: "end"})

	_ = g.UpsertEdge(&GraphEdge{ID: "s-m", FromNodeID: "start", ToNodeID: "mid", Type: "x"})
	_ = g.UpsertEdge(&GraphEdge{ID: "m-e", FromNodeID: "mid", ToNodeID: "end", Type: "x"})

	path, err := g.ShortestPath("start", "end")
	if err != nil {
		t.Fatal(err)
	}
	if path == nil {
		t.Fatal("expected a path")
	}
	if path.Length != 2 {
		t.Fatalf("expected path length 2, got %d", path.Length)
	}
	if len(path.NodeIDs) != 3 {
		t.Fatalf("expected 3 nodes in path, got %d", len(path.NodeIDs))
	}
}

package graph

import (
	"testing"

	"github.com/dshmyz/gracedb/pkg/store"
)

func scanKeys(g *GraphStore, prefix string) []string {
	var out []string
	_ = g.kv.View(func(tx store.KVTxn) error {
		it := tx.NewIterator([]byte(prefix))
		defer it.Close()
		for ; it.Valid(); it.Next() {
			out = append(out, string(it.Key()))
		}
		return nil
	})
	return out
}

func TestGraph_UpsertNodeTypeChangeCleansOldTypeIndex(t *testing.T) {
	for name, makeStore := range graphBackends {
		t.Run(name, func(t *testing.T) {
			g := makeStore(t)
			if err := g.UpsertNode(&GraphNode{ID: "n1", Type: "person"}); err != nil {
				t.Fatal(err)
			}
			if err := g.UpsertNode(&GraphNode{ID: "n1", Type: "org"}); err != nil {
				t.Fatal(err)
			}
			keys := scanKeys(g, nodeTypePrefix)
			if len(keys) != 1 || keys[0] != nodeTypePrefix+"org:n1" {
				t.Fatalf("expected only org type index key, got %v", keys)
			}

			// Clearing the type must remove the type index entry too.
			if err := g.UpsertNode(&GraphNode{ID: "n1"}); err != nil {
				t.Fatal(err)
			}
			if keys := scanKeys(g, nodeTypePrefix); len(keys) != 0 {
				t.Fatalf("expected node type index cleared, got %v", keys)
			}
		})
	}
}

func TestGraph_DeleteNodeCleansNodeTypeIndex(t *testing.T) {
	for name, makeStore := range graphBackends {
		t.Run(name, func(t *testing.T) {
			g := makeStore(t)
			if err := g.UpsertNode(&GraphNode{ID: "n1", Type: "person"}); err != nil {
				t.Fatal(err)
			}
			if err := g.DeleteNode("n1"); err != nil {
				t.Fatal(err)
			}
			if keys := scanKeys(g, nodeTypePrefix); len(keys) != 0 {
				t.Fatalf("DeleteNode left node type index keys: %v", keys)
			}
		})
	}
}

func TestGraph_UpsertEdgeChangeCleansOldIndexes(t *testing.T) {
	for name, makeStore := range graphBackends {
		t.Run(name, func(t *testing.T) {
			g := makeStore(t)
			for _, id := range []string{"a", "b", "c", "d"} {
				if err := g.UpsertNode(&GraphNode{ID: id, Type: "n"}); err != nil {
					t.Fatal(err)
				}
			}
			if err := g.UpsertEdge(&GraphEdge{ID: "e1", FromNodeID: "a", ToNodeID: "b", Type: "knows"}); err != nil {
				t.Fatal(err)
			}
			// Retarget and retype the same edge ID.
			if err := g.UpsertEdge(&GraphEdge{ID: "e1", FromNodeID: "c", ToNodeID: "d", Type: "blocks"}); err != nil {
				t.Fatal(err)
			}

			fromKeys := scanKeys(g, edgeFromPrefix)
			if len(fromKeys) != 1 || fromKeys[0] != edgeFromPrefix+"c:blocks:e1" {
				t.Fatalf("expected only new from index key, got %v", fromKeys)
			}
			toKeys := scanKeys(g, edgeToPrefix)
			if len(toKeys) != 1 || toKeys[0] != edgeToPrefix+"d:blocks:e1" {
				t.Fatalf("expected only new to index key, got %v", toKeys)
			}
			typeKeys := scanKeys(g, edgeTypePrefix)
			if len(typeKeys) != 1 || typeKeys[0] != edgeTypePrefix+"blocks:e1" {
				t.Fatalf("expected only new edge type index key, got %v", typeKeys)
			}

			// Old endpoints must no longer report the edge as theirs.
			nodes, edges, err := g.GetNeighbors("a", NeighborOptions{Direction: "out"})
			if err != nil {
				t.Fatal(err)
			}
			if len(nodes) != 0 || len(edges) != 0 {
				t.Fatalf("old source a still has neighbors: nodes=%v edges=%v", neighborIDs(nodes), edgeIDs(edges))
			}
			nodes, edges, err = g.GetNeighbors("b", NeighborOptions{Direction: "in"})
			if err != nil {
				t.Fatal(err)
			}
			if len(nodes) != 0 || len(edges) != 0 {
				t.Fatalf("old target b still has neighbors: nodes=%v edges=%v", neighborIDs(nodes), edgeIDs(edges))
			}

			// New endpoints work, and old type filtering no longer matches.
			nodes, edges, err = g.GetNeighbors("c", NeighborOptions{Direction: "out", EdgeTypes: []string{"blocks"}})
			if err != nil {
				t.Fatal(err)
			}
			if len(nodes) != 1 || nodes[0].ID != "d" || len(edges) != 1 || edges[0].ID != "e1" {
				t.Fatalf("expected c -> d via e1, got nodes=%v edges=%v", neighborIDs(nodes), edgeIDs(edges))
			}
			nodes, edges, err = g.GetNeighbors("c", NeighborOptions{Direction: "out", EdgeTypes: []string{"knows"}})
			if err != nil {
				t.Fatal(err)
			}
			if len(nodes) != 0 || len(edges) != 0 {
				t.Fatalf("old edge type still matched: nodes=%v edges=%v", neighborIDs(nodes), edgeIDs(edges))
			}
		})
	}
}

func TestGraph_GetNeighborsSkipsStaleIndexKeys(t *testing.T) {
	for name, makeStore := range graphBackends {
		t.Run(name, func(t *testing.T) {
			g := makeStore(t)
			for _, id := range []string{"a", "b", "c", "d"} {
				if err := g.UpsertNode(&GraphNode{ID: id, Type: "n"}); err != nil {
					t.Fatal(err)
				}
			}
			if err := g.UpsertEdge(&GraphEdge{ID: "e1", FromNodeID: "c", ToNodeID: "d", Type: "blocks"}); err != nil {
				t.Fatal(err)
			}
			// Simulate stale index keys left behind by an older version.
			if err := g.kv.Update(func(tx store.KVTxn) error {
				if err := tx.Set([]byte(edgeFromPrefix+"a:knows:e1"), []byte("e1")); err != nil {
					return err
				}
				return tx.Set([]byte(edgeToPrefix+"b:knows:e1"), []byte("e1"))
			}); err != nil {
				t.Fatal(err)
			}

			nodes, edges, err := g.GetNeighbors("a", NeighborOptions{Direction: "out"})
			if err != nil {
				t.Fatal(err)
			}
			if len(nodes) != 0 || len(edges) != 0 {
				t.Fatalf("stale from index returned neighbors: nodes=%v edges=%v", neighborIDs(nodes), edgeIDs(edges))
			}
			nodes, edges, err = g.GetNeighbors("b", NeighborOptions{Direction: "in"})
			if err != nil {
				t.Fatal(err)
			}
			if len(nodes) != 0 || len(edges) != 0 {
				t.Fatalf("stale to index returned neighbors: nodes=%v edges=%v", neighborIDs(nodes), edgeIDs(edges))
			}
			nodes, edges, err = g.GetNeighbors("c", NeighborOptions{Direction: "out"})
			if err != nil {
				t.Fatal(err)
			}
			if len(nodes) != 1 || nodes[0].ID != "d" || len(edges) != 1 {
				t.Fatalf("valid edge should still be returned, got nodes=%v edges=%v", neighborIDs(nodes), edgeIDs(edges))
			}
		})
	}
}

func edgeIDs(edges []*GraphEdge) []string {
	ids := make([]string, 0, len(edges))
	for _, e := range edges {
		ids = append(ids, e.ID)
	}
	return ids
}

package gracedb

import (
	"testing"

	"github.com/dshmyz/gracedb/pkg/graph"
	"github.com/dshmyz/gracedb/pkg/rdf"
	"github.com/dshmyz/gracedb/pkg/store"
	"github.com/dshmyz/gracedb/pkg/types"
)

// TestDB_OnMemKVEndToEnd proves the full facade (vector, memory, graph, rdf —
// everything that previously hard-coupled to *badger.DB) runs unchanged on the
// in-memory backend injected via WithKVBackend. If the KVBackend abstraction
// ever leaks storage-engine assumptions, this test surfaces them.
func TestDB_OnMemKVEndToEnd(t *testing.T) {
	db := testDB(t,
		WithKVBackend(store.NewMemKV()),
		WithEmbedder(newMockEmbedder(8)),
	)

	// --- vector store via InsertText/SearchText ---
	if _, err := db.CreateCollection("docs"); err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}
	if _, err := db.InsertText("docs", "d1", "hello world", nil); err != nil {
		t.Fatalf("InsertText: %v", err)
	}
	if _, err := db.InsertText("docs", "d2", "unrelated topic", nil); err != nil {
		t.Fatalf("InsertText: %v", err)
	}
	res, err := db.SearchText("docs", "hello", 3)
	if err != nil {
		t.Fatalf("SearchText: %v", err)
	}
	if len(res) == 0 {
		t.Fatal("expected at least one vector search result")
	}

	// --- memory store ---
	mem, err := db.SaveMemory(types.MemorySaveRequest{
		Content:    "user prefers dark mode",
		Importance: 3,
	})
	if err != nil {
		t.Fatalf("SaveMemory: %v", err)
	}
	got, err := db.GetMemory(mem.ID)
	if err != nil {
		t.Fatalf("GetMemory: %v", err)
	}
	if got.ID != mem.ID {
		t.Fatalf("GetMemory returned id %q, want %q", got.ID, mem.ID)
	}

	// --- property graph ---
	g := db.Graph()
	if err := g.UpsertNode(&graph.GraphNode{ID: "u1", Type: "user"}); err != nil {
		t.Fatalf("UpsertNode: %v", err)
	}
	if err := g.UpsertNode(&graph.GraphNode{ID: "u2", Type: "user"}); err != nil {
		t.Fatalf("UpsertNode: %v", err)
	}
	if err := g.UpsertEdge(&graph.GraphEdge{ID: "e1", FromNodeID: "u1", ToNodeID: "u2", Type: "rel"}); err != nil {
		t.Fatalf("UpsertEdge: %v", err)
	}
	nodes, edges, err := g.GetNeighbors("u1", graph.NeighborOptions{Direction: "out"})
	if err != nil {
		t.Fatalf("GetNeighbors: %v", err)
	}
	if len(nodes) != 1 || len(edges) != 1 {
		t.Fatalf("expected 1 neighbor/1 edge, got %d/%d", len(nodes), len(edges))
	}

	// --- rdf triple store ---
	r := db.RDF()
	if err := r.UpsertTriple(&rdf.Triple{
		Subject:   rdf.NewIRI("http://ex/alice"),
		Predicate: rdf.NewIRI("http://schema.org/name"),
		Object:    rdf.NewLiteral("Alice"),
	}); err != nil {
		t.Fatalf("UpsertTriple: %v", err)
	}
	triples, err := r.Query(rdf.TriplePattern{})
	if err != nil {
		t.Fatalf("RDF Query: %v", err)
	}
	if len(triples) != 1 {
		t.Fatalf("expected 1 triple, got %d", len(triples))
	}
}

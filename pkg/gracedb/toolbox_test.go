package gracedb

import (
	"context"
	"testing"

	"github.com/dshmyz/gracedb/pkg/graph"
	"github.com/dshmyz/gracedb/pkg/rdf"
	"github.com/dshmyz/gracedb/pkg/types"
)

func TestToolbox_Definitions(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	defs := tbx.Definitions()
	if len(defs) != 15 {
		t.Fatalf("expected 15 tool definitions, got %d", len(defs))
	}

	expected := []string{
		"search_knowledge",
		"save_knowledge",
		"search_memory",
		"save_memory",
		"expand_graph",
		"recall_knowledge_memory",
		"reflect",
		"consolidate",
		"build_context",
		"vector_search",
		"list_collections",
		"graph_query",
		"sparql_query",
		"list_memories",
		"knowledge_summary",
	}
	for i, name := range expected {
		if defs[i].Name != name {
			t.Errorf("definition[%d]: expected '%s', got '%s'", i, name, defs[i].Name)
		}
	}

	// Verify each definition has description and input schema
	for _, d := range defs {
		if d.Description == "" {
			t.Errorf("tool %s: empty description", d.Name)
		}
		if d.InputSchema == nil {
			t.Errorf("tool %s: nil input schema", d.Name)
		}
	}

	_ = ctx
}

func TestToolbox_SearchKnowledge_MissingQuery(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	_, err := tbx.Call(ctx, "search_knowledge", map[string]any{})
	if err == nil {
		t.Fatal("expected error for missing query")
	}
}

func TestToolbox_SearchKnowledge_Empty(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	if _, err := db.CreateCollection("default"); err != nil {
		t.Fatalf("create: %v", err)
	}

	resp, err := tbx.Call(ctx, "search_knowledge", map[string]any{
		"query": "hello",
		"top_k": 5,
	})
	if err != nil {
		t.Fatalf("search_knowledge: %v", err)
	}
	m := resp.(map[string]any)
	if m["query"] != "hello" {
		t.Errorf("expected query 'hello', got %v", m["query"])
	}
}

func TestToolbox_SaveKnowledge(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	if _, err := db.CreateCollection("tk_save"); err != nil {
		t.Fatalf("create: %v", err)
	}

	resp, err := tbx.Call(ctx, "save_knowledge", map[string]any{
		"knowledge_id": "k1",
		"content":      "This is important knowledge",
		"title":        "Test Doc",
		"collection":   "tk_save",
	})
	if err != nil {
		t.Fatalf("save_knowledge: %v", err)
	}
	m := resp.(map[string]any)
	if m["knowledge_id"] != "k1" {
		t.Errorf("expected knowledge_id k1, got %v", m["knowledge_id"])
	}
}

func TestToolbox_SaveKnowledge_MissingID(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	_, err := tbx.Call(ctx, "save_knowledge", map[string]any{
		"content": "no id",
	})
	if err == nil {
		t.Fatal("expected error for missing knowledge_id")
	}
}

func TestToolbox_SaveKnowledge_MissingContent(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	_, err := tbx.Call(ctx, "save_knowledge", map[string]any{
		"knowledge_id": "k1",
	})
	if err == nil {
		t.Fatal("expected error for missing content")
	}
}

func TestToolbox_SearchMemory_MissingQuery(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	_, err := tbx.Call(ctx, "search_memory", map[string]any{})
	if err == nil {
		t.Fatal("expected error for missing query")
	}
}

func TestToolbox_SaveMemory(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	resp, err := tbx.Call(ctx, "save_memory", map[string]any{
		"memory_id": "mem1",
		"content":   "remember this",
		"scope":     "global",
	})
	if err != nil {
		t.Fatalf("save_memory: %v", err)
	}
	m := resp.(map[string]any)
	if m["memory_id"] != "mem1" {
		t.Errorf("expected memory_id mem1, got %v", m["memory_id"])
	}
}

func TestToolbox_SaveMemory_MissingID(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	_, err := tbx.Call(ctx, "save_memory", map[string]any{
		"content": "no id",
	})
	if err == nil {
		t.Fatal("expected error for missing memory_id")
	}
}

func TestToolbox_SaveMemory_MissingContent(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	_, err := tbx.Call(ctx, "save_memory", map[string]any{
		"memory_id": "mem1",
	})
	if err == nil {
		t.Fatal("expected error for missing content")
	}
}

func TestToolbox_ExpandGraph(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	// Expand on non-existent node should not error, just return empty
	resp, err := tbx.Call(ctx, "expand_graph", map[string]any{
		"node_ids":  []any{"non-existent-node"},
		"max_depth": 1,
	})
	if err != nil {
		t.Fatalf("expand_graph: %v", err)
	}
	m := resp.(map[string]any)
	if m["nodes"] == nil && m["edges"] == nil {
		// OK - empty result for non-existent node
	}
}

func TestToolbox_ExpandGraph_MissingNodeIDs(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	_, err := tbx.Call(ctx, "expand_graph", map[string]any{})
	if err == nil {
		t.Fatal("expected error for missing node_ids")
	}
}

func TestToolbox_RecallKnowledgeMemory(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	resp, err := tbx.Call(ctx, "recall_knowledge_memory", map[string]any{
		"query": "hello",
		"top_k": 5,
	})
	if err != nil {
		t.Fatalf("recall_knowledge_memory: %v", err)
	}
	m := resp.(map[string]any)
	if m["query"] != "hello" {
		t.Errorf("expected query 'hello', got %v", m["query"])
	}
	if _, ok := m["context_text"]; !ok {
		t.Error("expected context_text in response")
	}
}

func TestToolbox_RecallKnowledgeMemory_MissingQuery(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	_, err := tbx.Call(ctx, "recall_knowledge_memory", map[string]any{})
	if err == nil {
		t.Fatal("expected error for missing query")
	}
}

func TestToolbox_BuildContext(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	resp, err := tbx.Call(ctx, "build_context", map[string]any{
		"query":     "hello",
		"max_chars": 100,
	})
	if err != nil {
		t.Fatalf("build_context: %v", err)
	}
	m := resp.(map[string]any)
	if m["query"] != "hello" {
		t.Errorf("expected query 'hello', got %v", m["query"])
	}
	text, ok := m["text"].(string)
	if !ok {
		t.Fatal("expected text field in response")
	}
	if len([]rune(text)) > 103 { // 100 + "..."
		t.Errorf("expected text <= 103 chars, got %d", len([]rune(text)))
	}
}

func TestToolbox_BuildContext_MissingQuery(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	_, err := tbx.Call(ctx, "build_context", map[string]any{})
	if err == nil {
		t.Fatal("expected error for missing query")
	}
}

func TestToolbox_Reflect(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	if _, err := db.CreateCollection("default"); err != nil {
		t.Fatalf("create: %v", err)
	}

	// Insert some memory to reflect on.
	_, _ = db.SaveMemory(types.MemorySaveRequest{
		MemoryID: "mem-reflect-1",
		Content:  "User prefers Python over Go and likes machine learning",
		Scope:    "global",
	})

	resp, err := tbx.Call(ctx, "reflect", map[string]any{
		"query": "python",
		"top_k": 5,
	})
	if err != nil {
		t.Fatalf("reflect: %v", err)
	}
	m := resp.(map[string]any)
	if m["query"] != "python" {
		t.Errorf("expected query 'python', got %v", m["query"])
	}
	if _, ok := m["summary"]; !ok {
		t.Error("expected summary in response")
	}
}

func TestToolbox_Reflect_MissingQuery(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	_, err := tbx.Call(ctx, "reflect", map[string]any{})
	if err == nil {
		t.Fatal("expected error for missing query")
	}
}

func TestToolbox_Consolidate(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	if _, err := db.CreateCollection("default"); err != nil {
		t.Fatalf("create: %v", err)
	}

	_, _ = db.SaveMemory(types.MemorySaveRequest{
		MemoryID: "mem-consolidate-1",
		Content:  "User likes coffee and prefers tea over juice",
		Scope:    "global",
	})

	resp, err := tbx.Call(ctx, "consolidate", map[string]any{
		"query":   "coffee",
		"promote": false,
	})
	if err != nil {
		t.Fatalf("consolidate: %v", err)
	}
	m := resp.(map[string]any)
	if _, ok := m["summary"]; !ok {
		t.Error("expected summary in response")
	}
	if _, ok := m["memory_id"]; !ok {
		t.Error("expected memory_id in response")
	}
}

func TestToolbox_Consolidate_MissingQuery(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	_, err := tbx.Call(ctx, "consolidate", map[string]any{})
	if err == nil {
		t.Fatal("expected error for missing query")
	}
}

func TestToolbox_UnknownTool(t *testing.T) {
	db := testDB(t)
	tbx := db.GraphRAGTools()
	ctx := context.Background()

	_, err := tbx.Call(ctx, "nonexistent_tool", map[string]any{})
	if err == nil {
		t.Fatal("expected error for unknown tool")
	}
}

func TestToolbox_VectorSearch(t *testing.T) {
	db := testDBWithEmbedder(t, 16)
	tb := db.GraphRAGTools()

	if _, err := db.CreateCollection("docs"); err != nil {
		t.Fatalf("create collection: %v", err)
	}
	vec := make([]float32, 16)
	for i := range vec {
		vec[i] = float32(i) / 16.0
	}
	if _, err := db.Upsert("docs", "doc-1", vec, "hello world", nil, nil); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	resRaw, err := tb.Call(context.Background(), "vector_search", map[string]any{
		"collection":   "docs",
		"query_vector": anySliceFloat32(vec),
		"top_k":        5,
	})
	if err != nil {
		t.Fatalf("vector_search: %v", err)
	}
	res := resRaw.(map[string]any)
	results, ok := res["results"].([]map[string]any)
	if !ok || len(results) == 0 {
		t.Fatalf("expected search results, got %#v", res)
	}
	first := results[0]
	if first["doc_id"] != "doc-1" {
		t.Errorf("expected doc-1 to be top hit, got %v", first["doc_id"])
	}
}

func TestToolbox_ListCollections(t *testing.T) {
	db := testDB(t)
	tb := db.GraphRAGTools()

	if _, err := db.CreateCollection("alpha"); err != nil {
		t.Fatalf("create alpha: %v", err)
	}
	if _, err := db.CreateCollection("beta"); err != nil {
		t.Fatalf("create beta: %v", err)
	}

	resRaw, err := tb.Call(context.Background(), "list_collections", map[string]any{})
	if err != nil {
		t.Fatalf("list_collections: %v", err)
	}
	res := resRaw.(map[string]any)
	collections, ok := res["collections"].([]map[string]any)
	if !ok || len(collections) != 2 {
		t.Fatalf("expected 2 collections, got %#v", res)
	}
	names := map[string]bool{}
	for _, c := range collections {
		names[c["name"].(string)] = true
	}
	if !names["alpha"] || !names["beta"] {
		t.Errorf("expected both alpha and beta, got %v", names)
	}
}

func TestToolbox_GraphQuery(t *testing.T) {
	db := testDB(t)
	tb := db.GraphRAGTools()
	g := db.Graph()

	if err := g.UpsertNode(&graph.GraphNode{ID: "p1", Type: "person"}); err != nil {
		t.Fatalf("upsert node: %v", err)
	}
	if err := g.UpsertNode(&graph.GraphNode{ID: "g1", Type: "language"}); err != nil {
		t.Fatalf("upsert node: %v", err)
	}
	if err := g.UpsertEdge(&graph.GraphEdge{FromNodeID: "p1", ToNodeID: "g1", Type: "likes"}); err != nil {
		t.Fatalf("upsert edge: %v", err)
	}

	resRaw, err := tb.Call(context.Background(), "graph_query", map[string]any{
		"node_id": "p1",
	})
	if err != nil {
		t.Fatalf("graph_query: %v", err)
	}
	res := resRaw.(map[string]any)
	if res["node_id"] != "p1" {
		t.Errorf("unexpected node_id: %v", res["node_id"])
	}
	neighbors, ok := res["neighbors"].([]map[string]any)
	if !ok || len(neighbors) != 1 {
		t.Fatalf("expected 1 neighbor, got %#v", res)
	}
	if neighbors[0]["id"] != "g1" {
		t.Errorf("expected neighbor g1, got %v", neighbors[0])
	}
}

func TestToolbox_SparqlQuerySelect(t *testing.T) {
	db := testDB(t)
	tb := db.GraphRAGTools()
	r := db.RDF()

	s := rdf.NewIRI("http://ex.org/alice")
	p := rdf.NewIRI("http://ex.org/knows")
	o := rdf.NewIRI("http://ex.org/bob")
	if err := r.UpsertTriple(&rdf.Triple{Subject: s, Predicate: p, Object: o}); err != nil {
		t.Fatalf("upsert triple: %v", err)
	}

	resRaw, err := tb.Call(context.Background(), "sparql_query", map[string]any{
		"query": "SELECT ?o WHERE { <http://ex.org/alice> <http://ex.org/knows> ?o }",
	})
	if err != nil {
		t.Fatalf("sparql_query: %v", err)
	}
	res := resRaw.(map[string]any)
	rows, ok := res["rows"].([]map[string]any)
	if !ok || len(rows) != 1 {
		t.Fatalf("expected 1 row, got %#v", res)
	}
	// The bound ?o term should have expanded to a JSON-friendly map with the
	// object's value.
	firstRow := rows[0]
	term, ok := firstRow["?o"].(map[string]any)
	if !ok {
		t.Fatalf("expected expanded term object, got %#v", firstRow)
	}
	if term["value"] != "http://ex.org/bob" {
		t.Errorf("expected bob object value, got %v", term["value"])
	}
}

func TestToolbox_ListMemories(t *testing.T) {
	db := testDB(t)
	tb := db.GraphRAGTools()

	if _, err := db.SaveMemory(types.MemorySaveRequest{
		MemoryID: "mem-a", Content: "user likes go", Scope: "user", UserID: "u1",
	}); err != nil {
		t.Fatalf("save memory: %v", err)
	}
	if _, err := db.SaveMemory(types.MemorySaveRequest{
		MemoryID: "mem-b", Content: "user likes rust", Scope: "user", UserID: "u1",
	}); err != nil {
		t.Fatalf("save memory: %v", err)
	}

	resRaw, err := tb.Call(context.Background(), "list_memories", map[string]any{
		"scope": "user", "user_id": "u1",
	})
	if err != nil {
		t.Fatalf("list_memories: %v", err)
	}
	res := resRaw.(map[string]any)
	memories, ok := res["memories"].([]map[string]any)
	if !ok || len(memories) != 2 {
		t.Fatalf("expected 2 memories, got %#v", res)
	}
}

func TestToolbox_KnowledgeSummary(t *testing.T) {
	db := testDB(t)
	tb := db.GraphRAGTools()

	if _, err := db.CreateCollection("ks"); err != nil {
		t.Fatalf("create collection: %v", err)
	}
	if _, err := db.SaveKnowledge("ks", "k-1", "Go", "Go is a compiled language", types.KnowledgeSaveRequest{}); err != nil {
		t.Fatalf("save knowledge: %v", err)
	}

	resRaw, err := tb.Call(context.Background(), "knowledge_summary", map[string]any{
		"collection": "ks",
		"query":      "language",
		"top_k":      5,
	})
	if err != nil {
		t.Fatalf("knowledge_summary: %v", err)
	}
	res := resRaw.(map[string]any)
	if _, present := res["items"].([]map[string]any); !present {
		t.Fatalf("expected items list, got %#v", res)
	}
	if _, present := res["count"].(int); !present {
		t.Fatalf("expected integer count, got %#v", res["count"])
	}
	if res["collection"] != "ks" {
		t.Errorf("expected collection ks, got %v", res["collection"])
	}
}

// anySliceFloat32 converts []float32 into []any of float64 (the JSON-friendly
// shape tool payloads use).
func anySliceFloat32(v []float32) []any {
	out := make([]any, len(v))
	for i, f := range v {
		out[i] = float64(f)
	}
	return out
}

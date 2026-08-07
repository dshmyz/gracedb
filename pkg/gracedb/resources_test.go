package gracedb

import (
	"context"
	"strings"
	"testing"

	"github.com/dshmyz/gracedb/pkg/graph"
	"github.com/dshmyz/gracedb/pkg/rdf"
	"github.com/dshmyz/gracedb/pkg/types"
)

func TestResources_List(t *testing.T) {
	db := testDB(t)
	rs := db.GraphRAGResources()
	defs := rs.List()
	if len(defs) != 5 {
		t.Fatalf("expected 5 resource definitions, got %d", len(defs))
	}
	uris := map[string]bool{}
	for _, d := range defs {
		uris[d.URI] = true
	}
	for _, uri := range []string{
		"gracedb://memory/{id}",
		"gracedb://knowledge/{collection}/{id}",
		"gracedb://graph/node/{id}",
		"gracedb://rdf/triple/{id}",
		"gracedb://collections",
	} {
		if !uris[uri] {
			t.Errorf("expected resource %q in list", uri)
		}
	}
}

func TestResources_ReadMemory(t *testing.T) {
	db := testDB(t)
	rs := db.GraphRAGResources()

	if _, err := db.SaveMemory(types.MemorySaveRequest{MemoryID: "mem-1", Content: "memory content here", Scope: "global"}); err != nil {
		t.Fatalf("save memory: %v", err)
	}

	content, err := rs.Read(context.Background(), "gracedb://memory/mem-1")
	if err != nil {
		t.Fatalf("read memory resource: %v", err)
	}
	if !strings.Contains(content.Text, "memory content here") {
		t.Errorf("expected memory content in text, got %q", content.Text)
	}
}

func TestResources_ReadGraphNode(t *testing.T) {
	db := testDB(t)
	rs := db.GraphRAGResources()

	if err := db.Graph().UpsertNode(&graph.GraphNode{ID: "node-1", Type: "person", Properties: map[string]string{"name": "Alice"}}); err != nil {
		t.Fatalf("upsert node: %v", err)
	}

	content, err := rs.Read(context.Background(), "gracedb://graph/node/node-1")
	if err != nil {
		t.Fatalf("read graph node resource: %v", err)
	}
	if !strings.Contains(content.Text, "node-1") {
		t.Errorf("expected node id in text, got %q", content.Text)
	}
}

func TestResources_ReadRDFTriple(t *testing.T) {
	db := testDB(t)
	rs := db.GraphRAGResources()

	triple := &rdf.Triple{
		ID:        "t-abc",
		Subject:   rdf.NewIRI("http://ex.org/alice"),
		Predicate: rdf.NewIRI("http://ex.org/knows"),
		Object:    rdf.NewIRI("http://ex.org/bob"),
	}
	if err := db.RDF().UpsertTriple(triple); err != nil {
		t.Fatalf("upsert triple: %v", err)
	}

	content, err := rs.Read(context.Background(), "gracedb://rdf/triple/t-abc")
	if err != nil {
		t.Fatalf("read rdf triple resource: %v", err)
	}
	if !strings.Contains(content.Text, "http://ex.org/alice") {
		t.Errorf("expected subject in text, got %q", content.Text)
	}
}

func TestResources_ReadKnowledge(t *testing.T) {
	db := testDB(t)
	rs := db.GraphRAGResources()

	if _, err := db.CreateCollection("res-k"); err != nil {
		t.Fatalf("create collection: %v", err)
	}
	if _, err := db.SaveKnowledge("res-k", "k-1", "Go", "Go language docs", types.KnowledgeSaveRequest{}); err != nil {
		t.Fatalf("save knowledge: %v", err)
	}

	content, err := rs.Read(context.Background(), "gracedb://knowledge/res-k/k-1")
	if err != nil {
		t.Fatalf("read knowledge resource: %v", err)
	}
	if !strings.Contains(content.Text, "Go") && !strings.Contains(content.Text, "language") {
		t.Errorf("expected knowledge content in text, got %q", content.Text)
	}
}

func TestResources_ReadCollections(t *testing.T) {
	db := testDB(t)
	rs := db.GraphRAGResources()

	if _, err := db.CreateCollection("res-c"); err != nil {
		t.Fatalf("create collection: %v", err)
	}

	content, err := rs.Read(context.Background(), "gracedb://collections")
	if err != nil {
		t.Fatalf("read collections resource: %v", err)
	}
	if !strings.Contains(content.Text, "res-c") {
		t.Errorf("expected collection name in text, got %q", content.Text)
	}
}

func TestResources_ReadUnknownURI(t *testing.T) {
	db := testDB(t)
	rs := db.GraphRAGResources()

	_, err := rs.Read(context.Background(), "gracedb://bogus/xyz")
	if err == nil {
		t.Fatal("expected error for unknown resource URI")
	}
}

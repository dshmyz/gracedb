package gracedb

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/dshmyz/gracedb/pkg/mcp"
)

// GraphRAGResources exposes gracedb's data as addressable MCP resources, keyed
// by gracedb:// URIs. Each resource is read live from the database on demand.
type GraphRAGResources struct {
	db *DB
}

// GraphRAGResources returns the resource provider for MCP standard access.
func (db *DB) GraphRAGResources() *GraphRAGResources {
	return &GraphRAGResources{db: db}
}

// List returns the resource definitions exposed by the provider.
func (r *GraphRAGResources) List() []mcp.ResourceDef {
	return []mcp.ResourceDef{
		{URI: "gracedb://memory/{id}", Name: "Memory", Description: "A single memory record by ID", MIMEType: "text/plain"},
		{URI: "gracedb://knowledge/{collection}/{id}", Name: "Knowledge", Description: "A single knowledge item by collection and ID", MIMEType: "text/plain"},
		{URI: "gracedb://graph/node/{id}", Name: "Graph node", Description: "A property-graph node by ID", MIMEType: "text/plain"},
		{URI: "gracedb://rdf/triple/{id}", Name: "RDF triple", Description: "A single RDF triple by ID", MIMEType: "text/plain"},
		{URI: "gracedb://collections", Name: "Collections", Description: "List of all collections", MIMEType: "text/plain"},
	}
}

// Read resolves a gracedb:// URI to live text content.
func (r *GraphRAGResources) Read(ctx context.Context, uri string) (*mcp.ResourceContent, error) {
	switch {
	case uri == "gracedb://collections":
		return r.readCollections()
	case strings.HasPrefix(uri, "gracedb://memory/"):
		return r.readMemory(uri)
	case strings.HasPrefix(uri, "gracedb://knowledge/"):
		return r.readKnowledge(uri)
	case strings.HasPrefix(uri, "gracedb://graph/node/"):
		return r.readGraphNode(uri)
	case strings.HasPrefix(uri, "gracedb://rdf/triple/"):
		return r.readRDFTriple(uri)
	default:
		return nil, fmt.Errorf("unknown resource URI: %s", uri)
	}
}

func (r *GraphRAGResources) readMemory(uri string) (*mcp.ResourceContent, error) {
	id := strings.TrimPrefix(uri, "gracedb://memory/")
	if id == "" || id == "{id}" {
		return nil, fmt.Errorf("memory id required: %s", uri)
	}
	rec, err := r.db.GetMemory(id)
	if err != nil {
		return nil, err
	}
	return textResource(uri, fmt.Sprintf("Memory %s\n-----\n%s", rec.ID, rec.Content)), nil
}

func (r *GraphRAGResources) readKnowledge(uri string) (*mcp.ResourceContent, error) {
	rest := strings.TrimPrefix(uri, "gracedb://knowledge/")
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" || parts[1] == "{id}" {
		return nil, fmt.Errorf("knowledge URI must be gracedb://knowledge/{collection}/{id}: %s", uri)
	}
	collection, id := parts[0], parts[1]
	rec, err := r.db.GetKnowledge(collection, id)
	if err != nil {
		return nil, err
	}
	var body strings.Builder
	body.WriteString(fmt.Sprintf("Knowledge %s (collection %s)\n-----\n", rec.ID, collection))
	if rec.Title != "" {
		body.WriteString(rec.Title + "\n")
	}
	if rec.Content != "" {
		body.WriteString(rec.Content)
	}
	return textResource(uri, body.String()), nil
}

func (r *GraphRAGResources) readGraphNode(uri string) (*mcp.ResourceContent, error) {
	id := strings.TrimPrefix(uri, "gracedb://graph/node/")
	if id == "" || id == "{id}" {
		return nil, fmt.Errorf("graph node id required: %s", uri)
	}
	node, err := r.db.Graph().GetNode(id)
	if err != nil {
		return nil, err
	}
	props, _ := json.MarshalIndent(node.Properties, "", "  ")
	typeName := node.Type
	if typeName == "" {
		typeName = "node"
	}
	return textResource(uri, fmt.Sprintf("Node %s (type %s)\n-----\n%s", node.ID, typeName, string(props))), nil
}

func (r *GraphRAGResources) readRDFTriple(uri string) (*mcp.ResourceContent, error) {
	id := strings.TrimPrefix(uri, "gracedb://rdf/triple/")
	if id == "" || id == "{id}" {
		return nil, fmt.Errorf("rdf triple id required: %s", uri)
	}
	triple, err := r.db.RDF().GetTriple(id)
	if err != nil {
		return nil, err
	}
	return textResource(uri, fmt.Sprintf("Triple %s\n-----\nSubject:   %s\nPredicate: %s\nObject:    %s",
		triple.ID, triple.Subject.Value, triple.Predicate.Value, triple.Object.Value)), nil
}

func (r *GraphRAGResources) readCollections() (*mcp.ResourceContent, error) {
	collections, err := r.db.ListCollections()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, c := range collections {
		names = append(names, fmt.Sprintf("%s (docs=%d, emb=%d)", c.Name, c.DocumentCount, c.EmbeddingCount))
	}
	if len(names) == 0 {
		names = []string{"(no collections)"}
	}
	return textResource("gracedb://collections", "Collections\n-----\n"+strings.Join(names, "\n")), nil
}

func textResource(uri, text string) *mcp.ResourceContent {
	return &mcp.ResourceContent{URI: uri, MIMEType: "text/plain", Text: text}
}

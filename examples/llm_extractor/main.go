// Command llm_extractor shows how a caller implements the
// graphflow.JSONGenerator interface themselves, backed by any OpenAI-compatible
// chat endpoint (OpenAI, Ollama, vLLM, ...), and runs it through the
// graphflow entity/relation extraction pipeline.
//
// This is the exact same principle as the LLM reflector (examples/llm_reflector):
// gracedb exposes a thin abstract interface, provides a heuristic fallback, and
// lets the caller inject their own LLM implementation. Here the interface is
// JSONGenerator, which is deliberately generic — it only asks "give me JSON for
// these two prompts", so the same generator also works for summarization,
// classification, and any other JSON-producing LLM task.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/dshmyz/gracedb/pkg/gracedb"
	"github.com/dshmyz/gracedb/pkg/graph"
	"github.com/dshmyz/gracedb/pkg/graphflow"
)

// openAIJSONGenerator implements graphflow.JSONGenerator using an
// OpenAI-compatible chat-completions endpoint.
type openAIJSONGenerator struct {
	baseURL string
	apiKey  string
	model   string
	client  *http.Client
}

// GenerateJSON implements graphflow.JSONGenerator. It sends the two prompts to
// the chat endpoint and returns the raw JSON bytes of the assistant's reply.
func (g *openAIJSONGenerator) GenerateJSON(ctx context.Context, systemPrompt, userPrompt string) ([]byte, error) {
	payload := map[string]any{
		"model": g.model,
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": userPrompt},
		},
		"temperature": 0.2,
	}
	raw, _ := json.Marshal(payload)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimSuffix(g.baseURL, "/")+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if g.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+g.apiKey)
	}

	resp, err := g.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("LLM status %d", resp.StatusCode)
	}

	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	if len(out.Choices) == 0 {
		return nil, fmt.Errorf("no choices in LLM response")
	}
	return []byte(out.Choices[0].Message.Content), nil
}

// dbGraphStore adapts *graph.GraphStore (from db.Graph()) to the
// graphflow.GraphStore interface, translating between the two node/edge types.
type dbGraphStore struct {
	g *graph.GraphStore
}

func (a *dbGraphStore) UpsertNode(n *graphflow.GraphNode) error {
	return a.g.UpsertNode(&graph.GraphNode{
		ID:         n.ID,
		Type:       n.Type,
		Properties: n.Properties,
	})
}

func (a *dbGraphStore) GetNode(id string) (*graphflow.GraphNode, error) {
	gn, err := a.g.GetNode(id)
	if err != nil {
		return nil, err
	}
	if gn == nil {
		return nil, nil
	}
	return &graphflow.GraphNode{
		ID:         gn.ID,
		Type:       gn.Type,
		Properties: gn.Properties,
	}, nil
}

func (a *dbGraphStore) UpsertEdge(e *graphflow.GraphEdge) error {
	return a.g.UpsertEdge(&graph.GraphEdge{
		ID:         e.ID,
		FromNodeID: e.FromNodeID,
		ToNodeID:   e.ToNodeID,
		Type:       e.Type,
		Weight:     e.Weight,
		Properties: e.Properties,
	})
}

func main() {
	// Wire the JSON generator from environment (works for OpenAI / Ollama).
	gen := &openAIJSONGenerator{
		baseURL: envOr("LLM_BASE_URL", "http://localhost:11434/v1"),
		apiKey:  os.Getenv("LLM_API_KEY"),
		model:   envOr("LLM_MODEL", "qwen2.5:7b"),
		client:  &http.Client{Timeout: 60 * time.Second},
	}

	// Open a throwaway DB.
	db, err := gracedb.Open("/tmp/gracedb-llm-extractor")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	ctx := context.Background()

	// Run the LLM extractor over a document. The extractor builds the prompt
	// (an entity/relation JSON schema) and parses the LLM's reply into nodes
	// and edges — the caller only supplied the JSON generator.
	extractor := &graphflow.LLMExtractor{Generator: gen}
	doc := graphflow.SourceDocument{
		ID:      "doc-1",
		Title:   "gracedb introduction",
		Content: "gracedb is a Go embedded AI memory database built by David. It uses Badger for storage and supports vector search.",
	}
	result, err := extractor.Extract(ctx, doc)
	if err != nil {
		log.Fatalf("Extract (LLM): %v — is an OpenAI-compatible endpoint reachable?\n  set LLM_BASE_URL / LLM_MODEL / LLM_API_KEY", err)
	}

	fmt.Printf("Extracted %d entities and %d relations via %s\n",
		len(result.Nodes)-1, len(result.Edges)-1, gen.model) // -1: document node
	for _, n := range result.Nodes {
		if n.Type == "document" {
			continue
		}
		fmt.Printf("  entity: %s (%s)\n", n.Name, n.Type)
	}
	for _, e := range result.Edges {
		if e.Type == "mentions" {
			continue
		}
		fmt.Printf("  relation: %s -[%s]-> %s\n", e.FromNode, e.Type, e.ToNode)
	}

	// Build the extracted nodes/edges into the property graph.
	if err := graphflow.Build(ctx, &dbGraphStore{g: db.Graph()}, []graphflow.ExtractionResult{*result}, graphflow.BuildOptions{Deduplicate: true}); err != nil {
		log.Fatalf("Build: %v", err)
	}
	fmt.Println("Built extracted graph into gracedb property graph")
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

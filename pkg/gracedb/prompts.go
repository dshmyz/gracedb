package gracedb

import (
	"context"
	"fmt"
	"strings"

	"github.com/dshmyz/gracedb/pkg/graph"
	"github.com/dshmyz/gracedb/pkg/mcp"
	"github.com/dshmyz/gracedb/pkg/types"
)

// GraphRAGPrompts exposes gracedb's prompt templates for MCP standard access.
// Each prompt renders a system + user message sequence, pulling live context
// from the database (memories, knowledge, graph) on demand.
type GraphRAGPrompts struct {
	db *DB
}

// GraphRAGPrompts returns the prompt provider for MCP standard access.
func (db *DB) GraphRAGPrompts() *GraphRAGPrompts {
	return &GraphRAGPrompts{db: db}
}

// Defs returns the registered prompt templates.
func (p *GraphRAGPrompts) Defs() []mcp.PromptDef {
	return []mcp.PromptDef{
		{
			Name:        "memory_augmented_reply",
			Description: "Augment a user reply with relevant remembered context",
			Arguments: []mcp.PromptArgument{
				{Name: "query", Description: "The user's query", Required: true},
				{Name: "user_id", Description: "User scope for memory search", Required: false},
				{Name: "scope", Description: "Memory scope to search", Required: false},
			},
			Render: p.memoryAugmentedReply,
		},
		{
			Name:        "knowledge_qa",
			Description: "Answer a question grounded in the knowledge base",
			Arguments: []mcp.PromptArgument{
				{Name: "query", Description: "The question to answer", Required: true},
				{Name: "collection", Description: "Collection to search (default: all)", Required: false},
				{Name: "top_k", Description: "Number of knowledge hits to include", Required: false},
			},
			Render: p.knowledgeQA,
		},
		{
			Name:        "consolidation",
			Description: "Synthesize a session's context into durable memory",
			Arguments: []mcp.PromptArgument{
				{Name: "session", Description: "Session ID to consolidate", Required: true},
			},
			Render: p.consolidationRecall,
		},
		{
			Name:        "graph_rag_expand",
			Description: "Expand a seed entity into its surrounding graph context for RAG",
			Arguments: []mcp.PromptArgument{
				{Name: "seed", Description: "Seed node ID or query to expand", Required: true},
				{Name: "max_depth", Description: "Traversal depth from the seed", Required: false},
			},
			Render: p.graphRAGExpand,
		},
	}
}

// Render renders the named prompt template into a system + user message
// sequence, injecting live database context.
func (p *GraphRAGPrompts) Render(ctx context.Context, name string, args map[string]string) ([]mcp.PromptMessage, error) {
	for _, d := range p.Defs() {
		if d.Name == name {
			return d.Render(ctx, args)
		}
	}
	return nil, fmt.Errorf("unknown prompt: %s", name)
}

func (p *GraphRAGPrompts) memoryAugmentedReply(ctx context.Context, args map[string]string) ([]mcp.PromptMessage, error) {
	query := args["query"]
	var contextText string
	if query != "" {
		contextText, _ = p.recallMemories(ctx, query, args)
	}
	system := "You are an assistant with access to the user's remembered context. " +
		"Ground your reply in the provided context when it is relevant, and keep the user's preferences in mind."
	user := query
	if contextText != "" {
		user = "The user asks: " + query + "\n\nRelevant remembered context:\n" + contextText
	}
	return []mcp.PromptMessage{
		{Role: "system", Content: mcp.PromptContent{Type: "text", Text: system}},
		{Role: "user", Content: mcp.PromptContent{Type: "text", Text: user}},
	}, nil
}

func (p *GraphRAGPrompts) knowledgeQA(ctx context.Context, args map[string]string) ([]mcp.PromptMessage, error) {
	query := args["query"]
	system := "You are a precise assistant answering questions grounded strictly in the provided knowledge context. " +
		"Cite the source titles. If the context does not contain the answer, say so rather than guessing."
	user := "Question: " + query + "\n\nKnowledge context:"
	if ctxText, err := p.recallKnowledge(ctx, args); err == nil && ctxText != "" {
		user += "\n" + ctxText
	} else {
		user += " (no knowledge retrieved)"
	}
	return []mcp.PromptMessage{
		{Role: "system", Content: mcp.PromptContent{Type: "text", Text: system}},
		{Role: "user", Content: mcp.PromptContent{Type: "text", Text: user}},
	}, nil
}

func (p *GraphRAGPrompts) consolidationRecall(ctx context.Context, args map[string]string) ([]mcp.PromptMessage, error) {
	session := args["session"]
	system := "You are a memory consolidation worker. Given a session's context, extract durable facts, " +
		"preferences, and entities to store as consolidated memories. Be concise and atomic."
	user := "Consolidate the following session into distinct, durable memories. Session: " + session
	return []mcp.PromptMessage{
		{Role: "system", Content: mcp.PromptContent{Type: "text", Text: system}},
		{Role: "user", Content: mcp.PromptContent{Type: "text", Text: user}},
	}, nil
}

func (p *GraphRAGPrompts) graphRAGExpand(ctx context.Context, args map[string]string) ([]mcp.PromptMessage, error) {
	seed := args["seed"]
	system := "You are a graph-grounded reasoning assistant. Use the provided subgraph to reason about the seed entity " +
		"and its relationships. Distinguish direct evidence from inference."
	user := "Expand and reason about the seed: " + seed
	if ctxText, err := p.relateToGraph(ctx, seed); err == nil && ctxText != "" {
		user += "\n\nRelated graph context:\n" + ctxText
	}
	return []mcp.PromptMessage{
		{Role: "system", Content: mcp.PromptContent{Type: "text", Text: system}},
		{Role: "user", Content: mcp.PromptContent{Type: "text", Text: user}},
	}, nil
}

// recallMemories searches memories relevant to the query and renders them as text.
func (p *GraphRAGPrompts) recallMemories(ctx context.Context, query string, args map[string]string) (string, error) {
	req := types.MemorySearchRequest{
		Query:  query,
		UserID: args["user_id"],
		Scope:  args["scope"],
		TopK:   8,
	}
	resp, err := p.db.SearchMemory(req)
	if err != nil {
		return "", err
	}
	var parts []string
	for _, hit := range resp.Results {
		parts = append(parts, fmt.Sprintf("- %s", hit.Memory.Content))
	}
	return strings.Join(parts, "\n"), nil
}

// recallKnowledge searches knowledge across all collections and renders hits as text.
func (p *GraphRAGPrompts) recallKnowledge(ctx context.Context, args map[string]string) (string, error) {
	query := args["query"]
	if query == "" {
		return "", nil
	}
	collections, err := p.db.ListCollections()
	if err != nil || len(collections) == 0 {
		return "", nil
	}
	var parts []string
	for _, c := range collections {
		resp, err := p.db.SearchKnowledge(c.Name, query, 3)
		if err != nil {
			continue
		}
		for _, hit := range resp.Results {
			title := hit.Title
			if title == "" {
				title = hit.KnowledgeID
			}
			content := hit.Snippet
			if content == "" {
				content = "(no snippet)"
			}
			parts = append(parts, fmt.Sprintf("[%s] %s: %s", c.Name, title, content))
		}
	}
	return strings.Join(parts, "\n"), nil
}

// relateToGraph renders the one-hop neighborhood of a seed node as text.
func (p *GraphRAGPrompts) relateToGraph(ctx context.Context, seed string) (string, error) {
	node, err := p.db.Graph().GetNode(seed)
	if err != nil {
		return "", err
	}
	nodes, _, err := p.db.Graph().GetNeighbors(seed, graph.NeighborOptions{Direction: "both"})
	if err != nil {
		return "", err
	}
	var parts []string
	typeName := node.Type
	if typeName == "" {
		typeName = "node"
	}
	parts = append(parts, fmt.Sprintf("Seed %s (%s): neighbors along edges", seed, typeName))
	for _, n := range nodes {
		label := n.ID
		if n.Type != "" {
			label = fmt.Sprintf("%s (%s)", n.ID, n.Type)
		}
		parts = append(parts, fmt.Sprintf("  - %s", label))
	}
	return strings.Join(parts, "\n"), nil
}

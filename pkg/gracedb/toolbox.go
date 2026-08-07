package gracedb

import (
	"context"
	"fmt"
	"strings"

	"github.com/dshmyz/gracedb/pkg/graph"
	"github.com/dshmyz/gracedb/pkg/knowledge"
	"github.com/dshmyz/gracedb/pkg/mcp"
	"github.com/dshmyz/gracedb/pkg/types"
)

// ToolChunk is a chunk-shaped response used by tool APIs.
type ToolChunk struct {
	ID         string            `json:"id"`
	DocumentID string            `json:"document_id,omitempty"`
	Content    string            `json:"content"`
	Score      float64           `json:"score,omitempty"`
	Metadata   map[string]string `json:"metadata,omitempty"`
}

// GraphRAGToolbox exposes functions for external LLM orchestration.
type GraphRAGToolbox struct {
	db *DB
}

// GraphRAGTools returns the toolbox for external LLM orchestration.
func (db *DB) GraphRAGTools() *GraphRAGToolbox {
	return &GraphRAGToolbox{db: db}
}

// Definitions returns all available tool definitions.
func (t *GraphRAGToolbox) Definitions() []mcp.ToolDef {
	return []mcp.ToolDef{
		{Name: "search_knowledge", Description: "Search durable knowledge by query", InputSchema: map[string]any{"query": "string", "top_k": "int"}},
		{Name: "save_knowledge", Description: "Save a knowledge item with content", InputSchema: map[string]any{"knowledge_id": "string", "content": "string"}},
		{Name: "search_memory", Description: "Search memories in a scope bucket", InputSchema: map[string]any{"query": "string", "scope": "string", "user_id": "string", "session_id": "string", "namespace": "string", "top_k": "int"}},
		{Name: "save_memory", Description: "Save a memory with scope", InputSchema: map[string]any{"memory_id": "string", "content": "string", "scope": "string", "user_id": "string", "session_id": "string", "namespace": "string"}},
		{Name: "expand_graph", Description: "Expand a graph neighborhood around nodes", InputSchema: map[string]any{"node_ids": "[]string", "max_depth": "int"}},
		{Name: "recall_knowledge_memory", Description: "Fused recall across memory and knowledge", InputSchema: map[string]any{"query": "string", "top_k": "int"}},
		{Name: "reflect", Description: "Synthesize retrieved context into structured reflection", InputSchema: map[string]any{"query": "string", "top_k": "int"}},
		{Name: "consolidate", Description: "Reflect, store summary, optionally promote to knowledge", InputSchema: map[string]any{"query": "string", "promote": "bool"}},
		{Name: "build_context", Description: "Assemble chunk text into a prompt context pack", InputSchema: map[string]any{"query": "string", "max_chars": "int"}},
		{Name: "vector_search", Description: "Search a collection by vector or text query", InputSchema: map[string]any{"collection": "string", "query": "string", "query_vector": "[]float32", "top_k": "int"}},
		{Name: "list_collections", Description: "List all collections", InputSchema: map[string]any{}},
		{Name: "graph_query", Description: "Query a graph node and its neighbors", InputSchema: map[string]any{"node_id": "string", "direction": "string", "max_depth": "int"}},
		{Name: "sparql_query", Description: "Run a SPARQL SELECT or ASK query over RDF; supports FILTER(var op value) with =, !=, <, <=, >, >=, ORDER BY var / ORDER BY DESC(var), and LIMIT n", InputSchema: map[string]any{"query": "string"}},
		{Name: "list_memories", Description: "List memories in a scope/namespace bucket", InputSchema: map[string]any{"scope": "string", "user_id": "string", "session_id": "string", "namespace": "string", "top_k": "int"}},
		{Name: "knowledge_summary", Description: "Summarize knowledge items matching a query in a collection", InputSchema: map[string]any{"collection": "string", "query": "string", "top_k": "int"}},
	}
}

// Call invokes a tool by name with the given payload.
func (t *GraphRAGToolbox) Call(ctx context.Context, name string, payload map[string]any) (any, error) {
	switch name {
	case "search_knowledge":
		return t.callSearchKnowledge(payload)
	case "save_knowledge":
		return t.callSaveKnowledge(payload)
	case "search_memory":
		return t.callSearchMemory(payload)
	case "save_memory":
		return t.callSaveMemory(payload)
	case "expand_graph":
		return t.callExpandGraph(payload)
	case "recall_knowledge_memory":
		return t.callRecallKnowledgeMemory(payload)
	case "reflect":
		return t.callReflect(payload)
	case "consolidate":
		return t.callConsolidate(payload)
	case "build_context":
		return t.callBuildContext(payload)
	case "vector_search":
		return t.callVectorSearch(payload)
	case "list_collections":
		return t.callListCollections(payload)
	case "graph_query":
		return t.callGraphQuery(payload)
	case "sparql_query":
		return t.callSparqlQuery(payload)
	case "list_memories":
		return t.callListMemories(payload)
	case "knowledge_summary":
		return t.callKnowledgeSummary(payload)
	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}

func (t *GraphRAGToolbox) callSearchKnowledge(payload map[string]any) (any, error) {
	query, _ := payload["query"].(string)
	if query == "" {
		return nil, fmt.Errorf("query is required")
	}
	collection, _ := payload["collection"].(string)
	if collection == "" {
		collection = "default"
	}
	topK, _ := payload["top_k"].(int)
	if topK <= 0 {
		topK = 10
	}

	resp, err := t.db.SearchKnowledge(collection, query, topK)
	if err != nil {
		return nil, err
	}

	var chunks []ToolChunk
	for _, hit := range resp.Results {
		chunks = append(chunks, ToolChunk{ID: hit.KnowledgeID, DocumentID: hit.KnowledgeID, Content: hit.Snippet, Score: hit.Score})
	}
	return map[string]any{"chunks": chunks, "query": query}, nil
}

func (t *GraphRAGToolbox) callSaveKnowledge(payload map[string]any) (any, error) {
	knowledgeID, _ := payload["knowledge_id"].(string)
	if knowledgeID == "" {
		return nil, fmt.Errorf("knowledge_id is required")
	}
	content, _ := payload["content"].(string)
	if content == "" {
		return nil, fmt.Errorf("content is required")
	}
	title, _ := payload["title"].(string)
	collection, _ := payload["collection"].(string)
	if collection == "" {
		collection = "default"
	}

	record, err := t.db.SaveKnowledge(collection, knowledgeID, title, content, types.KnowledgeSaveRequest{Content: content, Title: title})
	if err != nil {
		return nil, err
	}
	return map[string]any{"knowledge_id": record.ID, "chunk_count": len(record.ChunkIDs)}, nil
}

func (t *GraphRAGToolbox) callSearchMemory(payload map[string]any) (any, error) {
	query, _ := payload["query"].(string)
	if query == "" {
		return nil, fmt.Errorf("query is required")
	}
	scope, _ := payload["scope"].(string)
	userID, _ := payload["user_id"].(string)
	sessionID, _ := payload["session_id"].(string)
	namespace, _ := payload["namespace"].(string)
	topK, _ := payload["top_k"].(int)
	if topK <= 0 {
		topK = 5
	}

	resp, err := t.db.SearchMemory(types.MemorySearchRequest{
		Query:     query,
		Scope:     scope,
		UserID:    userID,
		SessionID: sessionID,
		Namespace: namespace,
		TopK:      topK,
	})
	if err != nil {
		return nil, err
	}

	var results []map[string]any
	for _, hit := range resp.Results {
		results = append(results, map[string]any{"id": hit.Memory.ID, "content": hit.Memory.Content, "score": hit.Score})
	}
	return map[string]any{"results": results, "query": query}, nil
}

func (t *GraphRAGToolbox) callSaveMemory(payload map[string]any) (any, error) {
	memoryID, _ := payload["memory_id"].(string)
	if memoryID == "" {
		return nil, fmt.Errorf("memory_id is required")
	}
	content, _ := payload["content"].(string)
	if content == "" {
		return nil, fmt.Errorf("content is required")
	}
	scope, _ := payload["scope"].(string)
	userID, _ := payload["user_id"].(string)
	sessionID, _ := payload["session_id"].(string)
	namespace, _ := payload["namespace"].(string)

	record, err := t.db.SaveMemory(types.MemorySaveRequest{
		MemoryID:  memoryID,
		Content:   content,
		Scope:     scope,
		UserID:    userID,
		SessionID: sessionID,
		Namespace: namespace,
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"memory_id": record.ID, "scope": record.Scope}, nil
}

func (t *GraphRAGToolbox) callExpandGraph(payload map[string]any) (any, error) {
	rawIDs, _ := payload["node_ids"].([]any)
	if len(rawIDs) == 0 {
		return nil, fmt.Errorf("node_ids is required")
	}
	maxDepth, _ := payload["max_depth"].(int)
	if maxDepth <= 0 {
		maxDepth = 2
	}

	var allNodes []*graph.GraphNode
	var allEdges []*graph.GraphEdge

	for _, rawID := range rawIDs {
		nodeID, ok := rawID.(string)
		if !ok {
			continue
		}
		result, err := t.db.Graph().BFS(nodeID, graph.NeighborOptions{MaxDepth: maxDepth})
		if err != nil {
			continue
		}
		allNodes = append(allNodes, result.Nodes...)
		allEdges = append(allEdges, result.Edges...)
	}

	nodes := make([]map[string]any, len(allNodes))
	for i, n := range allNodes {
		nodes[i] = map[string]any{"id": n.ID, "type": n.Type}
	}
	edges := make([]map[string]any, len(allEdges))
	for i, e := range allEdges {
		edges[i] = map[string]any{"id": e.ID, "from": e.FromNodeID, "to": e.ToNodeID, "type": e.Type}
	}
	return map[string]any{"nodes": nodes, "edges": edges}, nil
}

func (t *GraphRAGToolbox) callRecallKnowledgeMemory(payload map[string]any) (any, error) {
	query, _ := payload["query"].(string)
	if query == "" {
		return nil, fmt.Errorf("query is required")
	}
	topK, _ := payload["top_k"].(int)
	if topK <= 0 {
		topK = 5
	}

	knowledgeResp, _ := t.db.SearchKnowledge("default", query, topK)
	memoryResp, _ := t.db.SearchMemory(types.MemorySearchRequest{Query: query, TopK: topK})

	var contextParts []string
	if knowledgeResp != nil {
		for _, hit := range knowledgeResp.Results {
			contextParts = append(contextParts, fmt.Sprintf("[Knowledge: %s] %s", hit.Title, hit.Snippet))
		}
	}
	if memoryResp != nil {
		for _, hit := range memoryResp.Results {
			contextParts = append(contextParts, fmt.Sprintf("[Memory] %s", hit.Memory.Content))
		}
	}

	return map[string]any{"query": query, "knowledge": knowledgeResp, "memories": memoryResp, "context_text": strings.Join(contextParts, "\n")}, nil
}

func (t *GraphRAGToolbox) callBuildContext(payload map[string]any) (any, error) {
	query, _ := payload["query"].(string)
	if query == "" {
		return nil, fmt.Errorf("query is required")
	}
	maxChars, _ := payload["max_chars"].(int)
	if maxChars <= 0 {
		maxChars = 4000
	}

	recall, err := t.callRecallKnowledgeMemory(map[string]any{"query": query, "top_k": 10})
	if err != nil {
		return nil, err
	}

	result := recall.(map[string]any)
	contextText, _ := result["context_text"].(string)

	runes := []rune(contextText)
	if len(runes) > maxChars {
		contextText = string(runes[:maxChars]) + "..."
	}

	return map[string]any{"query": query, "text": contextText, "char_count": len(contextText)}, nil
}

func (t *GraphRAGToolbox) callReflect(payload map[string]any) (any, error) {
	query, _ := payload["query"].(string)
	if query == "" {
		return nil, fmt.Errorf("query is required")
	}
	topK, _ := payload["top_k"].(int)
	if topK <= 0 {
		topK = 5
	}

	km := t.db.KnowledgeMemory(nil)
	reflection, err := km.Reflect(context.Background(), knowledge.KnowledgeMemoryReflectRequest{
		Query:         query,
		TopKMemories:  topK,
		TopKKnowledge: topK,
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"query":    query,
		"summary":  reflection.Summary,
		"themes":   reflection.Themes,
		"entities": reflection.Entities,
		"facts":    reflection.Facts,
	}, nil
}

func (t *GraphRAGToolbox) callConsolidate(payload map[string]any) (any, error) {
	query, _ := payload["query"].(string)
	if query == "" {
		return nil, fmt.Errorf("query is required")
	}
	promote, _ := payload["promote"].(bool)

	km := t.db.KnowledgeMemory(nil)
	resp, err := km.Consolidate(context.Background(), knowledge.KnowledgeMemoryConsolidateRequest{
		Reflect: knowledge.KnowledgeMemoryReflectRequest{
			Query:         query,
			TopKMemories:  5,
			TopKKnowledge: 4,
		},
		PromoteToKnowledge: promote,
	})
	if err != nil {
		return nil, err
	}
	result := map[string]any{
		"query":   query,
		"summary": resp.Reflection.Summary,
	}
	if resp.Memory != nil {
		result["memory_id"] = resp.Memory.ID
	}
	if resp.Knowledge != nil {
		result["knowledge_id"] = resp.Knowledge.ID
	}
	return result, nil
}

// callVectorSearch searches a collection. A query_vector takes precedence; a
// text query is embedded (or falls back to FTS when no embedder is configured).
func (t *GraphRAGToolbox) callVectorSearch(payload map[string]any) (any, error) {
	collection, _ := payload["collection"].(string)
	if collection == "" {
		collection = "default"
	}
	topK, _ := payload["top_k"].(int)
	if topK <= 0 {
		topK = 10
	}

	var results []types.ScoredEmbedding
	if raw, ok := payload["query_vector"].([]any); ok && len(raw) > 0 {
		vec := toFloat32Slice(raw)
		if len(vec) == 0 {
			return nil, fmt.Errorf("query_vector must be a non-empty numeric array")
		}
		res, err := t.db.Search(collection, vec, types.SearchOptions{TopK: topK, UseVectorSearch: true})
		if err != nil {
			return nil, err
		}
		results = res
	} else {
		query, _ := payload["query"].(string)
		if query == "" {
			return nil, fmt.Errorf("either query or query_vector is required")
		}
		res, err := t.db.SearchText(collection, query, topK)
		if err != nil {
			return nil, err
		}
		results = res
	}

	hits := make([]map[string]any, 0, len(results))
	for _, r := range results {
		hits = append(hits, map[string]any{
			"id":      r.ID,
			"doc_id":  r.DocID,
			"content": r.Content,
			"score":   r.Score,
		})
	}
	return map[string]any{"collection": collection, "results": hits}, nil
}

func (t *GraphRAGToolbox) callListCollections(payload map[string]any) (any, error) {
	collections, err := t.db.ListCollections()
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(collections))
	for _, c := range collections {
		out = append(out, map[string]any{
			"id":              c.ID,
			"name":            c.Name,
			"document_count":  c.DocumentCount,
			"embedding_count": c.EmbeddingCount,
		})
	}
	return map[string]any{"collections": out}, nil
}

func (t *GraphRAGToolbox) callGraphQuery(payload map[string]any) (any, error) {
	nodeID, _ := payload["node_id"].(string)
	if nodeID == "" {
		return nil, fmt.Errorf("node_id is required")
	}
	direction, _ := payload["direction"].(string)
	if direction == "" {
		direction = "out"
	}
	maxDepth, _ := payload["max_depth"].(int)
	if maxDepth <= 0 {
		maxDepth = 2
	}

	nodes, edges, err := t.db.Graph().GetNeighbors(nodeID, graph.NeighborOptions{Direction: direction, MaxDepth: maxDepth})
	if err != nil {
		return nil, err
	}

	neighbors := make([]map[string]any, 0, len(nodes))
	for _, n := range nodes {
		neighbors = append(neighbors, map[string]any{"id": n.ID, "type": n.Type})
	}
	edgeList := make([]map[string]any, 0, len(edges))
	for _, e := range edges {
		edgeList = append(edgeList, map[string]any{"id": e.ID, "from": e.FromNodeID, "to": e.ToNodeID, "type": e.Type})
	}
	return map[string]any{"node_id": nodeID, "neighbors": neighbors, "edges": edgeList}, nil
}

func (t *GraphRAGToolbox) callSparqlQuery(payload map[string]any) (any, error) {
	query, _ := payload["query"].(string)
	if query == "" {
		return nil, fmt.Errorf("query is required")
	}

	if isAskQuery(query) {
		ok, err := t.db.RDF().SPARQLAsk(query)
		if err != nil {
			return nil, err
		}
		return map[string]any{"boolean": ok}, nil
	}

	rows, err := t.db.RDF().SPARQLSelect(query)
	if err != nil {
		return nil, err
	}

	// Expand rdf.Term values into JSON-friendly maps so the result survives
	// the MCP text serialization.
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		expanded := make(map[string]any, len(row))
		for varName, term := range row {
			expanded[varName] = map[string]any{
				"kind":     term.Kind,
				"value":    term.Value,
				"datatype": term.Datatype,
				"language": term.Language,
			}
		}
		out = append(out, expanded)
	}
	return map[string]any{"rows": out}, nil
}

func (t *GraphRAGToolbox) callListMemories(payload map[string]any) (any, error) {
	scope, _ := payload["scope"].(string)
	userID, _ := payload["user_id"].(string)
	sessionID, _ := payload["session_id"].(string)
	namespace, _ := payload["namespace"].(string)
	topK, _ := payload["top_k"].(int)
	if topK <= 0 {
		topK = 50
	}

	// An empty query makes SearchMemory list the bucket's memories (newest
	// first) rather than scoring by similarity. See store.SearchMemory.
	resp, err := t.db.SearchMemory(types.MemorySearchRequest{
		Query:     "",
		Scope:     scope,
		UserID:    userID,
		SessionID: sessionID,
		Namespace: namespace,
		TopK:      topK,
	})
	if err != nil {
		return nil, err
	}

	memories := make([]map[string]any, 0, len(resp.Results))
	for _, hit := range resp.Results {
		rec := hit.Memory
		memories = append(memories, map[string]any{
			"id":        rec.ID,
			"content":   rec.Content,
			"scope":     rec.Scope,
			"user_id":   rec.UserID,
			"namespace": rec.Namespace,
		})
	}
	return map[string]any{"memories": memories}, nil
}

func (t *GraphRAGToolbox) callKnowledgeSummary(payload map[string]any) (any, error) {
	collection, _ := payload["collection"].(string)
	if collection == "" {
		collection = "default"
	}
	query, _ := payload["query"].(string)
	if query == "" {
		return nil, fmt.Errorf("query is required")
	}
	topK, _ := payload["top_k"].(int)
	if topK <= 0 {
		topK = 10
	}

	resp, err := t.db.SearchKnowledge(collection, query, topK)
	if err != nil {
		return nil, err
	}

	items := make([]map[string]any, 0, len(resp.Results))
	for _, hit := range resp.Results {
		items = append(items, map[string]any{
			"id":      hit.KnowledgeID,
			"title":   hit.Title,
			"snippet": hit.Snippet,
			"score":   hit.Score,
		})
	}
	return map[string]any{"collection": collection, "query": query, "count": len(items), "items": items}, nil
}

// toFloat32Slice converts a []any of JSON numbers into []float32, skipping
// non-numeric entries.
func toFloat32Slice(raw []any) []float32 {
	out := make([]float32, 0, len(raw))
	for _, v := range raw {
		switch n := v.(type) {
		case float64:
			out = append(out, float32(n))
		case float32:
			out = append(out, n)
		case int:
			out = append(out, float32(n))
		}
	}
	return out
}

// isAskQuery reports whether a SPARQL string is an ASK (vs SELECT) query.
func isAskQuery(s string) bool {
	trimmed := strings.TrimSpace(strings.ToUpper(s))
	return strings.HasPrefix(trimmed, "ASK") || strings.HasPrefix(trimmed, "PREFIX") && strings.Contains(trimmed, " ASK ")
}

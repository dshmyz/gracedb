package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/dshmyz/gracedb/pkg/gracedb"
	"github.com/dshmyz/gracedb/pkg/graph"
	"github.com/dshmyz/gracedb/pkg/memoryflow"
	"github.com/dshmyz/gracedb/pkg/types"
)

func main() {
	tmpDir, err := os.MkdirTemp("", "gracedb-demo-*")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	dbPath := filepath.Join(tmpDir, "gracedb")

	// 1. Open the database.
	db, err := gracedb.Open(dbPath,
		gracedb.WithIndexType("hnsw"),
		gracedb.WithSimilarity("cosine"),
		gracedb.WithEmbedder(demoEmbedder{}),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	fmt.Println("=== gracedb Demo ===")

	// 2. Create a collection.
	coll, err := db.CreateCollection("articles")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("1. Created collection: %s\n", coll.Name)

	// 3. Insert vectors with content (for FTS).
	vectors := [][]float32{
		{0.1, 0.2, 0.3, 0.4, 0.5, 0.6, 0.7, 0.8},
		{0.5, 0.6, 0.7, 0.8, 0.1, 0.2, 0.3, 0.4},
		{0.9, 0.1, 0.5, 0.3, 0.7, 0.2, 0.8, 0.4},
	}
	contents := []string{
		"Go is a programming language designed for simplicity and reliability",
		"Badger is a fast key-value store written in Go",
		"Vector databases enable semantic search with embeddings",
	}
	docIDs := []string{"doc-1", "doc-2", "doc-3"}

	err = db.UpsertBatch("articles", vectors, contents, docIDs, nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("2. Inserted %d embeddings\n", len(vectors))

	// 4. Vector similarity search.
	query := []float32{0.1, 0.2, 0.3, 0.4, 0.5, 0.6, 0.7, 0.8}
	results, err := db.Search("articles", query, types.SearchOptions{
		TopK:            2,
		UseVectorSearch: true,
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("3. Vector search (top 2): found %d results\n", len(results))
	for i, r := range results {
		fmt.Printf("   %d. ID=%s, Score=%.4f, Content=%q\n", i+1, r.ID, r.Score, r.Content)
	}

	// 5. Full-text search.
	ftsResults, err := db.SearchFTSWithContent("articles", "Go programming", 2)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("4. FTS search: found %d results\n", len(ftsResults))

	// 6. Quick interface.
	q := db.Quick()
	ctx := context.Background()
	quickID, err := q.AddToCollection(ctx, "articles", []float32{0.2, 0.3, 0.4, 0.5, 0.6, 0.7, 0.8, 0.9}, "Quick demo")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("5. Quick.Add: %s\n", quickID)

	// 7. Session management.
	sess, err := db.CreateSession("demo-chat")
	if err != nil {
		log.Fatal(err)
	}
	_ = db.AddMessage(&types.Message{SessionID: sess.ID, Role: "user", Content: "What is gracedb?"})
	_ = db.AddMessage(&types.Message{SessionID: sess.ID, Role: "assistant", Content: "gracedb is a vector database built on Badger KV store"})
	history, _ := db.GetSessionHistory(sess.ID, 10)
	fmt.Printf("6. Session '%s': %d messages\n", sess.Name, len(history))

	// 8. Knowledge storage.
	_, err = db.SaveKnowledge("articles", "k1", "Go Language", "Go is a statically typed, compiled programming language designed at Google.", types.KnowledgeSaveRequest{Content: "Go is a statically typed, compiled programming language designed at Google.", Title: "Go Language", Collection: "articles"})
	if err != nil {
		log.Printf("SaveKnowledge: %v", err)
	} else {
		fmt.Println("7. Saved knowledge item")
	}

	// 9. Semantic Agent Memory.
	runMemoryDemo(db)

	// 9b. Advanced memory: strength, metadata filter, consolidation, wake-up.
	runAdvancedMemoryDemo(db)

	// 10. Property graph.
	g := db.Graph()
	_ = g.UpsertNode(&graph.GraphNode{ID: "node-alice", Type: "person", Labels: []string{"person"}})
	_ = g.UpsertNode(&graph.GraphNode{ID: "node-bob", Type: "person", Labels: []string{"person"}})
	_ = g.UpsertEdge(&graph.GraphEdge{ID: "edge-1", FromNodeID: "node-alice", ToNodeID: "node-bob", Type: "knows", Weight: 1.0})
	fmt.Println("9. Property graph: added 2 nodes + 1 edge")

	// 11. Backup.
	backupPath := filepath.Join(tmpDir, "backup.db")
	if err := db.Backup(backupPath); err != nil {
		log.Printf("Backup: %v", err)
	} else {
		fmt.Println("10. Backup created")
	}

	// 12. Stats.
	stats, err := db.Stats()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("11. Stats: collections=%d, embeddings=%d, sessions=%d\n",
		stats.CollectionCount, stats.EmbeddingCount, stats.SessionCount)

	// 13. Complete MCP server: tools + resources + prompts + capabilities.
	runMCPServerDemo(db)

	fmt.Println("\nDemo completed successfully!")
}

// runMCPServerDemo builds the full db.MCPServer() facade and walks the MCP
// initialize handshake — the same sequence a generic MCP client performs — so
// the tools, resources and prompts clusters are visible without a real client.
func runMCPServerDemo(db *gracedb.DB) {
	server := db.MCPServer()
	ctx := context.Background()

	// initialize: capability negotiation.
	initResp, err := server.HandleRequest(ctx, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}},
	})
	if err != nil {
		fmt.Println("12. MCP: initialize error:", err)
		return
	}
	initResult := initResp["result"].(map[string]any)
	capsMap := initResult["capabilities"].(map[string]any)
	caps := make([]string, 0, len(capsMap))
	for c := range capsMap {
		caps = append(caps, c)
	}
	sort.Strings(caps)
	fmt.Printf("12. MCP server %s v%s: capabilities=[%s]\n",
		initResult["serverInfo"].(map[string]any)["name"],
		initResult["serverInfo"].(map[string]any)["version"],
		strings.Join(caps, ", "))

	// resources/list: the gracedb:// resource catalog.
	ul, _ := server.HandleRequest(ctx, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "resources/list"})
	resList := ul["result"].(map[string]any)["resources"].([]map[string]any)
	fmt.Printf("    resources: %d exposed (e.g. gracedb://memory/{id})\n", len(resList))

	// prompts/list: the prompt template catalog.
	pl, _ := server.HandleRequest(ctx, map[string]any{"jsonrpc": "2.0", "id": 3, "method": "prompts/list"})
	pList := pl["result"].(map[string]any)["prompts"].([]map[string]any)
	fmt.Printf("    prompts:   %d templates (memory_augmented_reply, knowledge_qa, ...)\n", len(pList))

	// tools/list: the GraphRAG toolbox.
	tl, _ := server.HandleRequest(ctx, map[string]any{"jsonrpc": "2.0", "id": 4, "method": "tools/list"})
	tList := tl["result"].(map[string]any)["tools"].([]map[string]any)
	fmt.Printf("    tools:     %d (search_knowledge, vector_search, sparql_query, ...)\n", len(tList))

	// resources/read: read a live gracedb:// resource.
	rr, _ := server.HandleRequest(ctx, map[string]any{
		"jsonrpc": "2.0", "id": 5, "method": "resources/read",
		"params": map[string]any{"uri": "gracedb://collections"},
	})
	rc := rr["result"].(map[string]any)["contents"].([]map[string]any)[0]
	fmt.Printf("    read gracedb://collections -> %d chars\n", len(rc["text"].(string)))
}

func runMemoryDemo(db *gracedb.DB) {
	userID := "user-123"
	save := func(req types.MemorySaveRequest) {
		if _, err := db.SaveMemory(req); err != nil {
			log.Fatalf("SaveMemory(%s): %v", req.MemoryID, err)
		}
	}

	save(types.MemorySaveRequest{
		MemoryID:   "mem-go",
		Content:    "User prefers Go for backend services.",
		Scope:      types.MemoryScopeUser,
		UserID:     userID,
		Namespace:  "preferences",
		Importance: 0.8,
	})
	save(types.MemorySaveRequest{
		MemoryID:   "mem-tea",
		Content:    "User likes green tea in the afternoon.",
		Scope:      types.MemoryScopeUser,
		UserID:     userID,
		Namespace:  "preferences",
		Importance: 0.3,
	})
	save(types.MemorySaveRequest{
		MemoryID:   "mem-other-user",
		Content:    "Other user prefers Python notebooks.",
		Scope:      types.MemoryScopeUser,
		UserID:     "other-user",
		Namespace:  "preferences",
		Importance: 1.0,
	})

	fmt.Println("8. Semantic memory: saved scoped user memories")
	printMemorySearch(db, "semantic query", types.MemorySearchRequest{
		Query:     "backend language preference",
		Scope:     types.MemoryScopeUser,
		UserID:    userID,
		Namespace: "preferences",
		TopK:      3,
	})
	printMemorySearch(db, "custom lexical+importance weights", types.MemorySearchRequest{
		Query:            "green tea",
		Scope:            types.MemoryScopeUser,
		UserID:           userID,
		Namespace:        "preferences",
		TopK:             3,
		SemanticWeight:   0,
		LexicalWeight:    0.80,
		ImportanceWeight: 0.20,
		RecencyWeight:    0,
	})
	printMemorySearch(db, "short recency half-life", types.MemorySearchRequest{
		Query:           "preference",
		Scope:           types.MemoryScopeUser,
		UserID:          userID,
		Namespace:       "preferences",
		TopK:            3,
		LexicalWeight:   0.50,
		RecencyWeight:   0.50,
		RecencyHalfLife: time.Second,
	})

	updated := "User now prefers Rust for backend services."
	if _, err := db.UpdateMemory(types.MemoryUpdateRequest{
		MemoryID: "mem-go",
		Content:  &updated,
	}); err != nil {
		log.Fatalf("UpdateMemory: %v", err)
	}
	printMemorySearch(db, "after update", types.MemorySearchRequest{
		Query:     "rust backend",
		Scope:     types.MemoryScopeUser,
		UserID:    userID,
		Namespace: "preferences",
		TopK:      2,
	})

	if err := db.DeleteMemory("mem-tea"); err != nil {
		log.Fatalf("DeleteMemory: %v", err)
	}
	if _, err := db.GetMemory("mem-tea"); err != nil {
		fmt.Printf("   Deleted mem-tea; GetMemory now returns: %v\n", err)
	}
}

// runAdvancedMemoryDemo exercises the memory-system advancement APIs: the
// strength curve (hot re-tune), metadata filtering, consolidation with
// trace-back, layered wake-up, and memory FTS index rebuild. All go through the
// same consumer path used in production (gracedb.DB + memoryflow.New).
func runAdvancedMemoryDemo(db *gracedb.DB) {
	ctx := context.Background()
	svc := memoryflow.New(db, nil, nil)

	const userID = "user-123"
	// Isolated bucket so this demo doesn't collide with runMemoryDemo's data.
	const ns = "advanced"
	bucketID := "memory:user:user-123:advanced"
	fmt.Println("9b. Advanced memory:")

	// -- ① strength curve: hot re-tune the forgetting speed at runtime. --
	save := func(id, content string, importance float64, meta map[string]any) {
		if _, err := db.SaveMemory(types.MemorySaveRequest{
			MemoryID: id, Content: content,
			Scope: types.MemoryScopeUser, UserID: userID, Namespace: ns,
			Importance: importance, Metadata: meta,
		}); err != nil {
			log.Fatalf("SaveMemory(%s): %v", id, err)
		}
	}
	save("adv-go-1", "User prefers Go for backend services.", 0.8,
		map[string]any{"category": "preference", "topic": "go"})
	save("adv-go-2", "User uses Go for microservices.", 0.5,
		map[string]any{"category": "preference", "topic": "go"})
	save("adv-go-3", "User writes Go daily.", 0.3,
		map[string]any{"category": "usage", "topic": "go"})

	strBefore := searchMemoryStrength(db, userID, ns, "adv-go-1")
	db.SetMemoryStrengthConfig(&types.StrengthConfig{DecayHalfLife: time.Nanosecond})
	strAfter := searchMemoryStrength(db, userID, ns, "adv-go-1")
	db.SetMemoryStrengthConfig(nil) // restore the default 7-day curve
	fmt.Printf("   ① strength hot-update: default=%.3f -> ultra-short half-life=%.3f\n",
		strBefore, strAfter)

	// -- ② metadata filter: recall only preference memories. --
	resp, err := db.SearchMemory(types.MemorySearchRequest{
		Query:          "go",
		Scope:          types.MemoryScopeUser,
		UserID:         userID,
		Namespace:      ns,
		TopK:           10,
		MetadataFilter: map[string]any{"category": "preference"},
	})
	if err != nil {
		log.Fatalf("SearchMemory(metadata filter): %v", err)
	}
	fmt.Printf("   ② metadata filter (category=preference): %d results\n", len(resp.Results))
	for _, h := range resp.Results {
		fmt.Printf("      id=%s category=%v content=%q\n", h.Memory.ID,
			h.Memory.Metadata["category"], h.Memory.Content)
	}

	// -- ③ consolidation: merge similar Go memories into one main memory. --
	cons, err := svc.ConsolidateMemories(ctx, userID, ns, memoryflow.ConsolidateOptions{
		SimilarityThreshold: 0.8,
		MinClusterSize:      2,
	})
	if err != nil {
		log.Fatalf("ConsolidateMemories: %v", err)
	}
	fmt.Printf("   ③ consolidate: clusters=%d merged=%d removed=%d\n",
		cons.Clusters, cons.Merged, cons.Removed)

	// -- ④ consolidation trace: find the merged chain from any member. --
	trace, err := svc.ConsolidationTrace(ctx, "adv-go-2")
	if err != nil {
		log.Fatalf("ConsolidationTrace: %v", err)
	}
	if trace.Root != nil {
		fmt.Printf("   ④ trace from adv-go-2: root=%s members=%d\n",
			trace.Root.ID, len(trace.Members))
		for i, m := range trace.Members {
			fmt.Printf("      member %d: id=%s content=%q\n", i+1, m.ID, m.Content)
		}
	} else {
		fmt.Println("   ④ trace from adv-go-2: standalone (no merge chain)")
	}

	// -- ⑤ layered wake-up: assemble L0-L3 with a context budget. --
	layers, err := svc.WakeUpLayers(ctx, memoryflow.WakeUpLayersRequest{
		Identity:      "你是 gracedb 记忆助手",
		ContextBudget: 600,
		Recall: memoryflow.RecallRequest{
			UserID:           userID,
			Namespace:        ns,
			Scope:            types.MemoryScopeUser,
			TopKMemories:     10,
			DisableKnowledge: true,
		},
	})
	if err != nil {
		log.Fatalf("WakeUpLayers: %v", err)
	}
	fmt.Printf("   ⑤ wake-up: %d layers, budget-managed\n", len(layers.Layers))

	// -- ⑥ memory FTS index rebuild (self-heal lexical index). --
	if err := db.RebuildMemoryFTSIndex(bucketID); err != nil {
		log.Fatalf("RebuildMemoryFTSIndex: %v", err)
	}
	fmt.Printf("   ⑥ rebuilt memory FTS index for bucket %q\n", bucketID)
}

// searchMemoryStrength returns the StrengthScore for id from an empty-query
// search over the bucket (used to show the strength curve in action).
func searchMemoryStrength(db *gracedb.DB, userID, ns, id string) float64 {
	resp, err := db.SearchMemory(types.MemorySearchRequest{
		Query: "", Scope: types.MemoryScopeUser, UserID: userID, Namespace: ns, TopK: 20,
	})
	if err != nil {
		log.Fatalf("SearchMemory(strength): %v", err)
	}
	for _, h := range resp.Results {
		if h.Memory.ID == id {
			return h.StrengthScore
		}
	}
	return 0
}

func printMemorySearch(db *gracedb.DB, label string, req types.MemorySearchRequest) {
	resp, err := db.SearchMemory(req)
	if err != nil {
		log.Fatalf("SearchMemory(%s): %v", label, err)
	}
	fmt.Printf("   Memory search [%s]: %d results\n", label, len(resp.Results))
	for i, hit := range resp.Results {
		fmt.Printf("      %d. id=%s final=%.3f sem=%.3f lex=%.3f imp=%.3f rec=%.3f content=%q\n",
			i+1,
			hit.Memory.ID,
			hit.FinalScore,
			hit.SemanticScore,
			hit.LexicalScore,
			hit.ImportanceScore,
			hit.RecencyScore,
			hit.Memory.Content,
		)
	}
}

type demoEmbedder struct{}

func (demoEmbedder) Embed(_ context.Context, text string) ([]float32, error) {
	lower := strings.ToLower(text)
	vec := []float32{0.01, 0.01, 0.01, 0.01}
	if strings.Contains(lower, "go") || strings.Contains(lower, "backend") || strings.Contains(lower, "language") {
		vec[0] = 1
	}
	if strings.Contains(lower, "tea") || strings.Contains(lower, "afternoon") {
		vec[1] = 1
	}
	if strings.Contains(lower, "python") || strings.Contains(lower, "notebook") {
		vec[2] = 1
	}
	if strings.Contains(lower, "rust") {
		vec[3] = 1
	}
	return vec, nil
}

func (e demoEmbedder) EmbedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, text := range texts {
		vec, err := e.Embed(ctx, text)
		if err != nil {
			return nil, err
		}
		out[i] = vec
	}
	return out, nil
}

func (demoEmbedder) Dimension() int {
	return 4
}

// Command llm_reflector shows how a caller implements the
// knowledge.KnowledgeMemoryReflector interface themselves, backed by any
// OpenAI-compatible chat endpoint (OpenAI, Ollama, vLLM, ...).
//
// gracedb deliberately does not bundle a default LLM reflector: the storage
// layer stays provider-agnostic and the caller owns their LLM integration.
// This file is the canonical pattern for wiring one in.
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
	"github.com/dshmyz/gracedb/pkg/knowledge"
	"github.com/dshmyz/gracedb/pkg/types"
)

// openAIReflector is a knowledge.KnowledgeMemoryReflector implementation that
// synthesizes raw facts into a structured reflection using an OpenAI-compatible
// chat-completions endpoint. It is a plain struct; you only need to keep the
// Reflect method matching the interface.
type openAIReflector struct {
	baseURL string // e.g. "https://api.openai.com/v1" or "http://localhost:11434/v1"
	apiKey  string
	model   string
	client  *http.Client
}

// Reflect implements knowledge.KnowledgeMemoryReflector.
func (r *openAIReflector) Reflect(ctx context.Context, req knowledge.KnowledgeMemoryReflectRequest, input knowledge.KnowledgeMemoryReflectInput) (*knowledge.KnowledgeMemoryReflection, error) {
	// 1. Assemble the raw material into a plain-text fact list. The Recall
	//    response's Memories and Knowledge hits carry the content we reflect on.
	var facts []string
	for _, m := range input.Recall.Memories {
		facts = append(facts, "MEMORY: "+m.Memory.Content)
	}
	for _, k := range input.Recall.Knowledge {
		facts = append(facts, "KNOWLEDGE: "+k.Title+" - "+k.Snippet)
	}

	prompt := "Synthesize these retrieved memories/knowledge into a concise structured summary.\n" +
		"Respond with strict JSON of the shape {\"summary\": string, \"themes\": string[], \"facts\": string[]}.\n"
	if req.Instructions != "" {
		prompt += "Instruction: " + req.Instructions + "\n"
	}
	prompt += "Raw material:\n" + strings.Join(facts, "\n")

	// 2. Call the chat endpoint.
	body, err := r.chat(ctx, prompt)
	if err != nil {
		return nil, err
	}

	// 3. Parse the assistant's JSON answer.
	var parsed struct {
		Summary string   `json:"summary"`
		Themes  []string `json:"themes"`
		Facts   []string `json:"facts"`
	}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		return nil, fmt.Errorf("reflector: LLM returned non-JSON: %w (body=%q)", err, body)
	}

	// 4. Build a *knowledge.KnowledgeMemoryReflection, carrying provenance back.
	return &knowledge.KnowledgeMemoryReflection{
		Summary:            parsed.Summary,
		Themes:             parsed.Themes,
		Facts:              parsed.Facts,
		SourceMemoryIDs:    hitMemoryIDs(input.Recall.Memories),
		SourceKnowledgeIDs: hitKnowledgeIDs(input.Recall.Knowledge),
		ContextPack:        input.Recall.ContextPack,
	}, nil
}

// chat sends one chat request and returns the assistant's text reply.
func (r *openAIReflector) chat(ctx context.Context, prompt string) (string, error) {
	payload := map[string]any{
		"model": r.model,
		"messages": []map[string]string{
			{"role": "system", "content": "You are a memory summarization assistant."},
			{"role": "user", "content": prompt},
		},
		"temperature": 0.2,
	}
	raw, _ := json.Marshal(payload)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimSuffix(r.baseURL, "/")+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if r.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+r.apiKey)
	}

	resp, err := r.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("reflector: LLM status %d", resp.StatusCode)
	}

	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if len(out.Choices) == 0 {
		return "", fmt.Errorf("reflector: no choices in LLM response")
	}
	return out.Choices[0].Message.Content, nil
}

func hitMemoryIDs(hits []types.MemorySearchHit) []string {
	ids := make([]string, 0, len(hits))
	for _, h := range hits {
		ids = append(ids, h.Memory.ID)
	}
	return ids
}

func hitKnowledgeIDs(hits []types.KnowledgeSearchHit) []string {
	ids := make([]string, 0, len(hits))
	for _, h := range hits {
		ids = append(ids, h.KnowledgeID)
	}
	return ids
}

func main() {
	// Wire the reflector from environment (works unchanged for OpenAI / Ollama).
	r := &openAIReflector{
		baseURL: envOr("LLM_BASE_URL", "http://localhost:11434/v1"),
		apiKey:  os.Getenv("LLM_API_KEY"),
		model:   envOr("LLM_MODEL", "qwen2.5:7b"),
		client:  &http.Client{Timeout: 60 * time.Second},
	}

	// Open a throwaway DB and attach the reflector.
	db, err := gracedb.Open("/tmp/gracedb-llm-reflector", gracedb.WithEmbedder(demoEmbedder{}))
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	km := db.KnowledgeMemory(r) // pass your implementation here

	// Seed a couple of memories for the reflector to synthesize.
	ctx := context.Background()
	db.SaveMemory(types.MemorySaveRequest{
		MemoryID: "mem-go-1", Scope: types.MemoryScopeUser, UserID: "u1",
		Namespace: "prefs", Content: "User prefers Go for backend services.",
	})
	db.SaveMemory(types.MemorySaveRequest{
		MemoryID: "mem-go-2", Scope: types.MemoryScopeUser, UserID: "u1",
		Namespace: "prefs", Content: "User builds microservices with Go.",
	})

	// Reflect: recall first, then run the LLM reflector over the recall.
	recall, err := km.Recall(ctx, knowledge.KnowledgeMemoryRecallRequest{
		Query: "backend preferences", TopKMemories: 5, TopKKnowledge: 0,
	})
	if err != nil {
		log.Fatal(err)
	}
	reflection, err := km.Reflect(ctx, knowledge.KnowledgeMemoryReflectRequest{
		Query:        "backend preferences",
		Instructions: "blend overlapping facts into one coherent summary",
	})
	if err != nil {
		log.Fatalf("Reflect (LLM): %v — is an OpenAI-compatible endpoint reachable?\n  set LLM_BASE_URL / LLM_MODEL / LLM_API_KEY", err)
	}

	// Demonstrates the Recall side too (the LLM call above used it internally).
	_ = recall

	fmt.Printf("Reflected %d memories via %s\nSummary: %s\nThemes:  %v\n",
		len(reflection.SourceMemoryIDs), r.model, reflection.Summary, reflection.Themes)
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// demoEmbedder is a tiny deterministic embedder so the example stays
// self-contained (no real embedding dependency). Swap it for your own
// types.Embedder implementation.
type demoEmbedder struct{}

func (demoEmbedder) Embed(_ context.Context, text string) ([]float32, error) {
	vec := make([]float32, 8)
	for i := 0; i < len(vec) && i < len(text); i++ {
		vec[i] = float32(text[i]) / 255.0
	}
	return vec, nil
}

func (e demoEmbedder) EmbedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v, err := e.Embed(ctx, t)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (demoEmbedder) Dimension() int { return 8 }

package gracedb

import (
	"context"
	"testing"

	"github.com/dshmyz/gracedb/pkg/mcp"
	"github.com/dshmyz/gracedb/pkg/types"
)

func TestPrompts_List(t *testing.T) {
	db := testDB(t)
	ps := db.GraphRAGPrompts()
	defs := ps.Defs()
	if len(defs) != 4 {
		t.Fatalf("expected 4 prompt definitions, got %d", len(defs))
	}
	names := map[string]bool{}
	for _, d := range defs {
		names[d.Name] = true
	}
	for _, n := range []string{"memory_augmented_reply", "knowledge_qa", "consolidation", "graph_rag_expand"} {
		if !names[n] {
			t.Errorf("expected prompt %q in list", n)
		}
	}
}

func TestPrompts_MemoryAugmentedReply(t *testing.T) {
	db := testDB(t)
	ps := db.GraphRAGPrompts()

	// A memory in the target scope makes the reply context non-trivial.
	if _, err := db.SaveMemory(types.MemorySaveRequest{
		MemoryID: "pm-a", Content: "user prefers Go", Scope: "user", UserID: "u1",
	}); err != nil {
		t.Fatalf("save memory: %v", err)
	}

	msgs, err := ps.Render(context.Background(), "memory_augmented_reply", map[string]string{
		"query":   "what does the user like",
		"user_id": "u1",
		"scope":   "user",
	})
	if err != nil {
		t.Fatalf("render memory_augmented_reply: %v", err)
	}
	assertPromptShape(t, msgs)
}

func TestPrompts_KnowledgeQA(t *testing.T) {
	db := testDB(t)
	ps := db.GraphRAGPrompts()

	msgs, err := ps.Render(context.Background(), "knowledge_qa", map[string]string{
		"query": "what is Go",
	})
	if err != nil {
		t.Fatalf("render knowledge_qa: %v", err)
	}
	assertPromptShape(t, msgs)
}

func TestPrompts_Consolidation(t *testing.T) {
	db := testDB(t)
	ps := db.GraphRAGPrompts()

	msgs, err := ps.Render(context.Background(), "consolidation", map[string]string{
		"session": "s1",
	})
	if err != nil {
		t.Fatalf("render consolidation: %v", err)
	}
	assertPromptShape(t, msgs)
}

func TestPrompts_GraphRagExpand(t *testing.T) {
	db := testDB(t)
	ps := db.GraphRAGPrompts()

	msgs, err := ps.Render(context.Background(), "graph_rag_expand", map[string]string{
		"seed": "person-1",
	})
	if err != nil {
		t.Fatalf("render graph_rag_expand: %v", err)
	}
	assertPromptShape(t, msgs)
}

func TestPrompts_Unknown(t *testing.T) {
	db := testDB(t)
	ps := db.GraphRAGPrompts()

	_, err := ps.Render(context.Background(), "nope", nil)
	if err == nil {
		t.Fatal("expected error for unknown prompt")
	}
}

// assertPromptShape verifies that a rendered prompt is a system/user message
// sequence with MCP text content, as required by the protocol.
func assertPromptShape(t *testing.T, msgs []mcp.PromptMessage) {
	t.Helper()
	if len(msgs) < 2 {
		t.Fatalf("expected at least 2 messages, got %d", len(msgs))
	}
	if msgs[0].Role != "system" {
		t.Errorf("expected first message role system, got %q", msgs[0].Role)
	}
	if msgs[0].Content.Type != "text" || msgs[0].Content.Text == "" {
		t.Errorf("expected text content on first message, got %#v", msgs[0].Content)
	}
	var hasUser bool
	for _, m := range msgs {
		if m.Role == "user" && m.Content.Type == "text" {
			hasUser = true
		}
	}
	if !hasUser {
		t.Errorf("expected a user text message in %d messages", len(msgs))
	}
}

package gracedb

import (
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/dshmyz/gracedb/pkg/mcp"
	"github.com/dshmyz/gracedb/pkg/types"
)

// newPipePair builds a bidirectional in-memory transport pair for a simulated
// MCP client -> server conversation. serverTransport feeds server.Serve;
// clientTransport/clientRW belong to the client side. clientW is the pipe the
// client writes through; closing it signals EOF to the server.
func newPipePair(t *testing.T) (serverTransport *mcp.PipeTransport, clientTransport *mcp.PipeTransport, clientRW io.ReadWriter, clientW *io.PipeWriter) {
	t.Helper()
	serverR, clientW2 := io.Pipe() // server reads from serverR, client writes to clientW2
	clientR, serverW := io.Pipe()  // client reads from clientR, server writes to serverW
	serverRW := struct {
		io.Reader
		io.Writer
	}{serverR, serverW}
	clientRW2 := struct {
		io.Reader
		io.Writer
	}{clientR, clientW2}
	return mcp.NewPipeTransport(serverRW), mcp.NewPipeTransport(clientRW2), clientRW2, clientW2
}

// mcpSend writes a JSON request on the client side and reads back the server's
// response frame, unmarshalling it into a map.
func mcpSend(t *testing.T, clientTransport *mcp.PipeTransport, clientRW io.ReadWriter, req map[string]any) map[string]any {
	t.Helper()
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	if _, err := clientRW.Write(append(data, '\n')); err != nil {
		t.Fatalf("write request: %v", err)
	}
	respData, err := clientTransport.Read()
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	var resp map[string]any
	if err := json.Unmarshal(respData, &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	return resp
}

// TestMCPServer_ClientHandshake drives db.MCPServer() as a generic MCP client
// would, walking initialize -> initialized -> resources -> prompts -> tools in
// protocol order and asserting each response matches the MCP shape.
func TestMCPServer_ClientHandshake(t *testing.T) {
	db := testDB(t)
	defer db.Close()

	if _, err := db.SaveMemory(types.MemorySaveRequest{
		MemoryID: "handshake-mem", Content: "user prefers Go", Scope: "user", UserID: "u1",
	}); err != nil {
		t.Fatalf("save memory: %v", err)
	}
	if _, err := db.CreateCollection("handshake-k"); err != nil {
		t.Fatalf("create collection: %v", err)
	}
	if _, err := db.SaveKnowledge("handshake-k", "k-1", "Go", "Go language docs", types.KnowledgeSaveRequest{}); err != nil {
		t.Fatalf("save knowledge: %v", err)
	}

	srv := db.MCPServer()
	serverTransport, clientTransport, clientRW, clientW := newPipePair(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ctx, serverTransport)
	}()

	id := 0
	next := func() int { id++; return id }

	// 1. initialize: capabilities handshake.
	resp := mcpSend(t, clientTransport, clientRW, map[string]any{
		"jsonrpc": "2.0", "id": next(), "method": "initialize",
		"params": map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "1.0"}},
	})
	result := resp["result"].(map[string]any)
	if result["protocolVersion"] != "2024-11-05" {
		t.Errorf("protocolVersion = %v, want 2024-11-05", result["protocolVersion"])
	}
	caps := result["capabilities"].(map[string]any)
	for _, c := range []string{"tools", "resources", "prompts"} {
		if _, ok := caps[c]; !ok {
			t.Errorf("capabilities missing %q: %v", c, caps)
		}
	}
	info := result["serverInfo"].(map[string]any)
	if info["name"] != "gracedb" {
		t.Errorf("serverInfo.name = %v, want gracedb", info["name"])
	}

	// 2. notifications/initialized: no response frame expected.
	nData, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	if _, err := clientRW.Write(append(nData, '\n')); err != nil {
		t.Fatalf("write initialized notification: %v", err)
	}

	// 3. resources/list: five gracedb:// resources.
	resp = mcpSend(t, clientTransport, clientRW, map[string]any{
		"jsonrpc": "2.0", "id": next(), "method": "resources/list",
	})
	res := resp["result"].(map[string]any)
	resources := res["resources"].([]any)
	if len(resources) != 5 {
		t.Fatalf("resources/list returned %d resources, want 5", len(resources))
	}

	// 4. resources/read: a registered gracedb://memory/{id} URI.
	resp = mcpSend(t, clientTransport, clientRW, map[string]any{
		"jsonrpc": "2.0", "id": next(), "method": "resources/read",
		"params": map[string]any{"uri": "gracedb://memory/handshake-mem"},
	})
	if e, hasErr := resp["error"]; hasErr {
		t.Fatalf("resources/read returned error: %v", e)
	}
	res = resp["result"].(map[string]any)
	contents := res["contents"].([]any)
	first := contents[0].(map[string]any)
	if first["mimeType"] != "text/plain" {
		t.Errorf("resource mimeType = %v, want text/plain", first["mimeType"])
	}
	if !contains(first["text"].(string), "user prefers Go") {
		t.Errorf("resource text missing memory content: %v", first["text"])
	}

	// 5. prompts/list: four templates.
	resp = mcpSend(t, clientTransport, clientRW, map[string]any{
		"jsonrpc": "2.0", "id": next(), "method": "prompts/list",
	})
	res = resp["result"].(map[string]any)
	prompts := res["prompts"].([]any)
	if len(prompts) != 4 {
		t.Fatalf("prompts/list returned %d prompts, want 4", len(prompts))
	}

	// 6. prompts/get: render memory_augmented_reply.
	resp = mcpSend(t, clientTransport, clientRW, map[string]any{
		"jsonrpc": "2.0", "id": next(), "method": "prompts/get",
		"params": map[string]any{"name": "memory_augmented_reply", "arguments": map[string]any{"query": "what does the user like", "user_id": "u1", "scope": "user"}},
	})
	res = resp["result"].(map[string]any)
	msgs := res["messages"].([]any)
	if len(msgs) < 2 {
		t.Fatalf("prompts/get rendered %d messages, want >= 2", len(msgs))
	}
	firstMsg := msgs[0].(map[string]any)
	if firstMsg["role"] != "system" {
		t.Errorf("first prompt message role = %v, want system", firstMsg["role"])
	}

	// 7. tools/list: fifteen tools.
	resp = mcpSend(t, clientTransport, clientRW, map[string]any{
		"jsonrpc": "2.0", "id": next(), "method": "tools/list",
	})
	res = resp["result"].(map[string]any)
	tools := res["tools"].([]any)
	if len(tools) != 15 {
		t.Fatalf("tools/list returned %d tools, want 15", len(tools))
	}

	// 8. tools/call: save a memory round-trips through the toolbox.
	resp = mcpSend(t, clientTransport, clientRW, map[string]any{
		"jsonrpc": "2.0", "id": next(), "method": "tools/call",
		"params": map[string]any{"name": "save_memory", "arguments": map[string]any{"memory_id": "handshake-call", "content": "remembered", "scope": "global"}},
	})
	res = resp["result"].(map[string]any)
	if _, ok := res["content"]; !ok {
		t.Errorf("tools/call result missing content: %v", res)
	}

	// 9. Unknown method maps to the -32601 error code.
	resp = mcpSend(t, clientTransport, clientRW, map[string]any{
		"jsonrpc": "2.0", "id": next(), "method": "bogus/method",
	})
	if code := errCode(t, resp["error"]); code != -32601 {
		t.Errorf("unknown method error code = %v, want -32601", code)
	}

	// Signal EOF to the server and confirm Serve returns cleanly.
	clientW.Close()
	if err := <-errCh; err != nil {
		t.Fatalf("Serve returned error: %v", err)
	}
}

// TestMCPServer_WithCapabilitiesTrims advertises only tools when the
// WithCapabilities option disables the resource and prompt clusters.
func TestMCPServer_WithCapabilitiesTrims(t *testing.T) {
	db := testDB(t, WithCapabilities(true, false, false))
	defer db.Close()

	srv := db.MCPServer()
	resp, err := srv.HandleRequest(context.Background(), map[string]any{
		"id": 1, "method": "initialize",
		"params": map[string]any{},
	})
	if err != nil {
		t.Fatalf("handle initialize: %v", err)
	}
	result := resp["result"].(map[string]any)
	caps := result["capabilities"].(map[string]any)
	if _, ok := caps["tools"]; !ok {
		t.Errorf("expected tools capability, got %v", caps)
	}
	if _, ok := caps["resources"]; ok {
		t.Errorf("resources should be disabled, got %v", caps)
	}
	if _, ok := caps["prompts"]; ok {
		t.Errorf("prompts should be disabled, got %v", caps)
	}
}

// contains reports whether the string haystack contains needle.
func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

// errCode extracts the numeric MCP error code from a response "error" object,
// normalizing between int (direct HandleRequest) and float64 (JSON round-trip).
func errCode(t *testing.T, e any) int {
	t.Helper()
	if e == nil {
		return 0
	}
	m, ok := e.(map[string]any)
	if !ok {
		return 0
	}
	switch c := m["code"].(type) {
	case int:
		return c
	case int64:
		return int(c)
	case float64:
		return int(c)
	default:
		return 0
	}
}

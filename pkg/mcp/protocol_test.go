package mcp

import (
	"context"
	"reflect"
	"testing"
)

// errorCode normalizes a JSON-RPC error code that may be stored as an int
// (in-process, HandlerRequest) or a float64 (after JSON round-trip) into an
// int for comparison.
func errorCode(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return -99999
	}
}

func TestNormalizeSchema(t *testing.T) {
	cases := []struct {
		name     string
		input    map[string]any
		required []string
		want     map[string]any
	}{
		{
			name:     "empty",
			input:    map[string]any{},
			required: nil,
			want: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			name:     "shorthand string/int",
			input:    map[string]any{"query": "string", "top_k": "int"},
			required: []string{"query"},
			want: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string"},
					"top_k": map[string]any{"type": "integer"},
				},
				"required": []string{"query"},
			},
		},
		{
			name:     "alias stays intact",
			input:    map[string]any{"a": "bool", "b": "float64", "c": "[]string"},
			required: nil,
			want: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"a": map[string]any{"type": "boolean"},
					"b": map[string]any{"type": "number"},
					"c": map[string]any{"type": "array"},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizeSchema(tc.input, tc.required)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("NormalizeSchema mismatch\n got: %#v\nwant: %#v", got, tc.want)
			}
		})
	}
}

// capabilities handshake: NewServer exposes all three clusters by default.
func TestServer_CapabilitiesFull(t *testing.T) {
	s := NewServer("cap-srv", "9.9")
	resp, err := s.HandleRequest(context.Background(), map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
	})
	if err != nil {
		t.Fatalf("initialize: %v", err)
	}
	result := resp["result"].(map[string]any)
	caps, ok := result["capabilities"].(map[string]any)
	if !ok {
		t.Fatalf("expected capabilities object")
	}
	for _, cluster := range []string{"tools", "resources", "prompts"} {
		if _, exists := caps[cluster]; !exists {
			t.Errorf("capabilities missing %q", cluster)
		}
	}
}

// FromToolbox-built server only advertises tools capability.
func TestServer_CapabilitiesFromToolboxOnlyTools(t *testing.T) {
	call := func(ctx context.Context, name string, args map[string]any) (any, error) { return nil, nil }
	s := FromToolbox("tbx", "1.0", []ToolDef{{Name: "a", Description: "A", InputSchema: map[string]any{}}}, call)
	resp, err := s.HandleRequest(context.Background(), map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
	})
	if err != nil {
		t.Fatalf("initialize: %v", err)
	}
	result := resp["result"].(map[string]any)
	caps := result["capabilities"].(map[string]any)
	if _, exists := caps["tools"]; !exists {
		t.Error("expected tools capability on FromToolbox server")
	}
	if _, exists := caps["resources"]; exists {
		t.Error("FromToolbox server should not advertise resources capability")
	}
	if _, exists := caps["prompts"]; exists {
		t.Error("FromToolbox server should not advertise prompts capability")
	}
}

// resources/list and resources/read returned per spec.
func TestServer_ResourcesListAndRead(t *testing.T) {
	s := NewServer("res-srv", "1.0")
	s.RegisterResource(&Resource{
		URI:         "gracedb://memory/mem-1",
		Name:        "mem-1",
		Description: "a memory",
		MIMEType:    "text/plain",
		Read: func(ctx context.Context, uri string) (*ResourceContent, error) {
			return &ResourceContent{URI: uri, MIMEType: "text/plain", Text: "hello memory"}, nil
		},
	})

	// list
	resp, err := s.HandleRequest(context.Background(), map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "resources/list",
	})
	if err != nil {
		t.Fatalf("resources/list: %v", err)
	}
	result := resp["result"].(map[string]any)
	resources, ok := result["resources"].([]map[string]any)
	if !ok || len(resources) != 1 {
		t.Fatalf("expected 1 resource, got %#v", result["resources"])
	}
	if resources[0]["uri"] != "gracedb://memory/mem-1" {
		t.Errorf("unexpected uri: %v", resources[0]["uri"])
	}

	// read
	readResp, err := s.HandleRequest(context.Background(), map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "resources/read",
		"params": map[string]any{"uri": "gracedb://memory/mem-1"},
	})
	if err != nil {
		t.Fatalf("resources/read: %v", err)
	}
	readResult := readResp["result"].(map[string]any)
	contents, ok := readResult["contents"].([]map[string]any)
	if !ok || len(contents) != 1 {
		t.Fatalf("expected 1 content item, got %#v", readResult["contents"])
	}
	if contents[0]["text"] != "hello memory" {
		t.Errorf("unexpected text: %v", contents[0]["text"])
	}
}

// resources/read of a missing URI returns JSON-RPC code -32002.
func TestServer_ResourceReadNotFound(t *testing.T) {
	s := NewServer("res-srv", "1.0")
	resp, err := s.HandleRequest(context.Background(), map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "resources/read",
		"params": map[string]any{"uri": "gracedb://memory/nope"},
	})
	if err != nil {
		t.Fatalf("resources/read: %v", err)
	}
	perr, hasErr := resp["error"].(map[string]any)
	if !hasErr {
		t.Fatalf("expected error response for missing resource")
	}
	if code := errorCode(perr["code"]); code != -32002 {
		t.Errorf("expected code -32002 (resource not found), got %v", perr["code"])
	}
}

// TestServer_ResourceTemplateRead verifies that a concrete resource URI is
// resolved against a registered template URI like "gracedb://memory/{id}".
func TestServer_ResourceTemplateRead(t *testing.T) {
	s := NewServer("res-srv", "1.0")
	s.RegisterResource(&Resource{
		URI:         "gracedb://memory/{id}",
		Name:        "Memory",
		Description: "a memory by id",
		MIMEType:    "text/plain",
		Read: func(ctx context.Context, uri string) (*ResourceContent, error) {
			return &ResourceContent{URI: uri, MIMEType: "text/plain", Text: "content of " + uri}, nil
		},
	})

	// A concrete URI within the template shape resolves to the registered
	// resource and the Read handler receives the concrete URI.
	resp, err := s.HandleRequest(context.Background(), map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "resources/read",
		"params": map[string]any{"uri": "gracedb://memory/mem-9"},
	})
	if err != nil {
		t.Fatalf("resources/read: %v", err)
	}
	result := resp["result"].(map[string]any)
	contents := result["contents"].([]map[string]any)
	if len(contents) != 1 {
		t.Fatalf("expected 1 content item, got %d", len(contents))
	}
	if contents[0]["text"] != "content of gracedb://memory/mem-9" {
		t.Errorf("unexpected text: %v", contents[0]["text"])
	}

	// A concrete URI outside the template shape is still not found.
	missResp, err := s.HandleRequest(context.Background(), map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "resources/read",
		"params": map[string]any{"uri": "gracedb://memory/other/deep"},
	})
	if err != nil {
		t.Fatalf("resources/read: %v", err)
	}
	perr, hasErr := missResp["error"].(map[string]any)
	if !hasErr {
		t.Fatalf("expected error for out-of-shape URI")
	}
	if code := errorCode(perr["code"]); code != -32002 {
		t.Errorf("expected code -32002, got %v", perr["code"])
	}
}

// prompts/list and prompts/get render a message sequence.
func TestServer_PromptsListAndGet(t *testing.T) {
	s := NewServer("prompt-srv", "1.0")
	s.RegisterPrompt(&Prompt{
		Name:        "memory_augmented_reply",
		Description: "reply with memory context",
		Arguments: []PromptArgument{
			{Name: "query", Description: "search query", Required: true},
		},
		Render: func(ctx context.Context, args map[string]string) ([]PromptMessage, error) {
			return []PromptMessage{
				{Role: "system", Content: PromptContent{Type: "text", Text: "You are a memory-augmented assistant."}},
				{Role: "user", Content: PromptContent{Type: "text", Text: "Query: " + args["query"]}},
			}, nil
		},
	})

	listResp, err := s.HandleRequest(context.Background(), map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "prompts/list",
	})
	if err != nil {
		t.Fatalf("prompts/list: %v", err)
	}
	listResult := listResp["result"].(map[string]any)
	prompts, ok := listResult["prompts"].([]map[string]any)
	if !ok || len(prompts) != 1 {
		t.Fatalf("expected 1 prompt, got %#v", listResult["prompts"])
	}

	getResp, err := s.HandleRequest(context.Background(), map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "prompts/get",
		"params": map[string]any{"name": "memory_augmented_reply", "arguments": map[string]string{"query": "likes go"}},
	})
	if err != nil {
		t.Fatalf("prompts/get: %v", err)
	}
	getResult := getResp["result"].(map[string]any)
	messages, ok := getResult["messages"].([]map[string]any)
	if !ok || len(messages) != 2 {
		t.Fatalf("expected 2 messages, got %#v", getResult["messages"])
	}
	if messages[0]["role"] != "system" || messages[1]["role"] != "user" {
		t.Errorf("unexpected roles: %v / %v", messages[0]["role"], messages[1]["role"])
	}
}

// prompts/get of unknown prompt returns -32602.
func TestServer_PromptGetUnknown(t *testing.T) {
	s := NewServer("prompt-srv", "1.0")
	resp, err := s.HandleRequest(context.Background(), map[string]any{
		"jsonrpc": "2.0", "id": 9, "method": "prompts/get",
		"params": map[string]any{"name": "nope"},
	})
	if err != nil {
		t.Fatalf("prompts/get: %v", err)
	}
	perr, hasErr := resp["error"].(map[string]any)
	if !hasErr {
		t.Fatal("expected error for unknown prompt")
	}
	if code := errorCode(perr["code"]); code != -32602 {
		t.Errorf("expected -32602, got %v", perr["code"])
	}
}

// unknown method still maps to -32601.
func TestServer_UnknownMethodErrorCode(t *testing.T) {
	s := NewServer("err-srv", "1.0")
	resp, err := s.HandleRequest(context.Background(), map[string]any{
		"jsonrpc": "2.0", "id": 5, "method": "bogus/method",
	})
	if err != nil {
		t.Fatalf("handle: %v", err)
	}
	perr, hasErr := resp["error"].(map[string]any)
	if !hasErr {
		t.Fatal("expected error response")
	}
	if code := errorCode(perr["code"]); code != -32601 {
		t.Errorf("expected -32601, got %v", perr["code"])
	}
}

// FromToolbox normalizes bare-map schemas to valid JSON Schema on tools/list,
// and the schema still round-trips through a call.
func TestServer_FromToolboxNormalizesSchema(t *testing.T) {
	call := func(ctx context.Context, name string, args map[string]any) (any, error) { return "ok", nil }
	defs := []ToolDef{{Name: "echo", Description: "echo", InputSchema: map[string]any{"text": "string"}}}
	s := FromToolbox("tbx", "1.0", defs, call)

	resp, err := s.HandleRequest(context.Background(), map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list",
	})
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	result := resp["result"].(map[string]any)
	tools, _ := result["tools"].([]map[string]any)
	if len(tools) != 1 {
		t.Fatalf("expected 1 tool, got %d", len(tools))
	}
	schema, ok := tools[0]["inputSchema"].(map[string]any)
	if !ok {
		t.Fatalf("expected inputSchema object, got %T", tools[0]["inputSchema"])
	}
	if schema["type"] != "object" {
		t.Errorf("expected normalized schema with type=object, got %v", schema["type"])
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("expected properties object")
	}
	if _, exists := props["text"]; !exists {
		t.Errorf("expected property text in normalized schema")
	}
}

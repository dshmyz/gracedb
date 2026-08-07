// Package mcp provides a simplified Model Context Protocol server.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

// Transport handles MCP message framing.
// MCP uses newline-delimited JSON (one JSON-RPC message per line).
type Transport interface {
	// Read reads one JSON-RPC request message (a complete line).
	Read() ([]byte, error)
	// Write writes one JSON-RPC response message (with newline terminator).
	Write([]byte) error
	// Close closes the transport.
	Close() error
}

// StdioTransport reads from stdin and writes to stdout.
type StdioTransport struct {
	scanner *bufio.Scanner
	enc     *json.Encoder
}

// NewStdioTransport creates a transport over os.Stdin / os.Stdout.
func NewStdioTransport() *StdioTransport {
	return &StdioTransport{
		scanner: bufio.NewScanner(os.Stdin),
		enc:     json.NewEncoder(os.Stdout),
	}
}

func (t *StdioTransport) Read() ([]byte, error) {
	if !t.scanner.Scan() {
		if err := t.scanner.Err(); err != nil {
			return nil, err
		}
		return nil, io.EOF
	}
	return t.scanner.Bytes(), nil
}

func (t *StdioTransport) Write(data []byte) error {
	// Use the encoder just for newline-terminated output
	_, err := os.Stdout.Write(data)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write([]byte("\n"))
	return err
}

func (t *StdioTransport) Close() error {
	return nil
}

// PipeTransport reads from and writes to an io.ReadWriter.
// Used for testing and in-process communication.
type PipeTransport struct {
	rw      io.ReadWriter
	scanner *bufio.Scanner
}

// NewPipeTransport creates a transport over a ReadWriter (e.g., in-memory pipe).
func NewPipeTransport(rw io.ReadWriter) *PipeTransport {
	return &PipeTransport{
		rw:      rw,
		scanner: bufio.NewScanner(rw),
	}
}

func (t *PipeTransport) Read() ([]byte, error) {
	if !t.scanner.Scan() {
		if err := t.scanner.Err(); err != nil {
			return nil, err
		}
		return nil, io.EOF
	}
	return t.scanner.Bytes(), nil
}

func (t *PipeTransport) Write(data []byte) error {
	_, err := t.rw.Write(data)
	if err != nil {
		return err
	}
	_, err = t.rw.Write([]byte("\n"))
	return err
}

func (t *PipeTransport) Close() error {
	if c, ok := t.rw.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

// Tool represents an MCP tool.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Handler     ToolHandler
}

// ToolHandler handles tool invocation.
type ToolHandler func(ctx context.Context, args map[string]any) (any, error)

// Server is an MCP-compatible JSON-RPC server.
type Server struct {
	name    string
	version string
	tools   map[string]*Tool
	// resources is keyed by URI.
	resources map[string]*Resource
	// prompts is keyed by prompt name.
	prompts map[string]*Prompt

	// enableTools/enableResources/enablePrompts gate which capability clusters
	// are advertised in the initialize handshake. NewServer enables all three;
	// FromToolbox enables only tools (backward compatibility).
	enableTools     bool
	enableResources bool
	enablePrompts   bool

	mu sync.RWMutex
}

// NewServer creates a new MCP server with all capability clusters (tools,
// resources and prompts) enabled. Use FromToolbox for a tools-only server.
func NewServer(name, version string) *Server {
	return &Server{
		name:            name,
		version:         version,
		tools:           make(map[string]*Tool),
		resources:       make(map[string]*Resource),
		prompts:         make(map[string]*Prompt),
		enableTools:     true,
		enableResources: true,
		enablePrompts:   true,
	}
}

// RegisterTool adds a tool to the server.
func (s *Server) RegisterTool(tool *Tool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tools[tool.Name] = tool
}

// RegisterTools adds multiple tools.
func (s *Server) RegisterTools(tools []*Tool) {
	for _, t := range tools {
		s.RegisterTool(t)
	}
}

// SetCapabilities configures which capability clusters are advertised in the
// initialize handshake. Calling it with all-false yields a server that answers
// no capability group. NewServer enables all three; FromToolbox enables only
// tools.
func (s *Server) SetCapabilities(tools, resources, prompts bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.enableTools = tools
	s.enableResources = resources
	s.enablePrompts = prompts
}

// HandleRequest processes a single MCP JSON-RPC request.
func (s *Server) HandleRequest(ctx context.Context, req map[string]any) (map[string]any, error) {
	method, _ := req["method"].(string)
	id, _ := req["id"]

	switch method {
	case "initialize":
		return s.handleInitialize(id)
	case "notifications/initialized":
		return s.handleInitialized(id)
	case "tools/list":
		return s.handleToolsList(id)
	case "tools/call":
		params, _ := req["params"].(map[string]any)
		return s.handleToolCall(ctx, id, params)
	case "resources/list":
		return s.handleResourcesList(id)
	case "resources/read":
		params, _ := req["params"].(map[string]any)
		return s.handleResourceRead(ctx, id, params)
	case "prompts/list":
		return s.handlePromptsList(id)
	case "prompts/get":
		params, _ := req["params"].(map[string]any)
		return s.handlePromptGet(ctx, id, params)
	default:
		return makeError(id, CodeMethodNotFound, fmt.Sprintf("method not found: %s", method)), nil
	}
}

// Serve runs the MCP server over the given transport.
// Reads JSON-RPC requests, dispatches them, and writes responses.
// Returns when the transport returns an error, io.EOF, or ctx is cancelled.
func (s *Server) Serve(ctx context.Context, t Transport) error {
	defer t.Close()

	for {
		data, err := t.Read()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
				return err
			}
		}

		if len(data) == 0 {
			continue
		}

		var req map[string]any
		if err := json.Unmarshal(data, &req); err != nil {
			resp := makeError(nil, -32700, "parse error")
			if writeErr := t.Write(toJSON(resp)); writeErr != nil {
				return writeErr
			}
			continue
		}

		resp, err := s.HandleRequest(ctx, req)
		if err != nil {
			resp = makeError(req["id"], CodeInternalError, err.Error())
		}
		if resp == nil {
			// A notification (no id, no result) is acknowledged silently.
			continue
		}
		if err := t.Write(toJSON(resp)); err != nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
				return err
			}
		}
	}
}

// RunStdio runs the MCP server over stdin/stdout.
// Convenience wrapper around Serve with StdioTransport.
func (s *Server) RunStdio(ctx context.Context) error {
	return s.Serve(ctx, NewStdioTransport())
}

// ToolDef describes a tool for MCP registration.
type ToolDef struct {
	Name        string
	Description string
	InputSchema map[string]any
}

// FromToolbox creates an MCP server from a toolbox.
// Bare-map input schemas in the tool definitions are normalized to legal JSON
// Schema. The resulting server advertises only the tools capability (matching
// the historical behavior).
func FromToolbox(name, version string, tools []ToolDef, call func(ctx context.Context, name string, args map[string]any) (any, error)) *Server {
	s := NewServer(name, version)
	s.enableResources = false
	s.enablePrompts = false
	for _, td := range tools {
		tool := &Tool{
			Name:        td.Name,
			Description: td.Description,
			InputSchema: NormalizeSchema(td.InputSchema, nil),
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				return call(ctx, td.Name, args)
			},
		}
		s.RegisterTool(tool)
	}
	return s
}

func (s *Server) handleInitialize(id any) (map[string]any, error) {
	s.mu.RLock()
	hasTools := s.enableTools
	hasResources := s.enableResources
	hasPrompts := s.enablePrompts
	s.mu.RUnlock()

	caps := map[string]any{}
	if hasTools {
		caps["tools"] = map[string]any{}
	}
	if hasResources {
		caps["resources"] = map[string]any{}
	}
	if hasPrompts {
		caps["prompts"] = map[string]any{}
	}

	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result": map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    caps,
			"serverInfo": map[string]any{
				"name":    s.name,
				"version": s.version,
			},
		},
	}, nil
}

// handleInitialized acknowledges the client's initialized notification.
// It is a notification (no id), so it returns a nil response that the serving
// loop skips writing.
func (s *Server) handleInitialized(_ any) (map[string]any, error) {
	return nil, nil
}

func (s *Server) handleResourcesList(id any) (map[string]any, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	resources := make([]map[string]any, 0, len(s.resources))
	for _, r := range s.resources {
		resources = append(resources, map[string]any{
			"uri":         r.URI,
			"name":        r.Name,
			"description": r.Description,
			"mimeType":    r.MIMEType,
		})
	}

	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  map[string]any{"resources": resources},
	}, nil
}

// handleResourceRead reads a resource by URI. An unknown URI maps to the
// MCP-specific resource-not-found code (-32002).
func (s *Server) handleResourceRead(ctx context.Context, id any, params map[string]any) (resp map[string]any, err error) {
	defer func() {
		if r := recover(); r != nil {
			resp = makeError(id, CodeInternalError, fmt.Sprintf("resource read panic: %v", r))
		}
	}()

	uri, _ := params["uri"].(string)
	if uri == "" {
		return makeError(id, CodeInvalidParams, "resource uri is required"), nil
	}

	s.mu.RLock()
	r, ok := s.resources[uri]
	if !ok {
		r, ok = s.matchResourceTemplate(uri)
	}
	s.mu.RUnlock()
	if !ok {
		return makeError(id, CodeResourceNotFound, fmt.Sprintf("resource not found: %s", uri)), nil
	}

	content, err := r.Read(ctx, uri)
	if err != nil {
		return makeError(id, CodeInternalError, err.Error()), nil
	}
	if content == nil {
		return makeError(id, CodeResourceNotFound, fmt.Sprintf("resource not found: %s", uri)), nil
	}

	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result": map[string]any{
			"contents": []map[string]any{
				{
					"uri":      content.URI,
					"mimeType": content.MIMEType,
					"text":     content.Text,
				},
			},
		},
	}, nil
}

func (s *Server) handlePromptsList(id any) (map[string]any, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	prompts := make([]map[string]any, 0, len(s.prompts))
	for _, p := range s.prompts {
		prompts = append(prompts, map[string]any{
			"name":        p.Name,
			"description": p.Description,
			"arguments":   p.Arguments,
		})
	}

	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  map[string]any{"prompts": prompts},
	}, nil
}

// matchResourceTemplate resolves a concrete resource URI against registered
// template URIs like "gracedb://memory/{id}". Per the MCP resource model, each
// {name} placeholder in the template matches one non-empty URI segment, so a
// registered template answers concrete reads within its shape. Exact keys are
// tried first by the caller; this only fills in template matches.
func (s *Server) matchResourceTemplate(uri string) (*Resource, bool) {
	for _, r := range s.resources {
		if resourceTemplateMatches(r.URI, uri) {
			return r, true
		}
	}
	return nil, false
}

// resourceTemplateMatches reports whether the concrete URI matches the template
// pattern. A {name} token matches exactly one path segment; other segments must
// match literally.
func resourceTemplateMatches(template, concrete string) bool {
	tParts := splitURISegments(template)
	cParts := splitURISegments(concrete)
	if len(tParts) != len(cParts) {
		return false
	}
	for i, t := range tParts {
		if isTemplateSegment(t) {
			if cParts[i] == "" {
				return false
			}
			continue
		}
		if t != cParts[i] {
			return false
		}
	}
	return true
}

// isTemplateSegment reports whether a URI segment is a {name} placeholder.
func isTemplateSegment(seg string) bool {
	return len(seg) >= 2 && seg[0] == '{' && seg[len(seg)-1] == '}'
}

// splitURISegments splits a URI into its non-empty "/" separated segments.
func splitURISegments(uri string) []string {
	var segs []string
	for _, s := range strings.Split(uri, "/") {
		if s != "" {
			segs = append(segs, s)
		}
	}
	return segs
}

// handlePromptGet looks up a prompt by name and renders it from its arguments.
func (s *Server) handlePromptGet(ctx context.Context, id any, params map[string]any) (resp map[string]any, err error) {
	defer func() {
		if r := recover(); r != nil {
			resp = makeError(id, CodeInternalError, fmt.Sprintf("prompt render panic: %v", r))
		}
	}()

	name, _ := params["name"].(string)
	if name == "" {
		return makeError(id, CodeInvalidParams, "prompt name is required"), nil
	}
	args, _ := params["arguments"].(map[string]string)

	s.mu.RLock()
	p, ok := s.prompts[name]
	s.mu.RUnlock()
	if !ok {
		return makeError(id, CodeInvalidParams, fmt.Sprintf("unknown prompt: %s", name)), nil
	}

	messages, err := p.Render(ctx, args)
	if err != nil {
		return makeError(id, CodeInternalError, err.Error()), nil
	}
	if messages == nil {
		return makeError(id, CodeInternalError, "prompt rendered no messages"), nil
	}

	mapped := make([]map[string]any, 0, len(messages))
	for _, m := range messages {
		mapped = append(mapped, map[string]any{
			"role": m.Role,
			"content": map[string]any{
				"type": m.Content.Type,
				"text": m.Content.Text,
			},
		})
	}

	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  map[string]any{"messages": mapped},
	}, nil
}

func (s *Server) handleToolsList(id any) (map[string]any, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	tools := make([]map[string]any, 0, len(s.tools))
	for _, t := range s.tools {
		tools = append(tools, map[string]any{
			"name":        t.Name,
			"description": t.Description,
			"inputSchema": t.InputSchema,
		})
	}

	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  map[string]any{"tools": tools},
	}, nil
}

// handleToolCall dispatches a tools/call request to the tool's handler.
// A panicking handler is recovered and surfaced as an internal error so a
// single bad tool cannot take down the serving loop.
func (s *Server) handleToolCall(ctx context.Context, id any, params map[string]any) (resp map[string]any, err error) {
	defer func() {
		if r := recover(); r != nil {
			resp = makeError(id, CodeInternalError, fmt.Sprintf("tool panic: %v", r))
		}
	}()

	name, _ := params["name"].(string)
	if name == "" {
		return makeError(id, CodeInvalidParams, "tool name is required"), nil
	}
	args, _ := params["arguments"].(map[string]any)

	s.mu.RLock()
	tool, ok := s.tools[name]
	s.mu.RUnlock()

	if !ok {
		return makeError(id, CodeInvalidParams, fmt.Sprintf("unknown tool: %s", name)), nil
	}

	result, err := tool.Handler(ctx, args)
	if err != nil {
		return makeError(id, CodeInternalError, err.Error()), nil
	}

	content := []map[string]any{
		{
			"type": "text",
			"text": formatResult(result),
		},
	}

	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result": map[string]any{
			"content": content,
			"isError": false,
		},
	}, nil
}

// formatResult marshals a result to pretty-printed JSON, or falls back to
// fmt.Sprintf if marshalling fails.
func formatResult(result any) string {
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return fmt.Sprintf("%v", result)
	}
	return string(data)
}

// toJSON marshals a value to compact JSON bytes. Cannot fail for the map
// types we produce internally, so we ignore the error.
func toJSON(v any) []byte {
	data, _ := json.Marshal(v)
	return data
}

func makeError(id any, code int, msg string) map[string]any {
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    code,
			"message": msg,
		},
	}
}

package mcp

import "context"

// Resource represents an addressable MCP resource, identified by a URI and
// read on demand.
type Resource struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
	Read        ResourceReader
}

// ResourceReader reads the text content of a resource.
type ResourceReader func(ctx context.Context, uri string) (*ResourceContent, error)

// ResourceContent is the payload returned by a resource read. Text holds the
// resource body; MIMEType overrides the definition's default when set.
type ResourceContent struct {
	URI      string `json:"uri"`
	MIMEType string `json:"mimeType,omitempty"`
	Text     string `json:"text"`
}

// ResourceDef describes a resource for registration.
type ResourceDef struct {
	URI         string
	Name        string
	Description string
	MIMEType    string
	Read        ResourceReader
}

// Prompt represents a prompt template that renders to a message sequence.
type Prompt struct {
	Name        string           `json:"name"`
	Description string           `json:"description,omitempty"`
	Arguments   []PromptArgument `json:"arguments,omitempty"`
	Render      PromptRenderer
}

// PromptArgument declares a single parameter accepted by a prompt template.
type PromptArgument struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

// PromptRenderer renders a prompt from its arguments into a message sequence.
type PromptRenderer func(ctx context.Context, args map[string]string) ([]PromptMessage, error)

// PromptMessage is a single message in a rendered prompt.
type PromptMessage struct {
	Role    string        `json:"role"` // "system" | "user" | "assistant"
	Content PromptContent `json:"content"`
}

// PromptContent holds the text content of a prompt message. Type is the MCP
// content-type discriminator, normally "text".
type PromptContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// PromptDef describes a prompt for registration.
type PromptDef struct {
	Name        string
	Description string
	Arguments   []PromptArgument
	Render      PromptRenderer
}

// RegisterResource adds a resource to the server.
func (s *Server) RegisterResource(r *Resource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resources[r.URI] = r
}

// RegisterResources adds multiple resources.
func (s *Server) RegisterResources(rs []*Resource) {
	for _, r := range rs {
		s.RegisterResource(r)
	}
}

// RegisterPrompt adds a prompt template to the server.
func (s *Server) RegisterPrompt(p *Prompt) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prompts[p.Name] = p
}

// RegisterPrompts adds multiple prompt templates.
func (s *Server) RegisterPrompts(ps []*Prompt) {
	for _, p := range ps {
		s.RegisterPrompt(p)
	}
}

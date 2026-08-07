package gracedb

import (
	"context"
	"log/slog"
	"time"

	"github.com/dshmyz/gracedb/pkg/graph"
	"github.com/dshmyz/gracedb/pkg/mcp"
	"github.com/dshmyz/gracedb/pkg/rdf"
	"github.com/dshmyz/gracedb/pkg/store"
	"github.com/dshmyz/gracedb/pkg/types"
)

// DB is the main database facade.
type DB struct {
	store_   *store.BadgerStore
	embedder types.Embedder
	graph_   *graph.GraphStore
	rdf_     *rdf.Store
	// mcpCaps, when non-nil, trims which capability clusters db.MCPServer()
	// advertises. Nil means all capabilities are enabled.
	mcpCaps *types.MCPServerCapabilities
}

// Option is a functional option for configuring the database.
type Option func(*types.Config)

// WithPath sets the database storage path.
func WithPath(path string) Option {
	return func(c *types.Config) {
		c.Path = path
	}
}

// WithIndexType sets the vector index type ("hnsw" or "flat").
func WithIndexType(indexType string) Option {
	return func(c *types.Config) {
		c.IndexType = indexType
	}
}

// WithSimilarity sets the similarity function ("cosine", "euclidean").
func WithSimilarity(fn string) Option {
	return func(c *types.Config) {
		c.SimilarityFn = fn
	}
}

// WithEmbedder sets the embedder for text-to-vector operations.
func WithEmbedder(e types.Embedder) Option {
	return func(c *types.Config) {
		c.Embedder = e
	}
}

// WithMemoryStrengthConfig tunes the memory strength (forgetting) curve used for
// memory scoring. Passing nil restores the default curve; per-memory
// DecayHalfLife still overrides at the record level.
func WithMemoryStrengthConfig(sc *types.StrengthConfig) Option {
	return func(c *types.Config) {
		c.StrengthConfig = sc
	}
}

// WithTTLInterval sets the background memory cleanup interval.
// Zero disables automatic cleanup.
func WithTTLInterval(d time.Duration) Option {
	return func(c *types.Config) {
		c.TTLInterval = d
	}
}

// WithSlowQueryThreshold sets the threshold for slow query logging.
// Zero disables slow query detection.
func WithSlowQueryThreshold(d time.Duration) Option {
	return func(c *types.Config) {
		c.SlowQueryThreshold = d
	}
}

// WithIndexTypes sets multiple vector index types for hybrid search.
// Use instead of WithIndexType when you want to combine indexes (e.g., hnsw + lsh).
func WithIndexTypes(idxTypes []string) Option {
	return func(c *types.Config) {
		c.IndexTypes = idxTypes
	}
}

// WithKVBackend replaces the default badger storage engine with an arbitrary
// KVBackend implementation (e.g. store.NewMemKV for a pure in-memory store).
// The graph, rdf, vector and memory layers run unchanged on any backend, so this
// makes the storage engine fully pluggable.
func WithKVBackend(kv types.KVBackend) Option {
	return func(c *types.Config) {
		c.KVBackend = kv
	}
}

// WithCapabilities selects which MCP capability clusters the db.MCPServer()
// facade advertises in the initialize handshake. When the option is omitted,
// every cluster (tools, resources and prompts) is enabled.
func WithCapabilities(tools, resources, prompts bool) Option {
	return func(c *types.Config) {
		c.MCPCaps = &types.MCPServerCapabilities{
			Tools:     tools,
			Resources: resources,
			Prompts:   prompts,
		}
	}
}

// Open opens or creates a gracedb database.
func Open(path string, opts ...Option) (*DB, error) {
	cfg := types.DefaultConfig()
	cfg.Path = path
	for _, o := range opts {
		o(cfg)
	}

	s, err := store.New(cfg)
	if err != nil {
		return nil, err
	}

	db := &DB{
		store_:   s,
		embedder: cfg.Embedder,
		graph_:   graph.NewGraphStore(s.KV()),
		rdf_:     rdf.NewStore(s.KV()),
		mcpCaps:  cfg.MCPCaps,
	}

	// Start background memory cleanup.
	s.StartMemoryCleanup(context.Background())

	return db, nil
}

// Vector returns the underlying BadgerStore.
func (db *DB) Vector() *store.BadgerStore {
	return db.store_
}

// Graph returns the property graph store.
func (db *DB) Graph() *graph.GraphStore {
	return db.graph_
}

// RDF returns the RDF triple store.
func (db *DB) RDF() *rdf.Store {
	return db.rdf_
}

// HasEmbedder reports whether an embedder is configured.
func (db *DB) HasEmbedder() bool {
	return db.embedder != nil
}

// NewMCPServer creates an MCP server exposing all gracedb tools.
func (db *DB) NewMCPServer(name, version string) *mcp.Server {
	toolbox := db.GraphRAGTools()
	defs := toolbox.Definitions()
	return mcp.FromToolbox(name, version, defs, toolbox.Call)
}

// MCPServer creates a complete MCP server exposing all three capability
// clusters: tools, resources and prompts. It composes the GraphRAG toolbox,
// the gracedb:// resource provider and the prompt templates into one server.
// Call WithCapabilities when opening the DB to trim which clusters are
// advertised.
func (db *DB) MCPServer() *mcp.Server {
	toolbox := db.GraphRAGTools()
	defs := toolbox.Definitions()

	s := mcp.NewServer("gracedb", "1.0")
	for _, td := range defs {
		tool := &mcp.Tool{
			Name:        td.Name,
			Description: td.Description,
			InputSchema: mcp.NormalizeSchema(td.InputSchema, nil),
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				return toolbox.Call(ctx, td.Name, args)
			},
		}
		s.RegisterTool(tool)
	}

	rs := db.GraphRAGResources()
	for _, rd := range rs.List() {
		res := &mcp.Resource{
			URI:         rd.URI,
			Name:        rd.Name,
			Description: rd.Description,
			MIMEType:    rd.MIMEType,
		}
		res.Read = func(ctx context.Context, uri string) (*mcp.ResourceContent, error) {
			return rs.Read(ctx, uri)
		}
		s.RegisterResource(res)
	}

	ps := db.GraphRAGPrompts()
	for _, pd := range ps.Defs() {
		s.RegisterPrompt(&mcp.Prompt{
			Name:        pd.Name,
			Description: pd.Description,
			Arguments:   pd.Arguments,
			Render:      pd.Render,
		})
	}

	if db.mcpCaps != nil {
		s.SetCapabilities(db.mcpCaps.Tools, db.mcpCaps.Resources, db.mcpCaps.Prompts)
	}
	return s
}

// Ready reports whether the database is accessible.
func (db *DB) Ready() bool {
	return db.store_.Ready()
}

// Close drains pending operations and closes the database.
func (db *DB) Close() error {
	slog.Info("gracedb: closing database")
	return db.store_.Close()
}

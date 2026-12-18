package gracedb

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/dshmyz/gracedb/pkg/graph"
	"github.com/dshmyz/gracedb/pkg/mcp"
	"github.com/dshmyz/gracedb/pkg/rdf"
	"github.com/dshmyz/gracedb/pkg/store"
	"github.com/dshmyz/gracedb/pkg/types"
)

// DB is the main database facade.
type DB struct {
	store_     *store.BadgerStore
	embedderMu sync.RWMutex
	embedder   types.Embedder
	// embedderModelOverride is Config.EmbedderModel: an explicit model
	// identifier that takes precedence over an embedder's ModelID().
	embedderModelOverride string
	// vectorDim is Config.VectorDim when fixed via WithVectorDim; 0 means the
	// expected dimension is derived from the current embedder's Dimension().
	vectorDim int
	graph_    *graph.GraphStore
	rdf_      *rdf.Store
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

// WithVectorDim fixes the expected embedding dimension. When set, Open verifies
// it against the embedder's reported dimension and every vector produced by the
// embedder is checked against it.
func WithVectorDim(dim int) Option {
	return func(c *types.Config) {
		c.VectorDim = dim
	}
}

// WithHNSWConfig configures the HNSW index: m is the max number of neighbors
// per node, efConstruction the candidate list size during insertion, and
// efSearch the candidate list size during search. Higher efSearch improves
// recall at the cost of more distance evaluations. Fields <= 0 use the defaults
// (M=16, EfConstruction=64, EfSearch=50); negative values fail Open with
// types.ErrInvalidConfig.
func WithHNSWConfig(m, efConstruction, efSearch int) Option {
	return func(c *types.Config) {
		c.HNSWConfig = &types.HNSWConfig{
			M:              m,
			EfConstruction: efConstruction,
			EfSearch:       efSearch,
		}
	}
}

// WithIVFConfig configures the IVF index: nClusters is the number of clusters
// and nProbe the number of nearest clusters searched per query (1 <= nProbe
// <= nClusters). Higher nProbe improves recall at the cost of scanning more
// vectors. An optional iterations argument sets the maximum k-means refinement
// iterations (<= 0 or omitted uses the default of 10). Defaults are 10
// clusters, 3 probes and 10 iterations.
func WithIVFConfig(nClusters, nProbe int, iterations ...int) Option {
	iters := 0
	if len(iterations) > 0 {
		iters = iterations[0]
	}
	return func(c *types.Config) {
		c.IVFConfig = &types.IVFConfig{NClusters: nClusters, NProbe: nProbe, Iterations: iters}
	}
}

// WithEmbedderModel sets an explicit model identifier used for vector-space
// validation. It takes precedence over an embedder implementing
// types.ModelIdentifier, and is intended for embedders that cannot report a
// model identity themselves. Data written under a different model is rejected
// with types.ErrModelMismatch until migrated with the Reembed* APIs.
func WithEmbedderModel(model string) Option {
	return func(c *types.Config) {
		c.EmbedderModel = model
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

	if cfg.VectorDim < 0 {
		return nil, fmt.Errorf("%w: invalid vector dim %d", types.ErrDimensionMismatch, cfg.VectorDim)
	}
	if cfg.VectorDim > 0 && cfg.Embedder != nil && cfg.Embedder.Dimension() > 0 && cfg.Embedder.Dimension() != cfg.VectorDim {
		return nil, fmt.Errorf("%w: config vector dim %d does not match embedder dimension %d",
			types.ErrDimensionMismatch, cfg.VectorDim, cfg.Embedder.Dimension())
	}

	s, err := store.New(cfg)
	if err != nil {
		return nil, err
	}

	db := &DB{
		store_:                s,
		embedder:              cfg.Embedder,
		embedderModelOverride: cfg.EmbedderModel,
		vectorDim:             cfg.VectorDim,
		graph_:                graph.NewGraphStore(s.KV()),
		rdf_:                  rdf.NewStore(s.KV()),
		mcpCaps:               cfg.MCPCaps,
	}
	s.SetEmbedderModel(db.currentEmbedderModel())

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
	return db.getEmbedder() != nil
}

// SetEmbedder hot-swaps the embedder used by text and memory operations on a
// live database. When the new embedder's dimension or model identity differs
// from vectors already stored in collections or memory buckets, subsequent
// writes and vector searches return types.ErrDimensionMismatch or
// types.ErrModelMismatch until the existing data is migrated with ReembedAll /
// ReembedCollection / ReembedMemoryBucket. Passing nil disables the embedder.
// If the database was opened with WithVectorDim, switching to an embedder with
// a different dimension is rejected.
func (db *DB) SetEmbedder(e types.Embedder) error {
	if e != nil && db.vectorDim > 0 && e.Dimension() > 0 && e.Dimension() != db.vectorDim {
		return fmt.Errorf("%w: config vector dim %d does not match embedder dimension %d",
			types.ErrDimensionMismatch, db.vectorDim, e.Dimension())
	}
	db.embedderMu.Lock()
	db.embedder = e
	model := db.modelForLocked()
	db.embedderMu.Unlock()
	db.store_.SetEmbedderModel(model)
	return nil
}

// SetEmbedderModel changes the model identifier used for vector-space
// validation on a live database (for embedders that do not implement
// types.ModelIdentifier). Existing data recorded under another model is
// rejected with types.ErrModelMismatch until migrated with the Reembed* APIs.
func (db *DB) SetEmbedderModel(model string) {
	db.embedderMu.Lock()
	db.embedderModelOverride = model
	resolved := db.modelForLocked()
	db.embedderMu.Unlock()
	db.store_.SetEmbedderModel(resolved)
}

// modelForLocked resolves the current model identifier; db.embedderMu must be held.
func (db *DB) modelForLocked() string {
	if db.embedderModelOverride != "" {
		return db.embedderModelOverride
	}
	if e, ok := db.embedder.(types.ModelIdentifier); ok {
		return e.ModelID()
	}
	return ""
}

func (db *DB) currentEmbedderModel() string {
	db.embedderMu.RLock()
	defer db.embedderMu.RUnlock()
	return db.modelForLocked()
}

func (db *DB) getEmbedder() types.Embedder {
	db.embedderMu.RLock()
	defer db.embedderMu.RUnlock()
	return db.embedder
}

// expectedEmbeddingDim returns the dimension every embedder output must have,
// or 0 when it is unknown.
func (db *DB) expectedEmbeddingDim() int {
	if db.vectorDim > 0 {
		return db.vectorDim
	}
	if e := db.getEmbedder(); e != nil {
		return e.Dimension()
	}
	return 0
}

func (db *DB) checkEmbedding(vec []float32) error {
	if dim := db.expectedEmbeddingDim(); dim > 0 && len(vec) != dim {
		return fmt.Errorf("%w: embedder returned dimension %d, expected %d",
			types.ErrDimensionMismatch, len(vec), dim)
	}
	return nil
}

func (db *DB) checkEmbeddingBatch(vectors [][]float32, texts int) error {
	if len(vectors) != texts {
		return fmt.Errorf("embedder returned %d vectors for %d texts", len(vectors), texts)
	}
	for _, vec := range vectors {
		if err := db.checkEmbedding(vec); err != nil {
			return err
		}
	}
	return nil
}

// embedBatchChecked runs EmbedBatch on the current embedder and validates the
// count and dimension of the returned vectors.
func (db *DB) embedBatchChecked(ctx context.Context, texts []string) ([][]float32, error) {
	e := db.getEmbedder()
	if e == nil {
		return nil, types.ErrEmbedderNotConfigured
	}
	vectors, err := e.EmbedBatch(ctx, texts)
	if err != nil {
		return nil, err
	}
	if err := db.checkEmbeddingBatch(vectors, len(texts)); err != nil {
		return nil, err
	}
	return vectors, nil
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

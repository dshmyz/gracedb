package types

import (
	"context"
	"time"
)

// Embedding represents a vector embedding with optional metadata.
type Embedding struct {
	ID           string            `json:"id"`
	CollectionID string            `json:"collection_id"`
	Collection   string            `json:"collection"`
	Vector       []float32         `json:"vector"`
	Content      string            `json:"content,omitempty"`
	DocID        string            `json:"doc_id,omitempty"`
	Metadata     map[string]string `json:"metadata,omitempty"`
	ACL          []string          `json:"acl,omitempty"`
	CreatedAt    time.Time         `json:"created_at"`
}

// ScoredEmbedding is an embedding with a similarity score.
type ScoredEmbedding struct {
	Embedding
	Score float32 `json:"score"`
}

// ReembedResult reports the outcome of a vector re-embedding migration.
type ReembedResult struct {
	Total     int    // number of records examined
	Migrated  int    // records whose vectors were regenerated
	Skipped   int    // records without content that could not be re-embedded
	Dimension int    // dimension of the regenerated vectors (0 when none)
	Model     string // model identifier of the regenerated vectors ("" when none or unknown)
}

// ReembedProgress reports progress within one re-embedding scope. Done and
// Total count records with stored content that are sent to the embedder;
// records without content are not included. Scope is "collection:<name>" for
// a collection and the bucket ID (e.g. "memory:user:u:default") for a memory
// bucket.
type ReembedProgress struct {
	Scope string
	Done  int
	Total int
}

// ReembedOptions controls how a re-embedding operation runs. A nil
// *ReembedOptions uses the defaults (Background context, batch size 64, no
// progress callback).
type ReembedOptions struct {
	// Context cancels the operation between batches; cancellation is also
	// passed to the embedder. Nil means context.Background().
	Context context.Context
	// BatchSize is the number of texts embedded per EmbedBatch call.
	// Values <= 0 select the default of 64.
	BatchSize int
	// OnProgress, when non-nil, is called after each batch of the current
	// scope has been embedded. It is never called while holding a store lock.
	OnProgress func(ReembedProgress)
}

// SearchOptions controls how similarity and full-text searches behave.
type SearchOptions struct {
	TopK            int
	Threshold       float32
	Filter          map[string]string
	Collection      string
	UseVectorSearch bool
	UseTextSearch   bool
	Metadata        []string
	// MetadataFilter requires exact key=value matches on embedding metadata.
	MetadataFilter map[string]string
	// ACL filters results to embeddings where at least one ACL entry matches.
	ACL []string
	// MetadataExists requires the given metadata keys to be present.
	MetadataExists []string
	// DocID filters results to a specific document ID.
	DocID string
	// QueryText is the original text query, used by FTS search and Reranker.
	QueryText string
	// Reranker applies secondary re-ranking after initial retrieval. Nil = skip.
	Reranker Reranker
	// RerankCandidates, when > 0 and Reranker is set, over-fetches this many
	// candidates before reranking and then truncates the reranked list to TopK.
	// Values smaller than TopK are clamped to TopK; 0 means no over-fetch
	// (rerank only the TopK candidates).
	RerankCandidates int
	// Context carries a deadline/cancellation for search. If nil,
	// context.Background() is used. Pass a context with timeout to prevent
	// vector searches from blocking indefinitely.
	Context context.Context
}

// Collection represents a namespace for embeddings.
type Collection struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	CreatedAt      time.Time `json:"created_at"`
	DocumentCount  int       `json:"document_count"`
	EmbeddingCount int       `json:"embedding_count"`
}

// Document is a generic document store entry.
type Document struct {
	ID        string            `json:"id"`
	Source    string            `json:"source,omitempty"`
	Content   string            `json:"content"`
	Metadata  map[string]string `json:"metadata,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
}

// Session represents a conversational session.
type Session struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Metadata  map[string]string `json:"metadata,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
	UpdatedAt time.Time         `json:"updated_at"`
}

// Message represents a single message in a session.
type Message struct {
	ID        string            `json:"id"`
	SessionID string            `json:"session_id"`
	Role      string            `json:"role"`
	Content   string            `json:"content"`
	Metadata  map[string]string `json:"metadata,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
}

// Config holds database configuration.
type Config struct {
	Path             string
	VectorDim        int
	SimilarityFn     string
	IndexType        string   // "hnsw" (default) / "ivf" / "flat" / "lsh"
	IndexTypes       []string // multi-index: use >1 types for hybrid search
	HNSWConfig       *HNSWConfig
	IVFConfig        *IVFConfig
	Logger           func(msg string, args ...any)
	AutoSave         bool
	ValueLogFileSize int64
	Embedder         Embedder
	// EmbedderModel overrides the model identifier used for vector-space
	// validation, for embedders that do not implement ModelIdentifier.
	EmbedderModel string
	// TTLInterval controls how often the background memory cleanup runs.
	// Zero means no automatic cleanup.
	TTLInterval time.Duration
	// SlowQueryThreshold logs a warning when a search takes longer than this.
	// Zero disables slow query detection.
	SlowQueryThreshold time.Duration
	// StrengthConfig tunes the memory strength (forgetting) curve. Nil uses the
	// defaults; per-memory DecayHalfLife still overrides at the record level.
	StrengthConfig *StrengthConfig
	// KVBackend, when non-nil, replaces the default badger storage engine. The
	// graph, rdf, vector and memory layers run unchanged on any KVBackend
	// implementation (e.g. a pure in-memory engine). Empty keeps the default.
	KVBackend KVBackend
	// MCPCaps, when non-nil, selects which MCP capability clusters the
	// db.MCPServer() facade advertises. A nil value means all capabilities are
	// enabled (the default). Each bool defaults to true when nil.
	MCPCaps *MCPServerCapabilities
}

// MCPServerCapabilities selects which MCP capability clusters gracedb's
// server exposes. It is a plain data carrier (no mcp import) so pkg/types
// stays dependency-free; db.MCPServer() maps it onto the mcp.Server toggles.
type MCPServerCapabilities struct {
	Tools     bool
	Resources bool
	Prompts   bool
}

// HNSWConfig holds HNSW index parameters.
type HNSWConfig struct {
	M              int
	EfConstruction int
	EfSearch       int
}

// IVFConfig holds IVF index parameters. NClusters is the number of clusters
// (must be >= 1); NProbe is the number of nearest clusters searched per query
// (1 <= NProbe <= NClusters). Higher NProbe improves recall at the cost of
// scanning more vectors.
type IVFConfig struct {
	NClusters int
	NProbe    int
	// Iterations is the maximum number of k-means refinement iterations during
	// IVF training. Values <= 0 use the default of 10.
	Iterations int
}

// DefaultConfig returns a config with sensible defaults.
func DefaultConfig() *Config {
	return &Config{
		Path:         "",
		VectorDim:    0,
		SimilarityFn: "cosine",
		IndexType:    "hnsw",
		HNSWConfig: &HNSWConfig{
			M:              16,
			EfConstruction: 64,
			EfSearch:       50,
		},
		IVFConfig: &IVFConfig{
			NClusters:  10,
			NProbe:     3,
			Iterations: 10,
		},
		AutoSave:           true,
		TTLInterval:        5 * time.Minute,
		SlowQueryThreshold: time.Second,
	}
}

// Option is a functional option for Config.
type Option func(*Config)

// StoreStats holds database statistics.
type StoreStats struct {
	CollectionCount int
	EmbeddingCount  int
	SessionCount    int
	MessageCount    int
	DocumentCount   int
	IndexSize       int
}

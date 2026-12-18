package types

import "context"

// Reranker re-ranks search results based on a secondary scoring method.
type Reranker interface {
	Rerank(query string, candidates []ScoredEmbedding) ([]ScoredEmbedding, error)
}

// ContextReranker is an optional extension implemented by rerankers that need
// the search context for deadlines or cancellation (for example remote HTTP
// rerankers). Search calls RerankContext when a Reranker also implements this
// interface, and falls back to Rerank otherwise.
type ContextReranker interface {
	Reranker
	RerankContext(ctx context.Context, query string, candidates []ScoredEmbedding) ([]ScoredEmbedding, error)
}

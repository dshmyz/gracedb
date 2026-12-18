package types

import "context"

// Embedder generates vector embeddings from text.
type Embedder interface {
	Embed(ctx context.Context, text string) ([]float32, error)
	EmbedBatch(ctx context.Context, texts []string) ([][]float32, error)
	Dimension() int
}

// ModelIdentifier is an optional interface an Embedder may implement to report
// a stable identifier of the model behind its vectors (e.g.
// "openai/text-embedding-3-small"). When non-empty (or overridden explicitly),
// the store records it per collection and memory bucket and rejects writes and
// vector searches made with a different model using types.ErrModelMismatch;
// existing data is migrated with the Reembed* APIs.
type ModelIdentifier interface {
	ModelID() string
}

// Command rerank_cross_encoder demonstrates wiring a remote cross-encoder
// reranker into gracedb search: fetch a wider candidate pool, rerank it with the
// remote model, and return the top results.
//
// Required environment variables:
//
//	RERANK_ENDPOINT  e.g. https://api.jina.ai/v1/rerank
//	RERANK_MODEL     e.g. jina-reranker-v2-base-multilingual
//	RERANK_API_KEY   optional bearer token
package main

import (
	"context"
	"fmt"
	"hash/fnv"
	"log"
	"os"

	"github.com/dshmyz/gracedb/pkg/gracedb"
	"github.com/dshmyz/gracedb/pkg/rerank"
	"github.com/dshmyz/gracedb/pkg/types"
)

// hashEmbedder is a deterministic placeholder embedder so the example runs
// without a real embedding service. Replace it with your real embedder.
type hashEmbedder struct{}

func (hashEmbedder) Dimension() int { return 8 }

func (h hashEmbedder) Embed(_ context.Context, text string) ([]float32, error) {
	vec := make([]float32, h.Dimension())
	fnvHash := fnv.New32a()
	fnvHash.Write([]byte(text))
	sum := fnvHash.Sum32()
	for i := range vec {
		vec[i] = float32((sum>>(uint(i)*4))&0xF) / 15.0
	}
	return vec, nil
}

func (h hashEmbedder) EmbedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, text := range texts {
		vec, err := h.Embed(ctx, text)
		if err != nil {
			return nil, err
		}
		out[i] = vec
	}
	return out, nil
}

func main() {
	endpoint := os.Getenv("RERANK_ENDPOINT")
	model := os.Getenv("RERANK_MODEL")
	apiKey := os.Getenv("RERANK_API_KEY")
	if endpoint == "" {
		fmt.Println("set RERANK_ENDPOINT (and optional RERANK_MODEL / RERANK_API_KEY) to run this example")
		return
	}

	db, err := gracedb.Open("", gracedb.WithEmbedder(hashEmbedder{}))
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	if _, err := db.CreateCollection("docs"); err != nil {
		log.Fatal(err)
	}

	docs := []string{
		"Go is a statically typed compiled programming language.",
		"Python is popular for data science and machine learning.",
		"How to bake sourdough bread at home.",
		"Vector databases store embeddings for similarity search.",
	}
	for i, doc := range docs {
		if _, err := db.InsertText("docs", fmt.Sprintf("doc-%d", i), doc, nil); err != nil {
			log.Fatal(err)
		}
	}

	query := "programming language for building servers"
	embedder := hashEmbedder{}
	queryVec, err := embedder.Embed(context.Background(), query)
	if err != nil {
		log.Fatal(err)
	}

	results, err := db.Search("docs", queryVec, types.SearchOptions{
		TopK:             2,
		UseVectorSearch:  true,
		QueryText:        query,
		Reranker:         rerank.NewHTTPReranker(endpoint, model, apiKey),
		RerankCandidates: len(docs), // rerank all candidates, then truncate to TopK
	})
	if err != nil {
		log.Fatal(err)
	}
	for i, r := range results {
		fmt.Printf("%d. score=%.4f id=%s content=%s\n", i+1, r.Score, r.ID, r.Content)
	}
}

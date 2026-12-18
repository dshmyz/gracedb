// Package rerank provides transport adapters for secondary reranking models.
package rerank

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"time"

	"github.com/dshmyz/gracedb/pkg/types"
)

const maxRerankResponseBytes = 4 << 20

// HTTPReranker calls a remote cross-encoder rerank endpoint using the Jina /
// Cohere-style JSON protocol:
//
//	POST {"model": "...", "query": "...", "documents": ["...", ...]}
//	200  {"results":[{"index":0,"relevance_score":0.98}, ...]}
//
// Returned indices refer to positions in the candidates slice and results are
// ordered by descending relevance_score. Candidates not mentioned in the
// response are appended afterwards in their original order with a score just
// below the lowest returned relevance_score.
type HTTPReranker struct {
	Endpoint string
	Model    string
	APIKey   string
	Client   *http.Client
}

// NewHTTPReranker creates an HTTPReranker with a default 30s timeout client.
// apiKey may be empty for endpoints without authentication.
func NewHTTPReranker(endpoint, model, apiKey string) *HTTPReranker {
	return &HTTPReranker{
		Endpoint: endpoint,
		Model:    model,
		APIKey:   apiKey,
		Client:   &http.Client{Timeout: 30 * time.Second},
	}
}

type httpRerankRequest struct {
	Model     string   `json:"model,omitempty"`
	Query     string   `json:"query"`
	Documents []string `json:"documents"`
}

type httpRerankResult struct {
	Index          int     `json:"index"`
	RelevanceScore float64 `json:"relevance_score"`
}

type httpRerankResponse struct {
	Results []httpRerankResult `json:"results"`
}

// Rerank sends the candidate contents to the configured endpoint and returns
// them ordered by the remote relevance scores (which replace the candidates'
// scores). It implements types.Reranker.
func (r *HTTPReranker) Rerank(query string, candidates []types.ScoredEmbedding) ([]types.ScoredEmbedding, error) {
	return r.RerankContext(context.Background(), query, candidates)
}

// RerankContext is Rerank with request-scoped cancellation/deadline support.
// It implements types.ContextReranker.
func (r *HTTPReranker) RerankContext(ctx context.Context, query string, candidates []types.ScoredEmbedding) ([]types.ScoredEmbedding, error) {
	if len(candidates) == 0 {
		return candidates, nil
	}
	if r.Endpoint == "" {
		return nil, errors.New("rerank: endpoint is empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	docs := make([]string, len(candidates))
	for i, c := range candidates {
		docs[i] = c.Content
	}
	payload, err := json.Marshal(httpRerankRequest{Model: r.Model, Query: query, Documents: docs})
	if err != nil {
		return nil, fmt.Errorf("rerank: encode request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.Endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("rerank: create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if r.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+r.APIKey)
	}

	client := r.Client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rerank: request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("rerank: endpoint returned %s: %s", resp.Status, string(snippet))
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRerankResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("rerank: read response: %w", err)
	}
	if len(body) > maxRerankResponseBytes {
		return nil, fmt.Errorf("rerank: response exceeds %d bytes", maxRerankResponseBytes)
	}
	var decoded httpRerankResponse
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, fmt.Errorf("rerank: decode response: %w", err)
	}

	type scoredCandidate struct {
		index int
		score float64
	}
	seen := make([]bool, len(candidates))
	ranked := make([]scoredCandidate, 0, len(decoded.Results))
	for _, res := range decoded.Results {
		if res.Index < 0 || res.Index >= len(candidates) {
			return nil, fmt.Errorf("rerank: response index %d out of range [0,%d)", res.Index, len(candidates))
		}
		if seen[res.Index] {
			continue
		}
		seen[res.Index] = true
		ranked = append(ranked, scoredCandidate{index: res.Index, score: res.RelevanceScore})
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		return ranked[i].index < ranked[j].index
	})

	out := make([]types.ScoredEmbedding, 0, len(candidates))
	minScore := math.Inf(1)
	for _, res := range ranked {
		if res.score < minScore {
			minScore = res.score
		}
		c := candidates[res.index]
		c.Score = float32(res.score)
		out = append(out, c)
	}
	if len(ranked) > 0 {
		fallback := math.Nextafter32(float32(minScore), float32(math.Inf(-1)))
		for i, c := range candidates {
			if !seen[i] {
				c.Score = fallback
				out = append(out, c)
			}
		}
	} else {
		for i, c := range candidates {
			if !seen[i] {
				out = append(out, c)
			}
		}
	}
	return out, nil
}

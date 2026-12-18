package rerank

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dshmyz/gracedb/pkg/types"
)

func TestHTTPReranker_ReordersWithRemoteScores(t *testing.T) {
	var gotAuth, gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"results":[{"index":2,"relevance_score":0.95},{"index":0,"relevance_score":0.5},{"index":1,"relevance_score":0.1}]}`))
	}))
	defer server.Close()

	rr := NewHTTPReranker(server.URL+"/v1/rerank", "cross-encoder-test", "secret-key")
	candidates := []types.ScoredEmbedding{
		{Embedding: types.Embedding{ID: "a", Content: "first doc"}, Score: 0.9},
		{Embedding: types.Embedding{ID: "b", Content: "second doc"}, Score: 0.8},
		{Embedding: types.Embedding{ID: "c", Content: "third doc"}, Score: 0.7},
	}
	out, err := rr.Rerank("query", candidates)
	if err != nil {
		t.Fatalf("rerank: %v", err)
	}
	if grad, want := []string{"c", "a", "b"}, out; len(grad) != len(want) {
		t.Fatalf("unexpected length %d", len(out))
	}
	wantIDs := []string{"c", "a", "b"}
	for i, id := range wantIDs {
		if out[i].ID != id {
			t.Fatalf("position %d: want %s got %s", i, id, out[i].ID)
		}
	}
	if out[0].Score != 0.95 {
		t.Fatalf("expected relevance score 0.95, got %v", out[0].Score)
	}
	if gotAuth != "Bearer secret-key" {
		t.Fatalf("expected bearer auth, got %q", gotAuth)
	}
	if gotPath != "/v1/rerank" {
		t.Fatalf("unexpected path %q", gotPath)
	}
}

func TestHTTPReranker_ErrorsAndPartialResults(t *testing.T) {
	t.Run("http error", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "overloaded", http.StatusServiceUnavailable)
		}))
		defer server.Close()
		rr := NewHTTPReranker(server.URL, "", "")
		_, err := rr.Rerank("q", []types.ScoredEmbedding{{Embedding: types.Embedding{ID: "a", Content: "x"}}})
		if err == nil || !strings.Contains(err.Error(), "503") {
			t.Fatalf("expected 503 error, got %v", err)
		}
	})

	t.Run("invalid index", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"results":[{"index":5,"relevance_score":0.9}]}`))
		}))
		defer server.Close()
		rr := NewHTTPReranker(server.URL, "", "")
		_, err := rr.Rerank("q", []types.ScoredEmbedding{{Embedding: types.Embedding{ID: "a", Content: "x"}}})
		if err == nil {
			t.Fatal("expected invalid index error")
		}
	})

	t.Run("partial results append remaining", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"results":[{"index":1,"relevance_score":0.9}]}`))
		}))
		defer server.Close()
		rr := NewHTTPReranker(server.URL, "", "")
		candidates := []types.ScoredEmbedding{
			{Embedding: types.Embedding{ID: "a", Content: "x"}, Score: 0.5},
			{Embedding: types.Embedding{ID: "b", Content: "y"}, Score: 0.4},
		}
		out, err := rr.Rerank("q", candidates)
		if err != nil {
			t.Fatalf("rerank: %v", err)
		}
		if len(out) != 2 || out[0].ID != "b" || out[1].ID != "a" {
			t.Fatalf("unexpected output: %+v", out)
		}
		if out[1].Score >= out[0].Score {
			t.Fatalf("unmentioned candidate score %v must be below lowest reranked score %v", out[1].Score, out[0].Score)
		}
	})

	t.Run("unsorted response is sorted by relevance score", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"results":[{"index":0,"relevance_score":0.1},{"index":1,"relevance_score":0.9}]}`))
		}))
		defer server.Close()
		rr := NewHTTPReranker(server.URL, "", "")
		candidates := []types.ScoredEmbedding{
			{Embedding: types.Embedding{ID: "a", Content: "x"}},
			{Embedding: types.Embedding{ID: "b", Content: "y"}},
		}
		out, err := rr.Rerank("q", candidates)
		if err != nil {
			t.Fatalf("rerank: %v", err)
		}
		if len(out) != 2 || out[0].ID != "b" || out[1].ID != "a" {
			t.Fatalf("expected descending relevance scores, got %+v", out)
		}
	})

	t.Run("context deadline cancels request", func(t *testing.T) {
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		defer server.Close()
		defer close(release)
		rr := NewHTTPReranker(server.URL, "", "")
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := rr.RerankContext(ctx, "q", []types.ScoredEmbedding{{Embedding: types.Embedding{ID: "a", Content: "x"}}})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected deadline exceeded, got %v", err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("request was not canceled promptly: %v", elapsed)
		}
	})

	t.Run("oversized response is rejected", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(strings.Repeat("a", maxRerankResponseBytes+1)))
		}))
		defer server.Close()
		rr := NewHTTPReranker(server.URL, "", "")
		_, err := rr.Rerank("q", []types.ScoredEmbedding{{Embedding: types.Embedding{ID: "a", Content: "x"}}})
		if err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("expected oversized response error, got %v", err)
		}
	})
}

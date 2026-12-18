package semanticrouter

import (
	"context"
	"testing"
)

type dimEmbedder struct {
	dim int
}

func (d *dimEmbedder) Embed(_ context.Context, _ string) ([]float32, error) {
	v := make([]float32, d.dim)
	for i := range v {
		v[i] = 1
	}
	return v, nil
}

func (d *dimEmbedder) EmbedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range texts {
		v, err := d.Embed(ctx, texts[i])
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (d *dimEmbedder) Dimension() int { return d.dim }

func TestRouter_EmbedderDimensionChangeInvalidatesCache(t *testing.T) {
	embedder := &dimEmbedder{dim: 4}
	router := NewRouter(embedder, Config{Threshold: 0.5, TopK: 1})
	if err := router.Add(&Route{
		Name:       "weather",
		Utterances: []string{"what is the weather"},
	}); err != nil {
		t.Fatal(err)
	}

	res, err := router.Route(context.Background(), "weather today")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Matched || res.RouteName != "weather" {
		t.Fatalf("expected weather match at dim 4, got %+v", res)
	}

	// Same embedder object starts returning a different dimension. Cached
	// utterance vectors must not silently score 0 against the new query.
	embedder.dim = 8
	res, err = router.Route(context.Background(), "weather today")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Matched || res.RouteName != "weather" {
		t.Fatalf("expected weather match after dimension change, got %+v", res)
	}

	// Swapping the embedder also clears cached vectors.
	if err := router.SetEmbedder(&dimEmbedder{dim: 12}); err != nil {
		t.Fatal(err)
	}
	res, err = router.Route(context.Background(), "weather today")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Matched || res.RouteName != "weather" {
		t.Fatalf("expected weather match after SetEmbedder, got %+v", res)
	}
}

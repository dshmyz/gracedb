package store

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

func TestReembedCollectionWithOptions_BatchesAndProgress(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, err := s.Upsert("c", fmt.Sprintf("d%d", i), []float32{1, float32(i)}, fmt.Sprintf("text %d", i), nil, nil); err != nil {
			t.Fatal(err)
		}
	}

	base := fixedDimEmbedBatch(4)
	var batchSizes []int
	embed := func(ctx context.Context, texts []string) ([][]float32, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		batchSizes = append(batchSizes, len(texts))
		return base(ctx, texts)
	}
	var progress []types.ReembedProgress
	res, err := s.ReembedCollectionWithOptions("c", embed, &types.ReembedOptions{
		BatchSize: 2,
		OnProgress: func(p types.ReembedProgress) {
			progress = append(progress, p)
		},
	})
	if err != nil {
		t.Fatalf("reembed: %v", err)
	}
	if res.Total != 5 || res.Migrated != 5 || res.Dimension != 4 {
		t.Fatalf("unexpected result: %+v", res)
	}
	wantSizes := []int{2, 2, 1}
	if len(batchSizes) != len(wantSizes) {
		t.Fatalf("expected batch sizes %v, got %v", wantSizes, batchSizes)
	}
	for i := range wantSizes {
		if batchSizes[i] != wantSizes[i] {
			t.Fatalf("expected batch sizes %v, got %v", wantSizes, batchSizes)
		}
	}
	wantProgress := []types.ReembedProgress{
		{Scope: "collection:c", Done: 2, Total: 5},
		{Scope: "collection:c", Done: 4, Total: 5},
		{Scope: "collection:c", Done: 5, Total: 5},
	}
	if len(progress) != len(wantProgress) {
		t.Fatalf("expected progress %+v, got %+v", wantProgress, progress)
	}
	for i := range wantProgress {
		if progress[i] != wantProgress[i] {
			t.Fatalf("expected progress %+v, got %+v", wantProgress, progress)
		}
	}
}

func TestReembedCollectionWithOptions_DefaultBatchSize(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	const n = 70
	for i := 0; i < n; i++ {
		if _, err := s.Upsert("c", fmt.Sprintf("d%03d", i), []float32{1, 0}, fmt.Sprintf("text %d", i), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	base := fixedDimEmbedBatch(3)
	var batchSizes []int
	embed := func(ctx context.Context, texts []string) ([][]float32, error) {
		batchSizes = append(batchSizes, len(texts))
		return base(ctx, texts)
	}
	// Nil options must behave like the default (batch size 64, no callback).
	res, err := s.ReembedCollectionWithOptions("c", embed, nil)
	if err != nil {
		t.Fatalf("reembed: %v", err)
	}
	if res.Migrated != n {
		t.Fatalf("expected %d migrated, got %+v", n, res)
	}
	wantSizes := []int{64, 6}
	if len(batchSizes) != len(wantSizes) {
		t.Fatalf("expected batch sizes %v, got %v", wantSizes, batchSizes)
	}
	for i := range wantSizes {
		if batchSizes[i] != wantSizes[i] {
			t.Fatalf("expected batch sizes %v, got %v", wantSizes, batchSizes)
		}
	}
}

func TestReembedCollectionWithOptions_CancelMidwayLeavesDataUntouched(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Upsert("c", "d1", []float32{1, 0}, "alpha", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Upsert("c", "d2", []float32{0, 1}, "beta", nil, nil); err != nil {
		t.Fatal(err)
	}
	coll, err := s.GetCollection("c")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	base := fixedDimEmbedBatch(4)
	calls := 0
	embed := func(c context.Context, texts []string) ([][]float32, error) {
		calls++
		if err := c.Err(); err != nil {
			return nil, err
		}
		out, err := base(c, texts)
		if err != nil {
			return nil, err
		}
		// Cancel after the first batch succeeds; the next batch must not run.
		cancel()
		return out, nil
	}
	var progress []types.ReembedProgress
	_, err = s.ReembedCollectionWithOptions("c", embed, &types.ReembedOptions{
		Context:   ctx,
		BatchSize: 1,
		OnProgress: func(p types.ReembedProgress) {
			progress = append(progress, p)
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected 1 embedder call, got %d", calls)
	}
	if len(progress) != 1 || progress[0].Done != 1 {
		t.Fatalf("expected only first batch progress, got %+v", progress)
	}

	vectors, err := s.ReadVectors(coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	for id, vec := range vectors {
		if len(vec) != 2 {
			t.Fatalf("vector %s was modified despite cancellation: dim %d", id, len(vec))
		}
	}
	dim, err := s.collectionDim(coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	if dim != 2 {
		t.Fatalf("expected recorded dim 2 after cancellation, got %d", dim)
	}
}

func TestReembedCollectionWithOptions_PreCanceledContext(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateCollection("c"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Upsert("c", "d1", []float32{1, 0}, "alpha", nil, nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	calls := 0
	embed := func(c context.Context, texts []string) ([][]float32, error) {
		calls++
		return fixedDimEmbedBatch(4)(c, texts)
	}
	_, err := s.ReembedCollectionWithOptions("c", embed, &types.ReembedOptions{Context: ctx})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if calls != 0 {
		t.Fatalf("expected embedder not to be called, got %d calls", calls)
	}
}

func TestReembedMemoryBucketWithOptions_ProgressAndCancel(t *testing.T) {
	t.Run("progress", func(t *testing.T) {
		s := newTestStore(t)
		for i, content := range []string{"cats", "dogs", "birds"} {
			if _, err := s.SaveMemory(types.MemorySaveRequest{
				MemoryID: fmt.Sprintf("m%d", i), UserID: "u", Content: content, Vector: []float32{1, float32(i)},
			}); err != nil {
				t.Fatal(err)
			}
		}
		bucketID := "memory:user:u:default"
		var progress []types.ReembedProgress
		res, err := s.ReembedMemoryBucketWithOptions(bucketID, fixedDimEmbedBatch(3), &types.ReembedOptions{
			BatchSize: 2,
			OnProgress: func(p types.ReembedProgress) {
				progress = append(progress, p)
			},
		})
		if err != nil {
			t.Fatalf("reembed bucket: %v", err)
		}
		if res.Total != 3 || res.Migrated != 3 || res.Dimension != 3 {
			t.Fatalf("unexpected result: %+v", res)
		}
		want := []types.ReembedProgress{
			{Scope: bucketID, Done: 2, Total: 3},
			{Scope: bucketID, Done: 3, Total: 3},
		}
		if len(progress) != len(want) {
			t.Fatalf("expected progress %+v, got %+v", want, progress)
		}
		for i := range want {
			if progress[i] != want[i] {
				t.Fatalf("expected progress %+v, got %+v", want, progress)
			}
		}
	})

	t.Run("cancel", func(t *testing.T) {
		s := newTestStore(t)
		for i, content := range []string{"cats", "dogs"} {
			if _, err := s.SaveMemory(types.MemorySaveRequest{
				MemoryID: fmt.Sprintf("m%d", i), UserID: "u", Content: content, Vector: []float32{1, float32(i)},
			}); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		base := fixedDimEmbedBatch(3)
		embed := func(c context.Context, texts []string) ([][]float32, error) {
			out, err := base(c, texts)
			if err != nil {
				return nil, err
			}
			cancel()
			return out, nil
		}
		_, err := s.ReembedMemoryBucketWithOptions("memory:user:u:default", embed, &types.ReembedOptions{
			Context:   ctx,
			BatchSize: 1,
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		rec, err := s.GetMemory("m0")
		if err != nil {
			t.Fatal(err)
		}
		if len(rec.Vector) != 2 {
			t.Fatalf("memory vector modified despite cancellation: dim %d", len(rec.Vector))
		}
	})
}

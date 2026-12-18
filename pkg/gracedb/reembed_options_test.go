package gracedb

import (
	"context"
	"errors"
	"testing"

	"github.com/dshmyz/gracedb/pkg/types"
)

func TestDB_ReembedAllWithOptions_ScopesAndProgress(t *testing.T) {
	db := testDB(t, WithEmbedder(newMockEmbedder(4)))
	if _, err := db.CreateCollection("docs"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertText("docs", "d1", "hello", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveMemory(types.MemorySaveRequest{
		UserID: "u", Namespace: "n", Content: "cats",
	}); err != nil {
		t.Fatal(err)
	}
	buckets, err := db.EnumMemoryBuckets()
	if err != nil {
		t.Fatal(err)
	}
	if len(buckets) == 0 {
		t.Fatal("expected at least one memory bucket")
	}

	var progress []types.ReembedProgress
	res, err := db.ReembedAllWithOptions(&types.ReembedOptions{
		BatchSize: 1,
		OnProgress: func(p types.ReembedProgress) {
			progress = append(progress, p)
		},
	})
	if err != nil {
		t.Fatalf("reembed all: %v", err)
	}
	if res.Migrated != 2 || res.Dimension != 4 {
		t.Fatalf("unexpected result: %+v", res)
	}
	seen := map[string]bool{}
	for _, p := range progress {
		seen[p.Scope] = true
		if p.Total == 0 || p.Done != p.Total {
			t.Fatalf("unexpected progress entry: %+v", p)
		}
	}
	if !seen["collection:docs"] {
		t.Fatalf("missing collection scope in progress: %+v", progress)
	}
	if !seen[buckets[0]] {
		t.Fatalf("missing bucket scope %q in progress: %+v", buckets[0], progress)
	}
}

func TestDB_ReembedWithOptions_CanceledContext(t *testing.T) {
	db := testDB(t, WithEmbedder(newMockEmbedder(4)))
	if _, err := db.CreateCollection("docs"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertText("docs", "d1", "hello", nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	opts := &types.ReembedOptions{Context: ctx}

	if _, err := db.ReembedCollectionWithOptions("docs", opts); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from ReembedCollectionWithOptions, got %v", err)
	}
	if _, err := db.ReembedMemoryBucketWithOptions("memory:user:u:default", opts); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from ReembedMemoryBucketWithOptions, got %v", err)
	}
	if _, err := db.ReembedAllWithOptions(opts); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from ReembedAllWithOptions, got %v", err)
	}
}

func TestDB_ReembedWithOptions_RequiresEmbedder(t *testing.T) {
	db := testDB(t)
	if _, err := db.ReembedCollectionWithOptions("docs", nil); !errors.Is(err, types.ErrEmbedderNotConfigured) {
		t.Fatalf("expected ErrEmbedderNotConfigured, got %v", err)
	}
	if _, err := db.ReembedMemoryBucketWithOptions("memory:user:u:default", nil); !errors.Is(err, types.ErrEmbedderNotConfigured) {
		t.Fatalf("expected ErrEmbedderNotConfigured, got %v", err)
	}
	if _, err := db.ReembedAllWithOptions(nil); !errors.Is(err, types.ErrEmbedderNotConfigured) {
		t.Fatalf("expected ErrEmbedderNotConfigured, got %v", err)
	}
}

package store

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/dshmyz/gracedb/pkg/index"
)

func TestIndexManager_EnsureSingleFlight(t *testing.T) {
	var loads atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once

	m := newIndexManager(func(ctx context.Context, key indexKey) (index.Index, error) {
		loads.Add(1)
		once.Do(func() { close(started) })
		<-release
		idx := index.NewFlat()
		idx.Insert([]float32{1, 0}, "a")
		return idx, nil
	})
	key := collectionIndexKey("c")

	errs := make(chan error, 5)
	for i := 0; i < cap(errs); i++ {
		go func() {
			errs <- m.Ensure(context.Background(), key)
		}()
	}
	<-started
	close(release)
	for i := 0; i < cap(errs); i++ {
		if err := <-errs; err != nil {
			t.Fatalf("ensure: %v", err)
		}
	}
	if got := loads.Load(); got != 1 {
		t.Fatalf("expected one build under concurrent Ensure, got %d", got)
	}
	if !m.Usable(key) {
		t.Fatal("expected ready usable index")
	}
}

func TestIndexManager_RetriesWhenMutationOccursDuringBuild(t *testing.T) {
	var loads atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})

	m := newIndexManager(func(ctx context.Context, key indexKey) (index.Index, error) {
		n := loads.Add(1)
		idx := index.NewFlat()
		idx.Insert([]float32{1, 0}, "old")
		if n == 1 {
			close(started)
			<-release
			return idx, nil
		}
		idx.Insert([]float32{0, 1}, "new")
		return idx, nil
	})
	key := collectionIndexKey("c")

	errCh := make(chan error, 1)
	go func() { errCh <- m.Ensure(context.Background(), key) }()
	<-started

	// Simulate a committed write arriving while the initial build is in flight.
	m.Upsert(key, "new", []float32{0, 1})
	close(release)

	if err := <-errCh; err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if got := loads.Load(); got != 2 {
		t.Fatalf("expected stale build to be retried once, got %d builds", got)
	}
	idx := m.Ready(key)
	if idx == nil || idx.Len() != 2 {
		t.Fatalf("expected complete rebuilt index with 2 vectors, got %v", idx)
	}
}

func TestIndexManager_InvalidateClearsAndDeleteDiscardsInFlight(t *testing.T) {
	var loads atomic.Int32
	m := newIndexManager(func(ctx context.Context, key indexKey) (index.Index, error) {
		loads.Add(1)
		idx := index.NewFlat()
		idx.Insert([]float32{1, 0}, "a")
		return idx, nil
	})
	key := collectionIndexKey("c")

	if err := m.Ensure(context.Background(), key); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if !m.Usable(key) {
		t.Fatal("expected usable index after Ensure")
	}
	m.Invalidate(key)
	if m.Ready(key) != nil || m.Usable(key) {
		t.Fatal("expected Invalidate to drop the resident index")
	}
	if err := m.Ensure(context.Background(), key); err != nil {
		t.Fatalf("ensure after invalidate: %v", err)
	}
	if got := loads.Load(); got != 2 {
		t.Fatalf("expected rebuild after Invalidate, got %d builds", got)
	}

	started := make(chan struct{})
	release := make(chan struct{})
	m2 := newIndexManager(func(ctx context.Context, key indexKey) (index.Index, error) {
		close(started)
		<-release
		idx := index.NewFlat()
		idx.Insert([]float32{1, 0}, "a")
		return idx, nil
	})
	errCh := make(chan error, 1)
	go func() { errCh <- m2.Ensure(context.Background(), key) }()
	<-started
	m2.Delete(key)
	close(release)
	if err := <-errCh; err != nil {
		t.Fatalf("ensure after delete: %v", err)
	}
	if m2.Ready(key) != nil {
		t.Fatal("deleted key must not publish an in-flight build result")
	}
}

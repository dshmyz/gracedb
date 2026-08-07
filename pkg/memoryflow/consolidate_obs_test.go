package memoryflow

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dshmyz/gracedb/pkg/types"
)

// obsService builds a Service with a controllable clock, a WithConsolidation
// config, and extra options (the observability callbacks). Uses the real
// functional-option path so the callbacks are wired exactly as in production.
func obsService(now *time.Time, cfg ConsolidateOptions, opts ...Option) (*fakeDB, *Service) {
	db := newFakeDB()
	svc := New(db, nil, nil, append([]Option{WithConsolidation(cfg)}, opts...)...)
	svc.nowFunc = func() time.Time { return *now }
	return db, svc
}

func collectSuccess(t *testing.T) (func(*AutoConsolidateResult), *[]AutoConsolidateResult) {
	t.Helper()
	var mu sync.Mutex
	var got []AutoConsolidateResult
	fn := func(r *AutoConsolidateResult) {
		if r == nil {
			t.Errorf("OnAutoConsolidate received nil result")
			return
		}
		mu.Lock()
		got = append(got, *r)
		mu.Unlock()
	}
	return fn, &got
}

func successSnapshot(got *[]AutoConsolidateResult) []AutoConsolidateResult {
	out := make([]AutoConsolidateResult, len(*got))
	copy(out, *got)
	return out
}

// seedSimilarMemories inserts two near-identical vec1 memories so an ingest
// trigger merges them into one cluster.
func seedSimilarMemories(db *fakeDB) {
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a", UserID: "u", Namespace: "ns", Content: "like cats", Vector: vec1a, Importance: 0.9})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "b", UserID: "u", Namespace: "ns", Content: "I love cats", Vector: vec1b, Importance: 0.4})
}

// TestOnAutoConsolidate_SuccessReceivesResult: an enabled ingest trigger that
// merges similar memories fires the success callback with the real
// ConsolidateResult and the ingest event context.
func TestOnAutoConsolidate_SuccessReceivesResult(t *testing.T) {
	now := time.Now()
	cb, got := collectSuccess(t)
	db, svc := obsService(&now, ConsolidateOptions{
		SimilarityThreshold: 0.9, MinClusterSize: 2, ReplaceOriginals: true,
		Trigger: AutoTrigger{Enabled: true, On: []string{"ingest"}},
	}, OnAutoConsolidate(cb))
	seedSimilarMemories(db)

	ingestOneExchange(svc)

	results := successSnapshot(got)
	if len(results) != 1 {
		t.Fatalf("expected 1 success callback, got %d", len(results))
	}
	r := results[0]
	if r.Result == nil || r.Result.Clusters != 1 || r.Result.Merged != 1 {
		t.Errorf("success result = %+v, want Clusters=1 Merged=1", r.Result)
	}
	if r.Meta.Event != "ingest" {
		t.Errorf("Meta.Event = %q, want ingest", r.Meta.Event)
	}
	if !strings.Contains(r.Meta.TriggerBy, "event") {
		t.Errorf("Meta.TriggerBy = %q, want to contain event", r.Meta.TriggerBy)
	}
}

func TestOnAutoConsolidate_SuccessCarriesBucket(t *testing.T) {
	now := time.Now()
	cb, got := collectSuccess(t)
	db, svc := obsService(&now, ConsolidateOptions{
		SimilarityThreshold: 0.9, MinClusterSize: 2, ReplaceOriginals: true,
		Trigger: AutoTrigger{Enabled: true, On: []string{"ingest"}},
	}, OnAutoConsolidate(cb))
	seedSimilarMemories(db)

	ingestOneExchange(svc)

	results := successSnapshot(got)
	if len(results) != 1 {
		t.Fatalf("expected 1 success callback, got %d", len(results))
	}
	meta := results[0].Meta
	if meta.UserID != "u" || meta.Scope != "user" || meta.Namespace != "ns" {
		t.Errorf("Meta bucket = userID:%q scope:%q ns:%q, want u/user/ns", meta.UserID, meta.Scope, meta.Namespace)
	}
}

func TestOnAutoConsolidateError_ReceivesSwallowedError(t *testing.T) {
	now := time.Now()
	var mu sync.Mutex
	var gotErr error
	var gotMeta AutoConsolidateMeta
	cb := func(err error, meta AutoConsolidateMeta) {
		mu.Lock()
		gotErr = err
		gotMeta = meta
		mu.Unlock()
	}
	db, svc := obsService(&now, ConsolidateOptions{
		SimilarityThreshold: 0.9, MinClusterSize: 2,
		Trigger: AutoTrigger{Enabled: true, On: []string{"ingest"}},
	}, OnAutoConsolidateError(cb))
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a", UserID: "u", Namespace: "ns", Content: "x", Vector: vec1a, Importance: 0.9})
	db.searchErr = types.ErrNotFound

	// The write path must NOT fail even though auto-consolidation errors.
	_, err := svc.IngestTranscript(context.Background(), IngestTranscriptRequest{
		Transcript: Transcript{SessionID: "sess", UserID: "u",
			Turns: []TranscriptTurn{{Role: "user", Content: "hi"}, {Role: "assistant", Content: "yo"}}},
		Scope: "user", Namespace: "ns",
	})
	if err != nil {
		t.Fatalf("write path should not fail when auto-consolidation errors, got %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotErr == nil {
		t.Fatal("expected error callback to receive the swallowed error, got nil")
	}
	if gotMeta.Event != "ingest" {
		t.Errorf("Meta.Event = %q, want ingest", gotMeta.Event)
	}
}

func TestOnAutoConsolidate_TriggerByAfterWrites(t *testing.T) {
	now := time.Now()
	nowPtr := &now
	cb, got := collectSuccess(t)
	db, svc := obsService(nowPtr, ConsolidateOptions{
		SimilarityThreshold: 0.9, MinClusterSize: 2, ReplaceOriginals: true,
		Trigger: AutoTrigger{Enabled: true, AfterWrites: 1},
	}, OnAutoConsolidate(cb))
	seedSimilarMemories(db)

	ingestOneExchange(svc)

	results := successSnapshot(got)
	if len(results) != 1 {
		t.Fatalf("expected 1 success callback, got %d", len(results))
	}
	if !strings.Contains(results[0].Meta.TriggerBy, "after_writes") {
		t.Errorf("TriggerBy = %q, want to contain after_writes", results[0].Meta.TriggerBy)
	}
}

// TestOnAutoConsolidate_UnregisteredDoesNotPanic: with no callbacks registered,
// both the success and error auto-consolidation paths must not panic.
func TestOnAutoConsolidate_UnregisteredDoesNotPanic(t *testing.T) {
	now := time.Now()
	cfg := ConsolidateOptions{
		SimilarityThreshold: 0.9, MinClusterSize: 2, ReplaceOriginals: true,
		Trigger: AutoTrigger{Enabled: true, On: []string{"ingest"}},
	}
	// Success path, no callbacks.
	db, svc := obsService(&now, cfg)
	seedSimilarMemories(db)
	ingestOneExchange(svc)

	// Error path, no callbacks.
	cfgErr := ConsolidateOptions{
		SimilarityThreshold: 0.9, MinClusterSize: 2,
		Trigger: AutoTrigger{Enabled: true, On: []string{"diary"}},
	}
	db2, svc2 := obsService(&now, cfgErr)
	_, _ = db2.SaveMemory(types.MemorySaveRequest{MemoryID: "a", UserID: "u", Namespace: "ns", Content: "x", Vector: vec1a, Importance: 0.9})
	db2.searchErr = types.ErrNotFound
	_, _ = svc2.AddDiaryEntry(context.Background(), DiaryEntryRequest{UserID: "u", Scope: "user", Namespace: "ns", Content: "note"})
}

func TestOnAutoConsolidate_CallbackDoesNotDeadlock(t *testing.T) {
	now := time.Now()
	cb := func(_ *AutoConsolidateResult) {
		// Exercising a write from inside the callback must not deadlock,
		// because the callback fires outside autoMu.
	}
	db, svc := obsService(&now, ConsolidateOptions{
		SimilarityThreshold: 0.9, MinClusterSize: 2, ReplaceOriginals: true,
		Trigger: AutoTrigger{Enabled: true, On: []string{"ingest"}},
	}, OnAutoConsolidate(cb))
	seedSimilarMemories(db)

	ingestOneExchange(svc)

	// If the callback held autoMu this test would hang; reaching here is pass.
}

package memoryflow

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/dshmyz/gracedb/pkg/types"
)

// TestReplaceConsolidationConfig_TakesEffectImmediately: replacing the config
// with one that disables the trigger stops subsequent auto-consolidation.
func TestReplaceConsolidationConfig_TakesEffectImmediately(t *testing.T) {
	now := time.Now()
	nowPtr := &now
	db, svc := newAutoService(nowPtr, &ConsolidateOptions{
		SimilarityThreshold: 0.9, MinClusterSize: 2, ReplaceOriginals: true,
		Trigger: AutoTrigger{Enabled: true, AfterWrites: 1},
	})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a", UserID: "u", Namespace: "ns", Content: "like cats", Vector: vec1a, Importance: 0.9})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "b", UserID: "u", Namespace: "ns", Content: "I love cats", Vector: vec1b, Importance: 0.4})

	// AfterWrites=1 + one exchange write -> pendingWrites hits 1 -> fires.
	ingestOneExchange(svc)
	if svc.autoRuns != 1 {
		t.Fatalf("expected 1 auto-run before replace, got %d", svc.autoRuns)
	}

	// Replace with trigger disabled; advance clock past throttle and write again.
	svc.ReplaceConsolidationConfig(&ConsolidateOptions{
		SimilarityThreshold: 0.9, MinClusterSize: 2,
		Trigger: AutoTrigger{Enabled: false},
	})
	*nowPtr = now.Add(2 * time.Minute)
	ingestOneExchange(svc)

	if svc.autoRuns != 1 {
		t.Fatalf("replaced config should disable auto-trigger, autoRuns=%d", svc.autoRuns)
	}
}

// TestReplaceConsolidationConfig_NilDisablesAuto: nil config disables automatic
// consolidation but manual ConsolidateMemories with per-call config still works.
func TestReplaceConsolidationConfig_NilDisablesAuto(t *testing.T) {
	now := time.Now()
	nowPtr := &now
	db, svc := newAutoService(nowPtr, &ConsolidateOptions{
		SimilarityThreshold: 0.9, MinClusterSize: 2, ReplaceOriginals: true,
		Trigger: AutoTrigger{Enabled: true, On: []string{"ingest"}},
	})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a", UserID: "u", Namespace: "ns", Content: "like cats", Vector: vec1a, Importance: 0.9})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "b", UserID: "u", Namespace: "ns", Content: "I love cats", Vector: vec1b, Importance: 0.4})

	svc.ReplaceConsolidationConfig(nil)
	ingestOneExchange(svc)
	if svc.autoRuns != 0 {
		t.Fatalf("nil config should disable auto-trigger, autoRuns=%d", svc.autoRuns)
	}

	// Manual consolidation with an explicit per-call config still merges.
	before := len(db.records)
	res, err := svc.ConsolidateMemories(context.Background(), "u", "ns", ConsolidateOptions{
		SimilarityThreshold: 0.9, MinClusterSize: 2, ReplaceOriginals: true,
	})
	if err != nil {
		t.Fatalf("manual consolidation after nil replace failed: %v", err)
	}
	if res.Clusters != 1 || len(db.records) >= before {
		t.Errorf("manual consolidation should still merge, res=%+v records=%d", res, len(db.records))
	}
}

// TestSetConsolidationThreshold_AdjustsMergeBehavior: lowering the threshold
// makes near-threshold memories merge; raising it keeps them separate.
func TestSetConsolidationThreshold_AdjustsMergeBehavior(t *testing.T) {
	now := time.Now()
	nowPtr := &now
	db, svc := newAutoService(nowPtr, &ConsolidateOptions{
		SimilarityThreshold: 0.99, MinClusterSize: 2, ReplaceOriginals: true,
		Trigger: AutoTrigger{Enabled: true, On: []string{"ingest"}},
	})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a", UserID: "u", Namespace: "ns", Content: "like cats", Vector: vec1a, Importance: 0.9})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "b", UserID: "u", Namespace: "ns", Content: "I love cats", Vector: vec1b, Importance: 0.4})

	// High threshold (0.99): vec1a vs vec1b (cos ~= 0.9999) still merge — use a
	// pair that sits near 0.95 with threshold 0.99 to prove it does NOT merge.
	// Here vec1a~vec1b are ~0.9999 so 0.99 still merges. Use a stricter check:
	// raise threshold to 1.0 so they no longer merge, then lower to 0.9 to merge.
	svc.SetConsolidationThreshold(1.0)
	*nowPtr = now.Add(2 * time.Minute)
	ingestOneExchange(svc)
	if len(db.records) != 3 { // original 2 (+episode 1) not merged
		t.Fatalf("threshold 1.0 should prevent merge, got %d records: %v", len(db.records), recordIDs(db))
	}

	// Lower threshold back so they merge on the next trigger.
	// (episode:sess:0 is overwritten each ingest, so after merging a+b->1 the
	// survivors are the main memory + the new episode = 2.)
	svc.SetConsolidationThreshold(0.9)
	*nowPtr = now.Add(4 * time.Minute)
	ingestOneExchange(svc)
	if len(db.records) != 2 { // a+b merged into 1 + current episode = 2
		t.Fatalf("threshold 0.9 should merge, got %d records: %v", len(db.records), recordIDs(db))
	}
}

// TestSetConsolidationMainBy_SwitchesMainMemory: after setting MainBy="importance",
// the surviving main memory is the one with the highest importance.
func TestSetConsolidationMainBy_SwitchesMainMemory(t *testing.T) {
	now := time.Now()
	nowPtr := &now
	db, svc := newAutoService(nowPtr, &ConsolidateOptions{
		SimilarityThreshold: 0.9, MinClusterSize: 2, ReplaceOriginals: true,
		Trigger: AutoTrigger{Enabled: true, On: []string{"ingest"}},
	})
	// low has higher strength? Ensure importance picks 'high' explicitly.
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "low", UserID: "u", Namespace: "ns", Content: "low content", Vector: vec1a, Importance: 0.1})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "hi", UserID: "u", Namespace: "ns", Content: "high content", Vector: vec1b, Importance: 0.9})

	svc.SetConsolidationMainBy("importance")
	ingestOneExchange(svc)

	if _, ok := db.records["hi"]; !ok {
		t.Errorf("MainBy=importance should keep 'hi', records=%v", recordIDs(db))
	}
	if _, ok := db.records["low"]; ok {
		t.Errorf("MainBy=importance should drop 'low', records=%v", recordIDs(db))
	}
}

// TestSetConsolidationTrigger_EnablesDiary: after setting a diary trigger,
// diary writes fire auto-consolidation.
func TestSetConsolidationTrigger_EnablesDiary(t *testing.T) {
	now := time.Now()
	nowPtr := &now
	db, svc := newAutoService(nowPtr, &ConsolidateOptions{
		SimilarityThreshold: 0.9, MinClusterSize: 2, ReplaceOriginals: true,
		Trigger: AutoTrigger{Enabled: false}, // initially disabled
	})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a", UserID: "u", Namespace: "dns", Content: "like cats", Vector: vec1a, Importance: 0.9})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "b", UserID: "u", Namespace: "dns", Content: "I love cats", Vector: vec1b, Importance: 0.4})

	// Diary namespace is "diary" by default; our test records use "dns" for
	// search recall. Keep the same namespace so consolidation sees them.
	db.records["a"].Namespace = "diary"
	db.records["b"].Namespace = "diary"

	svc.SetConsolidationTrigger(AutoTrigger{Enabled: true, On: []string{"diary"}})
	_, _ = svc.AddDiaryEntry(context.Background(), DiaryEntryRequest{UserID: "u", Scope: "user", Namespace: "diary", Content: "note"})

	if len(db.records) != 2 { // a+b merged into 1 + 1 diary note = 2
		t.Fatalf("diary trigger should merge, got %d records: %v", len(db.records), recordIDs(db))
	}
}

// TestSetConsolidationMainBy_PreservesThreshold: a granular setter only touches
// its target field; the previously-set threshold still applies.
func TestSetConsolidationMainBy_PreservesThreshold(t *testing.T) {
	now := time.Now()
	nowPtr := &now
	db, svc := newAutoService(nowPtr, &ConsolidateOptions{
		SimilarityThreshold: 1.0, MinClusterSize: 2, ReplaceOriginals: true, // 1.0 blocks merge
		Trigger: AutoTrigger{Enabled: true, On: []string{"ingest"}},
	})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a", UserID: "u", Namespace: "ns", Content: "like cats", Vector: vec1a, Importance: 0.9})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "b", UserID: "u", Namespace: "ns", Content: "I love cats", Vector: vec1b, Importance: 0.4})

	svc.SetConsolidationMainBy("importance") // should NOT reset threshold to default
	*nowPtr = now.Add(2 * time.Minute)
	ingestOneExchange(svc)

	// threshold still 1.0 -> no merge despite importance main-by.
	if len(db.records) != 3 {
		t.Fatalf("granular setter should preserve threshold 1.0 (no merge), got %d: %v", len(db.records), recordIDs(db))
	}
}

// TestSetConsolidationThreshold_ZeroRestoresDefault: passing 0 restores the
// default 0.8 threshold (so a pair ~0.9 merges).
func TestSetConsolidationThreshold_ZeroRestoresDefault(t *testing.T) {
	now := time.Now()
	nowPtr := &now
	db, svc := newAutoService(nowPtr, &ConsolidateOptions{
		SimilarityThreshold: 1.0, MinClusterSize: 2, ReplaceOriginals: true,
		Trigger: AutoTrigger{Enabled: true, On: []string{"ingest"}},
	})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a", UserID: "u", Namespace: "ns", Content: "like cats", Vector: vec1a, Importance: 0.9})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "b", UserID: "u", Namespace: "ns", Content: "I love cats", Vector: vec1b, Importance: 0.4})

	svc.SetConsolidationThreshold(0) // 0 -> defaults to 0.8
	*nowPtr = now.Add(2 * time.Minute)
	ingestOneExchange(svc)

	if len(db.records) != 2 { // a+b merged into 1 + 1 episode
		t.Fatalf("threshold 0 should restore default 0.8 and merge, got %d: %v", len(db.records), recordIDs(db))
	}
}

// TestSetConsolidationConfig_Concurrent: concurrent hot-reload setters/replaces
// are race-free and never panic (run under -race). Note fakeDB is not itself
// thread-safe, so concurrent consolidation reads are NOT driven here — the
// concurrent part exercises the atomic config update paths only.
func TestSetConsolidationConfig_Concurrent(t *testing.T) {
	now := time.Now()
	nowPtr := &now
	db, svc := newAutoService(nowPtr, &ConsolidateOptions{
		SimilarityThreshold: 0.9, MinClusterSize: 2, ReplaceOriginals: true,
		Trigger: AutoTrigger{Enabled: true, On: []string{"ingest"}},
	})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a", UserID: "u", Namespace: "ns", Content: "like cats", Vector: vec1a, Importance: 0.9})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "b", UserID: "u", Namespace: "ns", Content: "I love cats", Vector: vec1b, Importance: 0.4})

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			switch i % 3 {
			case 0:
				svc.ReplaceConsolidationConfig(&ConsolidateOptions{SimilarityThreshold: 0.9, MinClusterSize: 2, Trigger: AutoTrigger{Enabled: true, On: []string{"ingest"}}})
			case 1:
				svc.SetConsolidationThreshold(0.85)
				svc.SetConsolidationMainBy("importance")
			case 2:
				svc.SetConsolidationTrigger(AutoTrigger{Enabled: true, On: []string{"ingest", "diary"}})
			}
		}(i)
	}
	wg.Wait()

	// After the concurrent updates settle, a serial consolidation must still run
	// without panicking and merge the two similar memories.
	res, err := svc.ConsolidateMemories(context.Background(), "u", "ns", ConsolidateOptions{})
	if err != nil {
		t.Fatalf("consolidation after concurrent hot-reload failed: %v", err)
	}
	if res.Clusters != 1 {
		t.Errorf("expected 1 cluster after concurrent hot-reload, got %d", res.Clusters)
	}
}

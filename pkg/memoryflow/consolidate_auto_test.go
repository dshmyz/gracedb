package memoryflow

import (
	"context"
	"testing"
	"time"

	"github.com/dshmyz/gracedb/pkg/types"
)

// newAutoService builds a Service using the existing fakeDB, with a controllable
// clock and the given consolidation config (or nil for none).
func newAutoService(now *time.Time, cfg *ConsolidateOptions) (*fakeDB, *Service) {
	db := newFakeDB()
	svc := New(db, nil, nil)
	svc.nowFunc = func() time.Time { return *now }
	if cfg != nil {
		svc.consol.Store(cfg) // simulate WithConsolidation
	}
	return db, svc
}

// TestAutoTrigger_DisabledNeverFires: with Trigger.Enabled == false (zero
// value), automatic consolidation never runs even on an enabled event.
func TestAutoTrigger_DisabledNeverFires(t *testing.T) {
	now := time.Now()
	db, svc := newAutoService(&now, &ConsolidateOptions{
		SimilarityThreshold: 0.9, MinClusterSize: 2,
		Trigger: AutoTrigger{On: []string{"ingest", "diary"}, AfterWrites: 100},
	})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a", UserID: "u", Namespace: "ns", Content: "like cats", Vector: vec1a, Importance: 0.8})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "b", UserID: "u", Namespace: "ns", Content: "I love cats", Vector: vec1b})

	// Ingest + diary both fire the "ingest"/"diary" events, but Enabled=false.
	ingestOneExchange(svc)
	_, _ = svc.AddDiaryEntry(context.Background(), DiaryEntryRequest{UserID: "u", Scope: "user", Namespace: "ns", Content: "note"})

	// Nothing consolidated: original 2 + ingest episode(1) + diary(1) = 4.
	if got := len(db.records); got != 4 {
		t.Fatalf("disabled trigger should not consolidate, got %d records: %v", got, recordIDs(db))
	}
}

func TestAutoTrigger_AfterWrites(t *testing.T) {
	now := time.Now()
	nowPtr := &now
	db, svc := newAutoService(nowPtr, &ConsolidateOptions{
		SimilarityThreshold: 0.9, MinClusterSize: 2,
		ReplaceOriginals: true,
		Trigger:          AutoTrigger{Enabled: true, AfterWrites: 2},
	})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a", UserID: "u", Namespace: "ns", Content: "like cats", Vector: vec1a, Importance: 0.8})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "b", UserID: "u", Namespace: "ns", Content: "I love cats", Vector: vec1b})

	// First ingest writes 1 -> pendingWrites=1, below 2 -> no fire.
	ingestOneExchange(svc)
	if got := len(db.records); got != 3 {
		t.Fatalf("AfterWrites=2 should not fire after 1 write, got %d records", got)
	}

	// Advance past throttle and ingest again -> pendingWrites=2 -> fire: a+b
	// merge (hard) into 1, plus the new episode -> 2 survivors.
	*nowPtr = now.Add(time.Hour)
	ingestOneExchange(svc)
	if got := len(db.records); got != 2 {
		t.Fatalf("AfterWrites=2 should fire after 2 writes, got %d records: %v", got, recordIDs(db))
	}
}

func TestAutoTrigger_OnIngestFiresMergesSimilarMemories(t *testing.T) {
	now := time.Now()
	db, svc := newAutoService(&now, &ConsolidateOptions{
		SimilarityThreshold: 0.9, MinClusterSize: 2,
		ReplaceOriginals: true,
		Trigger:          AutoTrigger{Enabled: true, On: []string{"ingest"}},
	})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a", UserID: "u", Namespace: "ns", Content: "like cats", Vector: vec1a, Importance: 0.8})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "b", UserID: "u", Namespace: "ns", Content: "I love cats", Vector: vec1b})

	ingestOneExchange(svc)

	// a+b merge (hard) into 1, plus 1 new episode = 2 survivors; main 'a' kept.
	if len(db.records) != 2 {
		t.Fatalf("ingest trigger should consolidate similar memories, got %d records: %v", len(db.records), recordIDs(db))
	}
	if _, ok := db.records["a"]; !ok {
		t.Errorf("main memory 'a' should survive, got %v", recordIDs(db))
	}
}

func TestAutoTrigger_ThrottlePreventsRapidRepetition(t *testing.T) {
	now := time.Now()
	nowPtr := &now
	db, svc := newAutoService(nowPtr, &ConsolidateOptions{
		SimilarityThreshold: 0.9, MinClusterSize: 2,
		ReplaceOriginals: true,
		Trigger:          AutoTrigger{Enabled: true, On: []string{"ingest", "diary"}},
	})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "a", UserID: "u", Namespace: "ns", Content: "one", Vector: vec1a, Importance: 0.8})
	_, _ = db.SaveMemory(types.MemorySaveRequest{MemoryID: "b", UserID: "u", Namespace: "ns", Content: "two", Vector: vec1b})

	// First ingest (t=0) fires consolidation.
	ingestOneExchange(svc)
	if svc.autoRuns != 1 {
		t.Fatalf("first ingest should run consolidation, autoRuns=%d", svc.autoRuns)
	}

	// A diary event at the same clock is throttled: no second run.
	_, _ = svc.AddDiaryEntry(context.Background(), DiaryEntryRequest{UserID: "u", Scope: "user", Namespace: "ns", Content: "note"})
	if svc.autoRuns != 1 {
		t.Fatalf("rapid second event should be throttled, autoRuns=%d", svc.autoRuns)
	}

	// After the throttle window passes, a diary event runs again.
	*nowPtr = now.Add(2 * time.Minute)
	_, _ = svc.AddDiaryEntry(context.Background(), DiaryEntryRequest{UserID: "u", Scope: "user", Namespace: "ns", Content: "note2"})
	if svc.autoRuns != 2 {
		t.Fatalf("event after throttle should run again, autoRuns=%d", svc.autoRuns)
	}
}

func TestAutoTrigger_ConsolidationErrorIsSwallowed(t *testing.T) {
	now := time.Now()
	db, svc := newAutoService(&now, &ConsolidateOptions{
		SimilarityThreshold: 0.9, MinClusterSize: 2,
		Trigger: AutoTrigger{Enabled: true, On: []string{"ingest"}},
	})
	db.searchErr = types.ErrNotFound

	_, err := svc.IngestTranscript(context.Background(), IngestTranscriptRequest{
		Transcript: Transcript{
			SessionID: "sess", UserID: "u",
			Turns: []TranscriptTurn{{Role: "user", Content: "hi"}, {Role: "assistant", Content: "yo"}},
		},
		Scope: "user", Namespace: "ns",
	})
	if err != nil {
		t.Fatalf("ingest should not fail when auto-consolidation fails, got %v", err)
	}
}

func ingestOneExchange(svc *Service) {
	_, _ = svc.IngestTranscript(context.Background(), IngestTranscriptRequest{
		Transcript: Transcript{
			SessionID: "sess", UserID: "u",
			Turns: []TranscriptTurn{{Role: "user", Content: "x"}, {Role: "assistant", Content: "y"}},
		},
		Scope: "user", Namespace: "ns",
	})
}

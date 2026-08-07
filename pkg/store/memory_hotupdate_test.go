package store

import (
	"testing"
	"time"

	"github.com/dshmyz/gracedb/pkg/types"
)

// TestSetMemoryStrengthConfig_HotUpdate verifies that SetMemoryStrengthConfig
// re-tunes the forgetting curve on a live store: the SAME memory scores at its
// default strength before the update, then far weaker after switching to an
// ultra-short half-life — all in one process, no reopen.
func TestSetMemoryStrengthConfig_HotUpdate(t *testing.T) {
	s := newTestStore(t)
	rec, err := s.SaveMemory(types.MemorySaveRequest{
		UserID: "u", Namespace: "ns", Content: "hot update memory", Importance: 0.8,
	})
	if err != nil {
		t.Fatal(err)
	}

	before := searchStrengthScore(t, s, rec.ID)
	if before <= 0 {
		t.Fatalf("expected strong default score, got %v", before)
	}

	// Hot-swap to a curve that decays almost instantly.
	s.SetMemoryStrengthConfig(&types.StrengthConfig{DecayHalfLife: time.Nanosecond})

	after := searchStrengthScore(t, s, rec.ID)
	if after >= before {
		t.Errorf("hot update should weaken the same memory, before=%v after=%v", before, after)
	}
}

// TestSetMemoryStrengthConfig_NilRestoresDefault verifies that passing nil
// reverts the store to the default curve.
func TestSetMemoryStrengthConfig_NilRestoresDefault(t *testing.T) {
	fast := newTestStoreCfg(t, func(c *types.Config) {
		c.StrengthConfig = &types.StrengthConfig{DecayHalfLife: time.Nanosecond}
	})
	rec, err := fast.SaveMemory(types.MemorySaveRequest{
		UserID: "u", Namespace: "ns", Content: "nil restore memory", Importance: 0.8,
	})
	if err != nil {
		t.Fatal(err)
	}

	// nil restores the 7-day default, so a just-saved memory is strong again.
	fast.SetMemoryStrengthConfig(nil)
	if got := searchStrengthScore(t, fast, rec.ID); got <= 0 {
		t.Fatalf("expected default strength after nil reset, got %v", got)
	}
}

// TestSetMemoryStrengthConfig_Concurrent verifies hot updates are safe under
// concurrent callers: a writer repeatedly swaps the curve while readers search,
// with no data race (run with -race).
func TestSetMemoryStrengthConfig_Concurrent(t *testing.T) {
	s := newTestStore(t)
	for i := 0; i < 3; i++ {
		if _, err := s.SaveMemory(types.MemorySaveRequest{
			UserID: "u", Namespace: "ns", Content: "race memory", Importance: 0.8,
		}); err != nil {
			t.Fatal(err)
		}
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			var cfg *types.StrengthConfig
			if i%2 == 0 {
				cfg = &types.StrengthConfig{DecayHalfLife: time.Nanosecond}
			}
			s.SetMemoryStrengthConfig(cfg)
		}
	}()

	for i := 0; i < 200; i++ {
		_, _ = s.SearchMemory(types.MemorySearchRequest{
			Query: "", UserID: "u", Namespace: "ns", TopK: 10,
		})
	}
	<-done
}


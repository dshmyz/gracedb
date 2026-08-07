package types

import (
	"math"
	"testing"
	"time"
)

// fixedNow returns a deterministic reference time so Strength computations are
// reproducible across runs.
func fixedNow() time.Time {
	return time.Unix(1_700_000_000, 0).UTC()
}

// TestStrength_BaseByImportance verifies the baseline strength grows with
// importance: a fully-important memory scores higher than a low-importance one
// when both are fresh and never accessed.
func TestStrength_BaseByImportance(t *testing.T) {
	now := fixedNow()

	high := MemoryRecord{Importance: 1.0, CreatedAt: now}
	low := MemoryRecord{Importance: 0.0, CreatedAt: now}

	if s := high.Strength(now); s != 1.0 {
		t.Errorf("full-importance fresh memory: want 1.0, got %v", s)
	}
	if s := low.Strength(now); s >= high.Strength(now) {
		t.Errorf("low-importance memory should be weaker than high-importance, low=%v high=%v",
			s, high.Strength(now))
	}
}

// TestStrength_DecaysWithIdle verifies Ebbinghaus forgetting: as the time since
// the last review grows, strength decays toward zero.
func TestStrength_DecaysWithIdle(t *testing.T) {
	now := fixedNow()
	m := MemoryRecord{Importance: 0.8, CreatedAt: now}

	fresh := m.Strength(now)
	weeksLater := m.Strength(now.Add(7 * 24 * time.Hour))
	monthsLater := m.Strength(now.Add(60 * 24 * time.Hour))

	// Importance 0.8, never accessed, no idle -> base = 0.4 + 0.6*0.8 = 0.88.
	if fresh != 0.88 {
		t.Errorf("fresh memory baseline (importance 0.8) want 0.88, got %v", fresh)
	}
	if weeksLater >= fresh {
		t.Errorf("strength should decay after a week, fresh=%v week=%v", fresh, weeksLater)
	}
	if monthsLater >= weeksLater {
		t.Errorf("strength should keep decaying after two months, week=%v month=%v", weeksLater, monthsLater)
	}
}

// TestStrength_ReviewStrengthens verifies that accessing/reviewing a memory
// (increasing AccessCount and refreshing LastAccessAt) lifts its strength above
// an identical memory that was never reviewed, given the same age.
func TestStrength_ReviewStrengthens(t *testing.T) {
	now := fixedNow()
	created := now.Add(-30 * 24 * time.Hour) // both created 30 days ago

	never := MemoryRecord{Importance: 0.5, CreatedAt: created}
	reviewed := MemoryRecord{
		Importance:   0.5,
		CreatedAt:    created,
		AccessCount:  5,
		LastAccessAt: &created,
	}

	// Same age; the reviewed one was touched more recently and more often.
	if s := reviewed.Strength(now); s <= never.Strength(now) {
		t.Errorf("reviewed memory should be stronger than never-reviewed one, "+
			"reviewed=%v never=%v", s, never.Strength(now))
	}
}

// TestStrength_ClampedToOne verifies Strength never exceeds 1.0 even with a
// very high access count on a fresh, fully-important memory.
func TestStrength_ClampedToOne(t *testing.T) {
	now := fixedNow()
	last := now.Add(-time.Hour)
	m := MemoryRecord{
		Importance:   1.0,
		CreatedAt:    now,
		AccessCount:  1000,
		LastAccessAt: &last,
	}
	if s := m.Strength(now); s > 1.0 {
		t.Errorf("strength must be clamped to 1.0, got %v", s)
	}
}

// TestStrengthWith_NilUsesDefault verifies StrengthWith with a nil config is
// identical to the plain Strength method (the default forgetting curve).
func TestStrengthWith_NilUsesDefault(t *testing.T) {
	now := fixedNow()
	m := MemoryRecord{Importance: 0.6, CreatedAt: now.Add(-7 * 24 * time.Hour)}
	if got := m.StrengthWith(now, nil); got != m.Strength(now) {
		t.Errorf("StrengthWith(nil) should equal Strength(), got %v vs %v", got, m.Strength(now))
	}
}

// TestStrengthWith_ConfigShortensHalfLife verifies a caller-supplied config with
// a shorter decay half-life makes an idle memory decay faster than the default.
func TestStrengthWith_ConfigShortensHalfLife(t *testing.T) {
	now := fixedNow()
	created := now.Add(-7 * 24 * time.Hour) // idle = one default half-life
	m := MemoryRecord{Importance: 0.8, CreatedAt: created}

	custom := &StrengthConfig{DecayHalfLife: 7 * 24 * time.Hour} // same as default
	same := m.StrengthWith(now, custom)
	def := m.Strength(now)
	if same != def {
		t.Errorf("config equal to default should match Strength(), got %v vs %v", same, def)
	}

	fast := &StrengthConfig{DecayHalfLife: 24 * time.Hour} // 7x faster forgetting
	if got := m.StrengthWith(now, fast); got >= def {
		t.Errorf("shorter half-life should decay faster, fast=%v default=%v", got, def)
	}
}

// TestStrength_RecordHalfLifeOverrides verifies a per-record DecayHalfLife takes
// precedence over both the default and an explicit config for that record's
// decay, so a single memory can forget faster than its bucket peers.
func TestStrength_RecordHalfLifeOverrides(t *testing.T) {
	now := fixedNow()
	created := now.Add(-7 * 24 * time.Hour)
	base := MemoryRecord{Importance: 0.8, CreatedAt: created}
	fast := MemoryRecord{Importance: 0.8, CreatedAt: created, DecayHalfLife: 24 * time.Hour}

	if got := fast.Strength(now); got >= base.Strength(now) {
		t.Errorf("record with shorter half-life should be weaker, fast=%v base=%v",
			got, base.Strength(now))
	}
	// Record-level override beats even an explicitly short config.
	if got := fast.StrengthWith(now, &StrengthConfig{DecayHalfLife: 48 * time.Hour}); got >= base.StrengthWith(now, nil) {
		t.Errorf("record DecayHalfLife should take precedence, got %v vs base %v",
			got, base.StrengthWith(now, nil))
	}
}

// TestStrengthWith_BaseMinRaisesZeroImportanceBaseline verifies a caller-supplied
// BaseMin lifts the strength floor of a zero-importance, unreviewed, fresh memory.
// Formula: base = BaseMin + (1-BaseMin)*importance; with importance=0 the strength
// equals BaseMin exactly.
func TestStrengthWith_BaseMinRaisesZeroImportanceBaseline(t *testing.T) {
	now := fixedNow()
	m := MemoryRecord{Importance: 0, CreatedAt: now}

	def := m.StrengthWith(now, nil)                    // BaseMin 0.4
	raised := m.StrengthWith(now, &StrengthConfig{BaseMin: 0.6})
	lowed := m.StrengthWith(now, &StrengthConfig{BaseMin: 0.2})

	if def != 0.4 {
		t.Errorf("default zero-importance baseline want 0.4, got %v", def)
	}
	if raised != 0.6 {
		t.Errorf("BaseMin 0.6 should set zero-importance strength to 0.6, got %v", raised)
	}
	if lowed != 0.2 {
		t.Errorf("BaseMin 0.2 should set zero-importance strength to 0.2, got %v", lowed)
	}
	if raised <= def || lowed >= def {
		t.Errorf("BaseMin should move baseline monotonically: def=%v raised=%v lowed=%v",
			def, raised, lowed)
	}
}

// TestStrengthWith_AccessSaturationControlsFamiliarityGrowth verifies a larger
// AccessSaturation (denominator K) makes familiarity grow more slowly, so the
// same number of reviews boosts strength less. With zero idle, only the
// familiarity term differs.
func TestStrengthWith_AccessSaturationControlsFamiliarityGrowth(t *testing.T) {
	now := fixedNow()
	m := MemoryRecord{Importance: 0.5, CreatedAt: now, AccessCount: 3, LastAccessAt: &now}

	// base = 0.4 + 0.6*0.5 = 0.7, no idle → decay 1. familiarity = 1 + 3/(3+K).
	// K=10: 1 + 3/13 = 1.2308 → 0.8615.  K=30: 1 + 3/33 = 1.0909 → 0.7636.
	// Both stay under 1.0 (no clamping) so the difference shows cleanly.
	eager := m.StrengthWith(now, &StrengthConfig{AccessSaturation: 10})
	slow := m.StrengthWith(now, &StrengthConfig{AccessSaturation: 30})

	if slow >= eager {
		t.Errorf("larger AccessSaturation must grow familiarity slower, eager=%v slow=%v",
			eager, slow)
	}
	if want := 0.7 * (1.0 + 3.0/13.0); eager != want {
		t.Errorf("AccessSaturation=10, AccessCount=3 want %v, got %v", want, eager)
	}
}

// TestStrengthWith_ConfFieldMergeVerifiesMixedDefaults verifies that a config with
// only some fields set falls back to defaults for the rest, and that a per-record
// DecayHalfLife combines with a config-specified BaseMin (each parameter applied
// independently, record decay winning for half-life).
func TestStrengthWith_ConfFieldMergeVerifiesMixedDefaults(t *testing.T) {
	now := fixedNow()

	// Config sets BaseMin only; DecayHalfLife zero -> must fall back to the
	// 7-day default, not become instant decay.
	created := now.Add(-7 * 24 * time.Hour) // idle = exactly one default half-life
	cfg := &StrengthConfig{BaseMin: 0.2}
	m := MemoryRecord{Importance: 0.5, CreatedAt: created}
	got := m.StrengthWith(now, cfg)

	// Predicted: base = 0.2 + 0.8*0.5 = 0.6; decay at one half-life = 0.5.
	if want := 0.6 * 0.5; math.Abs(got-want) > 1e-9 {
		t.Errorf("mixed config (BaseMin only) want %v, got %v", want, got)
	}

	// Now add a per-record DecayHalfLife (1h) on top of the config's BaseMin:
	// base still from config's BaseMin, but decay far stronger.
	fastRec := MemoryRecord{Importance: 0.5, CreatedAt: created.Add(-24 * time.Hour),
		DecayHalfLife: time.Hour}
	gotFast := fastRec.StrengthWith(now, cfg)
	if gotFast >= got {
		t.Errorf("record DecayHalfLife should combine with config BaseMin to decay faster, fast=%v slow=%v",
			gotFast, got)
	}
}

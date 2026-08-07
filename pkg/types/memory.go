package types

import (
	"context"
	"math"
	"time"
)

const (
	MemoryScopeGlobal  = "global"
	MemoryScopeUser    = "user"
	MemoryScopeSession = "session"
)

// MemoryRecord is a high-level memory object stored in a memory bucket.
type MemoryRecord struct {
	ID         string         `json:"id"`
	UserID     string         `json:"user_id,omitempty"`
	SessionID  string         `json:"session_id,omitempty"`
	Scope      string         `json:"scope,omitempty"`
	Namespace  string         `json:"namespace,omitempty"`
	Role       string         `json:"role,omitempty"`
	Content    string         `json:"content"`
	Vector     []float32      `json:"vector,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"`
	Importance float64        `json:"importance,omitempty"`
	TTLSeconds int            `json:"ttl_seconds,omitempty"`
	ExpiresAt  *time.Time     `json:"expires_at,omitempty"`
	CreatedAt  time.Time      `json:"created_at,omitempty"`
	UpdatedAt  time.Time      `json:"updated_at,omitempty"`
	// AccessCount counts how many times this memory has been accessed (reviewed).
	AccessCount uint64 `json:"access_count,omitzero"`
	// LastAccessAt is the most recent access time; nil means never accessed.
	LastAccessAt *time.Time `json:"last_access_at,omitempty"`
	// Archived marks a weak, long-idle memory that is hidden from default search.
	Archived bool `json:"archived,omitempty"`
	// DecayHalfLife, when > 0, overrides the strength curve's forgetting half-life
	// for this specific memory. Zero means use the default (or DB config).
	DecayHalfLife time.Duration `json:"decay_half_life,omitempty"`
}

// StrengthConfig tunes the memory strength (Ebbinghaus forgetting) curve.
// A nil *StrengthConfig means "use the defaults". Zero fields fall back to the
// default values, so callers only set the parameters they want to override.
type StrengthConfig struct {
	// BaseMin is the strength of a zero-importance, unreviewed, never-decayed
	// memory; must be in (0, 1).
	BaseMin float64
	// AccessSaturation is K in familiarity = 1 + N/(N+K); larger K means more
	// reviews to approach peak familiarity.
	AccessSaturation float64
	// DecayHalfLife is the time after which an unreviewed memory loses half its
	// remaining strength.
	DecayHalfLife time.Duration
}

var strengthDefault = StrengthConfig{
	BaseMin:          MemoryStrengthBaseMin,
	AccessSaturation: MemoryStrengthAccessSaturation,
	DecayHalfLife:    MemoryStrengthDecayHalfLife,
}

// MemStrengthDefault returns the default strength curve configuration.
func MemStrengthDefault() *StrengthConfig {
	c := strengthDefault
	return &c
}

// resolveStrengthConfig fills zero fields of cfg with defaults; a nil cfg yields
// the defaults outright. It does not consider any per-record override.
func resolveStrengthConfig(cfg *StrengthConfig) StrengthConfig {
	c := strengthDefault
	if cfg != nil {
		if cfg.BaseMin != 0 {
			c.BaseMin = cfg.BaseMin
		}
		if cfg.AccessSaturation != 0 {
			c.AccessSaturation = cfg.AccessSaturation
		}
		if cfg.DecayHalfLife != 0 {
			c.DecayHalfLife = cfg.DecayHalfLife
		}
	}
	return c
}

// MemoryStrength constants tuning the Strength curve. Exported so callers can
// document or override curve parameters, mirroring the Ebbinghaus forgetting
// curve: strength decays exponentially with time since last review, and each
// review lifts the memory's effective familiarity.
const (
	// MemoryStrengthBaseMin is the strength of a zero-importance, unreviewed,
	// never-decayed memory.
	MemoryStrengthBaseMin = 0.4
	// MemoryStrengthAccessSaturation is the denominator K in the familiarity
	// term AccessCount/(AccessCount+K); larger K means more reviews needed to
	// approach peak familiarity.
	MemoryStrengthAccessSaturation = 3.0
	// MemoryStrengthDecayHalfLife is the time after which an unreviewed memory
	// loses half its remaining strength.
	MemoryStrengthDecayHalfLife = 7 * 24 * time.Hour
)

// Strength computes this memory's current strength (in [0,1]) as of now,
// using the default strength curve.
// It blends initial importance with review reinforcement (AccessCount) and an
// exponential Ebbinghaus-style decay from the time since the last review
// (LastAccessAt, falling back to CreatedAt). now is caller-supplied so tests
// and callers can compute deterministically.
func (m *MemoryRecord) Strength(now time.Time) float64 {
	return m.StrengthWith(now, nil)
}

// StrengthWith is Strength parameterized by a StrengthConfig. A nil cfg uses the
// default curve; per-record DecayHalfLife on the memory itself takes precedence
// over the config's half-life when both are set.
func (m *MemoryRecord) StrengthWith(now time.Time, cfg *StrengthConfig) float64 {
	sc := resolveStrengthConfig(cfg)
	if m.DecayHalfLife > 0 {
		sc.DecayHalfLife = m.DecayHalfLife
	}

	imp := m.Importance
	if imp < 0 {
		imp = 0
	}
	if imp > 1 {
		imp = 1
	}
	base := sc.BaseMin + (1.0-sc.BaseMin)*imp // [BaseMin, 1.0]

	// Reference time: last review, or creation if never reviewed.
	last := m.CreatedAt
	if m.LastAccessAt != nil {
		last = *m.LastAccessAt
	}
	idle := now.Sub(last)
	if idle < 0 {
		idle = 0
	}

	// Familiarity grows with review count, saturating near AccessSaturation.
	fam := float64(m.AccessCount)
	familiarity := 1.0 + fam/(fam+sc.AccessSaturation)

	// Ebbinghaus decay: exp(-t/τ), τ normalized so decay half-life matches the
	// configured value (decay = 0.5 at t == half-life).
	decay := math.Exp(-float64(idle) / (float64(sc.DecayHalfLife) / math.Ln2))

	s := base * familiarity * decay
	if s > 1 {
		s = 1
	}
	return s
}

// MemorySaveRequest stores a memory in a memory bucket.
type MemorySaveRequest struct {
	MemoryID   string
	UserID     string
	SessionID  string
	Scope      string
	Namespace  string
	Role       string
	Content    string
	Vector     []float32
	Metadata   map[string]any
	Importance float64
	TTLSeconds int
}

// MemoryUpdateRequest updates a memory item.
type MemoryUpdateRequest struct {
	MemoryID   string
	Content    *string
	Vector     []float32
	Metadata   map[string]any
	Importance *float64
	TTLSeconds *int
}

// MemorySearchRequest searches memories in a resolved bucket.
type MemorySearchRequest struct {
	Query       string
	UserID      string
	SessionID   string
	Scope       string
	Namespace   string
	TopK        int
	QueryVector []float32
	// Ranking weights. When all four are zero, gracedb uses the default
	// semantic/lexical/importance/recency weights.
	SemanticWeight   float64
	LexicalWeight    float64
	ImportanceWeight float64
	RecencyWeight    float64
	// RecencyHalfLife controls how quickly recency score decays. Zero uses the
	// store default.
	RecencyHalfLife time.Duration
	// IncludeArchived includes archived (forgotten) memories in results.
	// Default false hides them.
	IncludeArchived bool
	// MetadataFilter, when non-nil, restricts results to memories whose Metadata
	// matches every key/value pair in the filter (AND semantics): a memory is kept
	// only if, for each filter key, its own Metadata holds an equal value. A nil
	// or empty filter applies no restriction (backward compatible).
	MetadataFilter map[string]any
	// Context carries a deadline/cancellation for memory search. If nil,
	// context.Background() is used.
	Context context.Context
}

// MemorySearchHit is one scored memory result.
type MemorySearchHit struct {
	Memory          MemoryRecord `json:"memory"`
	Score           float64      `json:"score"`
	FinalScore      float64      `json:"final_score"`
	SemanticScore   float64      `json:"semantic_score,omitempty"`
	LexicalScore    float64      `json:"lexical_score,omitempty"`
	StrengthScore   float64      `json:"strength_score,omitempty"`
	ImportanceScore float64      `json:"importance_score,omitempty"`
	RecencyScore    float64      `json:"recency_score,omitempty"`
}

// MemorySearchResponse contains retrieved memories.
type MemorySearchResponse struct {
	Query   string            `json:"query"`
	Results []MemorySearchHit `json:"results"`
}

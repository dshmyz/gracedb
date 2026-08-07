package memoryflow

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dshmyz/gracedb/pkg/store"
	"github.com/dshmyz/gracedb/pkg/types"
)

// DBInterface abstracts the gracedb DB for memoryflow.
type DBInterface interface {
	SaveMemory(req types.MemorySaveRequest) (*types.MemoryRecord, error)
	GetMemory(memoryID string) (*types.MemoryRecord, error)
	UpdateMemory(req types.MemoryUpdateRequest) (*types.MemoryRecord, error)
	DeleteMemory(memoryID string) error
	SearchMemory(req types.MemorySearchRequest) (*types.MemorySearchResponse, error)
	SaveKnowledge(collectionName, knowledgeID, title, content string, req types.KnowledgeSaveRequest) (*types.KnowledgeRecord, error)
	GetKnowledge(collectionName, knowledgeID string) (*types.KnowledgeRecord, error)
	SearchKnowledge(collectionName, query string, topK int) (*types.KnowledgeSearchResponse, error)
	DeleteKnowledge(collectionName, knowledgeID string) error
}

// MemoryArchiver, implemented by the gracedb DB facade, bridges the service to
// the store-level archive primitive so weak, idle memories can be reclaimed
// (soft-deleted via the Archived flag). The service uses a type assertion so a
// db that lacks this capability degrades gracefully (manual archive returns
// ErrArchiverUnavailable and background auto-archive is skipped).
type MemoryArchiver interface {
	ArchiveWeakMemoriesUser(userID, namespace string, opts store.ArchiveOptions) (int, error)
}

// MemoryBucketEnumerator, implemented by the gracedb DB facade, lets the service
// discover every memory bucket that currently holds memories. Like MemoryArchiver
// it is an optional capability resolved by type assertion; a db without it makes
// EnumMemoryBuckets return ErrEnumeratorUnavailable.
type MemoryBucketEnumerator interface {
	EnumMemoryBuckets() ([]string, error)
}

// Service orchestrates memory workflow operations.
type Service struct {
	db        DBInterface
	planner   QueryPlanner
	extractor SessionExtractor
	policy    PromotionPolicy
	strategy  RecallStrategy

	// consol, when non-nil, supplies default consolidation config (injected via
	// WithConsolidation) and enables optional automatic consolidation. Stored
	// atomically so it can be hot-reloaded at runtime (ReplaceConsolidationConfig
	// and the granular setters) without blocking concurrent reads.
	consol atomic.Pointer[ConsolidateOptions]

	// Auto-trigger bookkeeping. Guarded by autoMu.
	autoMu            sync.Mutex
	pendingWrites     uint64
	lastConsolidation map[string]time.Time // key: scope + ":" + namespace
	autoRuns          uint64               // counters runs (for tests)
	nowFunc           func() time.Time     // injectable clock for tests

	// Optional observers for automatic consolidation (nil = not registered).
	// Guarded by autoMu; invoked synchronously outside the lock.
	onAutoConsolidate      func(*AutoConsolidateResult)
	onAutoConsolidateError func(error, AutoConsolidateMeta)

	// Auto-archiver lifecycle. archive is written once at construction (via
	// WithArchive) and read by the background timer; archiveCancel stops the
	// timer goroutine; closeOnce guards Close().
	archive       AutoArchive
	archiveCancel context.CancelFunc
	closeOnce     sync.Once

	// Optional observers for automatic archiving (nil = not registered). Invoked
	// synchronously from the background archive tick.
	onAutoArchive      func(int, AutoArchiveMeta)
	onAutoArchiveError func(error, AutoArchiveMeta)
}

// autoConsolidateThrottle is the minimum gap between automatic consolidations
// of the same scope:namespace bucket, preventing rapid write bursts from
// triggering a full cluster+merge on every event.
const autoConsolidateThrottle = time.Minute

// New creates a memoryflow service.
func New(db DBInterface, planner QueryPlanner, extractor SessionExtractor, opts ...Option) *Service {
	svc := &Service{
		db:        db,
		planner:   planner,
		extractor: extractor,
		policy:    &defaultPolicy{},
		strategy:  &PassthroughRecallStrategy{},
		nowFunc:   time.Now,
	}
	for _, opt := range opts {
		opt(svc)
	}
	return svc
}

// Option configures the Service.
type Option func(*Service)

// WithPromotionPolicy sets the promotion policy.
func WithPromotionPolicy(p PromotionPolicy) Option {
	return func(s *Service) {
		s.policy = p
	}
}

// WithRecallStrategy sets the recall strategy.
func WithRecallStrategy(s RecallStrategy) Option {
	return func(svc *Service) {
		svc.strategy = s
	}
}

// WithConsolidation sets the memory-consolidation strategy and, when its
// Trigger.Enabled is true, enables automatic consolidation on service write
// events. A zero cfg is stored as-is (no auto-trigger by default).
func WithConsolidation(cfg ConsolidateOptions) Option {
	return func(svc *Service) {
		svc.consol.Store(&cfg)
	}
}

// OnAutoConsolidate registers a callback fired after a successful automatic
// consolidation. It receives the real ConsolidateResult and the trigger
// context. The callback runs synchronously outside the internal auto-trigger
// lock (so it must not call back into a blocking service method that re-enters
// consolidation); it is never awaited and the result is already committed.
func OnAutoConsolidate(fn func(*AutoConsolidateResult)) Option {
	return func(svc *Service) {
		svc.onAutoConsolidate = fn
	}
}

// OnAutoConsolidateError registers a callback fired when an automatic
// consolidation fails. It receives the error that is otherwise swallowed, plus
// the trigger context. Like OnAutoConsolidate it runs synchronously outside the
// auto-trigger lock and never fails the write path. A nil callback (unset)
// restores the default of silently ignoring the error.
func OnAutoConsolidateError(fn func(error, AutoConsolidateMeta)) Option {
	return func(svc *Service) {
		svc.onAutoConsolidateError = fn
	}
}

// loadConsolidationCfg returns the current injected consolidation config, or
// nil when none is set (consolidation falls back to manual per-call config).
func (s *Service) loadConsolidationCfg() *ConsolidateOptions {
	return s.consol.Load()
}

// ReplaceConsolidationConfig atomically replaces the injected consolidation
// config, taking effect immediately for all subsequent consolidation runs
// (manual and auto-triggered). A nil cfg disables automatic consolidation and
// makes manual ConsolidateMemories fall back to explicit per-call config.
// Safe to call concurrently with reads and with consolidation runs.
func (s *Service) ReplaceConsolidationConfig(cfg *ConsolidateOptions) {
	s.consol.Store(cfg)
}

// mutateConsolidationCfg applies a mutation to a shallow copy of the current
// injected config and atomically stores the result. A nil base starts from a
// zero ConsolidateOptions (which consolidateDefaults then fills on read).
func (s *Service) mutateConsolidationCfg(mutate func(*ConsolidateOptions)) {
	base := s.loadConsolidationCfg()
	if base == nil {
		base = &ConsolidateOptions{}
	}
	next := *base // shallow copy; no shared mutable pointers in the struct
	mutate(&next)
	s.consol.Store(&next)
}

// SetConsolidationThreshold updates the similarity threshold of the live
// consolidation config, keeping the rest unchanged. Passing 0 restores the
// default threshold on consolidateDefaults. Safe to call concurrently.
func (s *Service) SetConsolidationThreshold(threshold float64) {
	s.mutateConsolidationCfg(func(c *ConsolidateOptions) { c.SimilarityThreshold = threshold })
}

// SetConsolidationMainBy updates the main-memory selection strategy of the live
// consolidation config, keeping the rest unchanged. Safe to call concurrently.
func (s *Service) SetConsolidationMainBy(mainBy string) {
	s.mutateConsolidationCfg(func(c *ConsolidateOptions) { c.MainBy = mainBy })
}

// SetConsolidationTrigger updates the auto-trigger config of the live
// consolidation config, keeping the rest unchanged. Safe to call concurrently.
func (s *Service) SetConsolidationTrigger(trig AutoTrigger) {
	s.mutateConsolidationCfg(func(c *ConsolidateOptions) { c.Trigger = trig })
}

// IngestTranscript stores a transcript as episodic memory exchanges.
func (s *Service) IngestTranscript(ctx context.Context, req IngestTranscriptRequest) (*IngestTranscriptResponse, error) {
	if len(req.Transcript.Turns) == 0 {
		return &IngestTranscriptResponse{}, nil
	}

	scope := req.Scope
	if scope == "" {
		scope = types.MemoryScopeSession
	}
	namespace := req.Namespace
	if namespace == "" {
		namespace = "assistant"
	}

	// Group turns into exchanges (user+assistant pairs).
	var memoryIDs []string
	var exchange []TranscriptTurn

	for i, turn := range req.Transcript.Turns {
		exchange = append(exchange, turn)

		// Flush exchange at pair boundary or end.
		isPairEnd := (turn.Role == "assistant" && len(exchange) >= 2) || i == len(req.Transcript.Turns)-1
		if isPairEnd && len(exchange) > 0 {
			content := buildExchangeContent(exchange)
			meta := cloneAnyMap(req.Metadata)
			meta["tags"] = req.Tags
			meta["exchange_index"] = len(memoryIDs)
			meta["taxonomy"] = map[string]string{
				"source": req.Transcript.Source,
			}

			record, err := s.db.SaveMemory(types.MemorySaveRequest{
				MemoryID:  fmt.Sprintf("episode:%s:%d", req.Transcript.SessionID, len(memoryIDs)),
				UserID:    req.Transcript.UserID,
				SessionID: req.Transcript.SessionID,
				Scope:     scope,
				Namespace: namespace,
				Role:      "exchange",
				Content:   content,
				Metadata:  meta,
			})
			if err != nil {
				return nil, fmt.Errorf("save episode: %w", err)
			}
			s.bumpPendingWrites()
			memoryIDs = append(memoryIDs, record.ID)
			exchange = nil
		}
	}

	// Auto-consolidate this bucket if configured (throttled, best-effort).
	if len(memoryIDs) > 0 {
		s.maybeAutoConsolidate(ctx, req.Transcript.UserID, scope, namespace, "ingest")
	}

	return &IngestTranscriptResponse{
		MemoryIDs: memoryIDs,
		Count:     len(memoryIDs),
	}, nil
}

// Recall performs fused memory + knowledge recall.
func (s *Service) Recall(ctx context.Context, req RecallRequest) (*RecallResponse, error) {
	// Apply recall strategy.
	resp, err := s.strategy.Recall(ctx, req, func(ctx context.Context, r RecallRequest) (*RecallResponse, error) {
		// Resolve retrieval plan.
		plan := resolvePlan(r)

		var memories []types.MemorySearchHit
		var knowledge []types.KnowledgeSearchHit
		var contextParts []string

		// Search memory.
		if !r.DisableMemory {
			memResp, err := s.db.SearchMemory(types.MemorySearchRequest{
				Query:     plan.Query,
				UserID:    r.UserID,
				SessionID: r.SessionID,
				Scope:     r.Scope,
				Namespace: r.Namespace,
				TopK:      r.TopKMemories,
			})
			if err == nil && memResp != nil {
				memories = memResp.Results
				for _, hit := range memories {
					contextParts = append(contextParts, fmt.Sprintf("[Memory: %s] %s", hit.Memory.Scope, hit.Memory.Content))
				}
			}
		}

		// Search knowledge.
		if !r.DisableKnowledge {
			collection := r.Collection
			if collection == "" {
				collection = "default"
			}
			knownResp, err := s.db.SearchKnowledge(collection, plan.Query, r.TopKKnowledge)
			if err == nil && knownResp != nil {
				knowledge = knownResp.Results
				for _, hit := range knowledge {
					contextParts = append(contextParts, fmt.Sprintf("[Knowledge: %s] %s", hit.Title, hit.Snippet))
				}
			}
		}

		// Build context text.
		contextText := strings.Join(contextParts, "\n")
		if r.MaxContextChars > 0 && len(contextText) > r.MaxContextChars {
			runes := []rune(contextText)
			contextText = string(runes[:r.MaxContextChars]) + "..."
		}
		if r.MaxContextChunks > 0 {
			totalChunks := len(memories) + len(knowledge)
			if totalChunks > r.MaxContextChunks {
				if len(memories) > r.MaxContextChunks/2 {
					memories = memories[:r.MaxContextChunks/2]
				}
				remaining := r.MaxContextChunks - len(memories)
				if len(knowledge) > remaining {
					knowledge = knowledge[:remaining]
				}
			}
		}

		return &RecallResponse{
			Plan:      plan,
			Decision:  resolveDecision(r.RetrievalMode, plan),
			Memories:  memories,
			Knowledge: knowledge,
			Context:   contextText,
		}, nil
	})
	return resp, err
}

// wakeUpBudgets splits a total character budget into per-layer shares (nonzero
// only when ctxBudget > 0, i.e. the caller opted into budget trimming).
func wakeUpBudgets(ctxBudget int) (l1, l2, l3 int) {
	if ctxBudget <= 0 {
		return 0, 0, 0
	}
	return ctxBudget * 40 / 100, ctxBudget * 30 / 100, ctxBudget * 30 / 100
}

// WakeUpLayers assembles all wake-up context tiers.
func (s *Service) WakeUpLayers(ctx context.Context, req WakeUpLayersRequest) (*WakeUpLayersResponse, error) {
	recallResp, err := s.Recall(ctx, req.Recall)
	if err != nil {
		return nil, err
	}

	l1Budget, l2Budget, l3Budget := wakeUpBudgets(req.ContextBudget)
	var layers []WakeUpLayer

	// L0: Identity (always included when present).
	if req.Identity != "" {
		layers = append(layers, WakeUpLayer{
			Level: WakeUpLevelL0,
			Title: "Identity",
			Text:  req.Identity,
		})
	}

	// L1: Recent memories, ranked by strength and trimmed to the L1 budget.
	if len(recallResp.Memories) > 0 {
		mems := make([]types.MemorySearchHit, len(recallResp.Memories))
		copy(mems, recallResp.Memories)
		now := time.Now()
		sort.SliceStable(mems, func(i, j int) bool {
			return mems[i].Memory.Strength(now) > mems[j].Memory.Strength(now)
		})

		var text string
		if l1Budget > 0 {
			for _, m := range mems {
				line := fmt.Sprintf("- %s\n", m.Memory.Content)
				if len(line) > l1Budget || len(text)+len(line) > l1Budget {
					break
				}
				text += line
			}
		} else {
			for _, m := range mems {
				text += fmt.Sprintf("- %s\n", m.Memory.Content)
			}
		}
		layers = append(layers, WakeUpLayer{
			Level: WakeUpLevelL1,
			Title: "Recent Memories",
			Text:  text,
		})
	}

	// L2: Knowledge, trimmed to the L2 budget.
	if len(recallResp.Knowledge) > 0 {
		var text string
		for _, k := range recallResp.Knowledge {
			line := fmt.Sprintf("- [%s] %s\n", k.Title, k.Snippet)
			if l2Budget > 0 && (len(line) > l2Budget || len(text)+len(line) > l2Budget) {
				break
			}
			text += line
		}
		layers = append(layers, WakeUpLayer{
			Level: WakeUpLevelL2,
			Title: "Knowledge",
			Text:  text,
		})
	}

	// L3: Full context, trimmed to the L3 budget.
	if recallResp.Context != "" {
		text := recallResp.Context
		if l3Budget > 0 {
			runes := []rune(text)
			if len(runes) > l3Budget {
				text = string(runes[:l3Budget]) + "..."
			}
		}
		layers = append(layers, WakeUpLayer{
			Level: WakeUpLevelL3,
			Title: "Full Context",
			Text:  text,
		})
	}

	return &WakeUpLayersResponse{
		Layers: layers,
		Recall: *recallResp,
	}, nil
}

// CloseSession ingests transcript and optionally promotes knowledge.
func (s *Service) CloseSession(ctx context.Context, req CloseSessionRequest) (*CloseSessionResponse, error) {
	resp := &CloseSessionResponse{}

	// Ingest transcript.
	ingestResp, err := s.IngestTranscript(ctx, IngestTranscriptRequest{
		Transcript: req.Transcript,
		Scope:      req.Scope,
		Namespace:  req.Namespace,
	})
	if err != nil {
		return nil, err
	}
	// Auto-consolidate the "close" event for this session's bucket.
	scope := req.Scope
	if scope == "" {
		scope = types.MemoryScopeSession
	}
	namespace := req.Namespace
	if namespace == "" {
		namespace = "assistant"
	}
	s.maybeAutoConsolidate(ctx, req.Transcript.UserID, scope, namespace, "close")

	// Promote knowledge if requested.
	if req.Promote && s.extractor != nil {
		state := SessionState{
			UserID:    req.Transcript.UserID,
			SessionID: req.Transcript.SessionID,
		}
		candidates, err := s.extractor.Extract(ctx, req.Transcript, state)
		if err != nil {
			return nil, fmt.Errorf("extract knowledge: %w", err)
		}

		if s.policy != nil {
			candidates, err = s.policy.Select(ctx, candidates)
			if err != nil {
				return nil, err
			}
		}

		collection := req.Collection
		if collection == "" {
			collection = "default"
		}

		for _, c := range candidates {
			if c.Kind == "" {
				c.Kind = PromotionKindNote
			}
			record, err := s.db.SaveKnowledge(collection, c.KnowledgeID, c.Title, c.Content, types.KnowledgeSaveRequest{
				Content:    c.Content,
				Title:      c.Title,
				Collection: c.Collection,
				Metadata:   c.Metadata,
			})
			if err != nil {
				continue
			}
			resp.Promotions = append(resp.Promotions, *record)
		}
	}

	resp.Count = len(resp.Promotions) + ingestResp.Count
	return resp, nil
}

// AddDiaryEntry appends a diary entry.
func (s *Service) AddDiaryEntry(ctx context.Context, req DiaryEntryRequest) (*types.MemoryRecord, error) {
	scope := req.Scope
	if scope == "" {
		scope = types.MemoryScopeSession
	}
	namespace := req.Namespace
	if namespace == "" {
		namespace = "diary"
	}

	entryID := req.EntryID
	if entryID == "" {
		entryID = fmt.Sprintf("diary:%s:%d", req.SessionID, time.Now().UnixNano())
	}

	record, err := s.db.SaveMemory(types.MemorySaveRequest{
		MemoryID:   entryID,
		UserID:     req.UserID,
		SessionID:  req.SessionID,
		Scope:      scope,
		Namespace:  namespace,
		Role:       "diary",
		Content:    req.Content,
		Metadata:   req.Metadata,
		Importance: req.Importance,
	})
	if err != nil {
		return nil, err
	}
	s.bumpPendingWrites()
	s.maybeAutoConsolidate(context.Background(), req.UserID, scope, namespace, "diary")
	return record, nil
}

// ListDiaryEntries lists diary entries.
func (s *Service) ListDiaryEntries(ctx context.Context, req DiaryListRequest) ([]types.MemoryRecord, error) {
	topK := req.Limit
	if topK <= 0 {
		topK = 50
	}

	resp, err := s.db.SearchMemory(types.MemorySearchRequest{
		Query:     "",
		UserID:    req.UserID,
		SessionID: req.SessionID,
		Scope:     req.Scope,
		Namespace: "diary",
		TopK:      topK,
	})
	if err != nil {
		return nil, err
	}

	entries := make([]types.MemoryRecord, len(resp.Results))
	for i, hit := range resp.Results {
		entries[i] = hit.Memory
	}
	return entries, nil
}

// DefaultQueryPlanner is a simple planner that tokenizes the query.
type DefaultQueryPlanner struct{}

// Plan tokenizes the query into a retrieval plan.
func (p *DefaultQueryPlanner) Plan(ctx context.Context, query string, state SessionState) (*RetrievalPlan, error) {
	keywords := tokenize(query)
	return &RetrievalPlan{
		Query:         query,
		Keywords:      keywords,
		RetrievalMode: "hybrid",
		Filters: &RetrievalFilters{
			UserID:    state.UserID,
			SessionID: state.SessionID,
			Scope:     state.SessionID,
		},
	}, nil
}

// DefaultSessionExtractor is a simple extractor that doesn't propose knowledge.
type DefaultSessionExtractor struct{}

// Extract returns empty candidates (no LLM available).
func (e *DefaultSessionExtractor) Extract(ctx context.Context, transcript Transcript, state SessionState) ([]PromotionCandidate, error) {
	return nil, nil
}

// defaultPolicy accepts all candidates.
type defaultPolicy struct{}

func (p *defaultPolicy) Select(ctx context.Context, candidates []PromotionCandidate) ([]PromotionCandidate, error) {
	return candidates, nil
}

func buildExchangeContent(turns []TranscriptTurn) string {
	var parts []string
	for _, t := range turns {
		parts = append(parts, fmt.Sprintf("[%s] %s", t.Role, t.Content))
	}
	return strings.Join(parts, "\n")
}

func resolvePlan(req RecallRequest) RetrievalPlan {
	mode := req.RetrievalMode
	if mode == "" {
		mode = "hybrid"
	}
	return RetrievalPlan{
		Query:         req.Query,
		RetrievalMode: mode,
		Filters: &RetrievalFilters{
			UserID:    req.UserID,
			SessionID: req.SessionID,
			Scope:     req.Scope,
			Namespace: req.Namespace,
		},
	}
}

func resolveDecision(requested string, plan RetrievalPlan) RetrievalDecision {
	effective := plan.RetrievalMode
	if effective == "" {
		effective = "hybrid"
	}
	return RetrievalDecision{
		RequestedMode: requested,
		EffectiveMode: effective,
		Reason:        "auto-resolved from request parameters",
	}
}

func tokenize(text string) []string {
	text = strings.ToLower(text)
	var tokens []string
	var current strings.Builder
	for _, r := range text {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			current.WriteRune(r)
		} else {
			if current.Len() > 0 {
				tokens = append(tokens, current.String())
				current.Reset()
			}
		}
	}
	if current.Len() > 0 {
		tokens = append(tokens, current.String())
	}
	return tokens
}

func cloneAnyMap(m map[string]any) map[string]any {
	if m == nil {
		return make(map[string]any)
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

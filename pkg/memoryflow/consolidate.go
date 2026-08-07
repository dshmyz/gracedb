package memoryflow

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/dshmyz/gracedb/pkg/types"
)

// ConsolidateOptions controls memory consolidation (merging similar memories).
// All fields are optional: zero values select the built-in default behavior, so
// a zero ConsolidateOptions reproduces the original fixed-strategy behavior.
type ConsolidateOptions struct {
	// SimilarityThreshold: two memories join a cluster when their cosine
	// similarity is >= this. Default 0.8.
	SimilarityThreshold float64
	// MinClusterSize: a cluster must have at least this many memories to be
	// consolidated. Default 2.
	MinClusterSize int
	// ReplaceOriginals: when true, sub-memories are deleted after merge and the
	// main memory absorbs their content. When false (default), sub-memories are
	// kept but linked to the main one via metadata.
	ReplaceOriginals bool

	// MainBy selects which cluster member becomes the main memory. Accepted
	// values: "" or "strength" (highest Strength, default), "importance",
	// "recency" (latest UpdatedAt), "oldest", "newest", or "custom" (use
	// MainSelector). Unknown values fall back to "strength".
	MainBy string
	// MainSelector, when MainBy == "custom", picks the main memory from a
	// cluster. If nil, falls back to the default strength picker. The returned
	// record must be a member of cluster; if not, the first member is used.
	MainSelector func(cluster []*types.MemoryRecord, now time.Time) *types.MemoryRecord

	// MergeSeparator joins concatenated content parts. Default " | ".
	MergeSeparator string
	// Deduplicate, when true (default), drops duplicate content parts during
	// merge. A nil value means true.
	Deduplicate *bool
	// ContentMerger, when set, fully overrides content merging:
	// (main content, sub contents) -> merged string. Defaults to the built-in
	// join (separator + optional dedup).
	ContentMerger func(main string, subContents []string) string
	// MetadataMerger, when set, fully overrides metadata merging. Defaults to
	// the built-in main-wins merge that tags consolidated:true and excludes
	// merged_into links.
	MetadataMerger func(main, subs []*types.MemoryRecord) map[string]any

	// Trigger enables automatic consolidation on service events. Zero value
	// (Trigger.Enabled == false) disables it.
	Trigger AutoTrigger

	// MaxClusterSize caps the number of members in a single cluster. 0 means
	// unlimited. Guards against one seed absorbing the whole bucket.
	MaxClusterSize int
	// Clusterer, when set, fully replaces the built-in greedy clustering. It
	// returns clusters of record references; each record should appear in at
	// most one cluster (extra occurrences are ignored). Defaults to
	// GreedySeedClusterer.
	Clusterer func(recs []*types.MemoryRecord, threshold float64) [][]*types.MemoryRecord
}

// AutoTrigger configures automatic memory consolidation on service events. A
// zero-value AutoTrigger (Enabled == false) leaves consolidation manual-only.
type AutoTrigger struct {
	// Enabled toggles automatic consolidation. All other fields are ignored
	// when false.
	Enabled bool
	// On lists the events that fire consolidation:
	//   "ingest" — after IngestTranscript (episodic memories)
	//   "close"  — after CloseSession
	//   "diary"  — after AddDiaryEntry
	// Empty means all events listed above.
	On []string
	// AfterWrites auto-fires consolidation once this many memories have been
	// written since the last run. 0 means no write-count trigger.
	AfterWrites int
}

// AutoConsolidateMeta describes the trigger context of one automatic
// consolidation run.
//
// TriggerBy summarises why the run fired:
//   "event"             — a named AutoTrigger.On event fired
//   "after_writes"      — the write-count threshold fired
//   "event,after_writes" — both fired together
type AutoConsolidateMeta struct {
	Event     string // the write event: "ingest" / "close" / "diary"
	TriggerBy string
	UserID    string
	Scope     string
	Namespace string
}

// AutoConsolidateResult packages the outcome of a successful automatic
// consolidation run together with its trigger context.
type AutoConsolidateResult struct {
	Meta   AutoConsolidateMeta
	Result *ConsolidateResult // Clusters / Merged / Removed
}

// ConsolidateResult reports what a consolidation run did.
type ConsolidateResult struct {
	// Clusters is the number of clusters that met MinClusterSize and were
	// consolidated.
	Clusters int
	// Merged is the number of memories consolidated into a main memory.
	Merged int
	// Removed is the number of memories deleted (only in hard-merge mode).
	Removed int
}

// consolidateDefaults fills zero ConsolidateOptions with defaults. New strategy
// fields that are zero are left as-is at this stage (they are resolved per-use
// in ConsolidateMemories); only fields with a concrete default value are filled.
func consolidateDefaults(opts ConsolidateOptions) ConsolidateOptions {
	if opts.SimilarityThreshold <= 0 {
		opts.SimilarityThreshold = 0.8
	}
	if opts.MinClusterSize <= 0 {
		opts.MinClusterSize = 2
	}
	if opts.MergeSeparator == "" {
		opts.MergeSeparator = " | "
	}
	if opts.Deduplicate == nil {
		d := true
		opts.Deduplicate = &d
	}
	return opts
}

// mergeConsolidationConfig overlays an explicit per-call ConsolateOptions on top
// of the Service's configured default consolidation config. Fields left zero in
// perCall inherit from the service config, so an auto-trigger call (which passes
// a zero opts) picks up the service's full strategy. A nil service config means
// perCall is used verbatim (nothing to merge).
func mergeConsolidationConfig(service *ConsolidateOptions, perCall ConsolidateOptions) ConsolidateOptions {
	if service == nil {
		return perCall
	}
	out := perCall
	if out.SimilarityThreshold <= 0 {
		out.SimilarityThreshold = service.SimilarityThreshold
	}
	if out.MinClusterSize <= 0 {
		out.MinClusterSize = service.MinClusterSize
	}
	if !out.ReplaceOriginals {
		out.ReplaceOriginals = service.ReplaceOriginals
	}
	if out.MainBy == "" {
		out.MainBy = service.MainBy
	}
	if out.MainSelector == nil {
		out.MainSelector = service.MainSelector
	}
	if out.MergeSeparator == "" {
		out.MergeSeparator = service.MergeSeparator
	}
	if out.Deduplicate == nil {
		out.Deduplicate = service.Deduplicate
	}
	if out.ContentMerger == nil {
		out.ContentMerger = service.ContentMerger
	}
	if out.MetadataMerger == nil {
		out.MetadataMerger = service.MetadataMerger
	}
	if out.MaxClusterSize <= 0 {
		out.MaxClusterSize = service.MaxClusterSize
	}
	if out.Clusterer == nil {
		out.Clusterer = service.Clusterer
	}
	if !out.Trigger.Enabled {
		out.Trigger = service.Trigger
	}
	return out
}

// bumpPendingWrites records a successfully-written memory for the write-count
// auto-trigger.
func (s *Service) bumpPendingWrites() {
	s.autoMu.Lock()
	s.pendingWrites++
	s.autoMu.Unlock()
}

// maybeAutoConsolidate runs an automatic consolidation for a scope:namespace
// bucket when the configured trigger says so and the throttle window has
// passed. Failures never fail the write path that invoked it: consolidation is
// a background enhancement. Observability is delivered through the optional
// OnAutoConsolidate / OnAutoConsolidateError callbacks, which run synchronously
// outside autoMu so they cannot deadlock the write path.
func (s *Service) maybeAutoConsolidate(ctx context.Context, userID, scope, namespace, event string) {
	// Load the config snapshot outside the lock: the config is atomically
	// hot-reloadable and must never contend with or be read inside autoMu.
	cfg := s.loadConsolidationCfg()
	if cfg == nil || !cfg.Trigger.Enabled {
		return
	}

	now := s.nowFunc()
	key := scope + ":" + namespace
	s.autoMu.Lock()
	if last, ok := s.lastConsolidation[key]; ok && now.Sub(last) < autoConsolidateThrottle {
		s.autoMu.Unlock()
		return // throttled
	}
	trig := cfg.Trigger
	afterWritesMet := trig.AfterWrites > 0 && s.pendingWrites >= uint64(trig.AfterWrites)
	if !triggerFires(trig, event, afterWritesMet) {
		s.autoMu.Unlock()
		return
	}
	s.autoRuns++
	// Keep a reference to the callbacks so we invoke them after unlocking.
	onOK := s.onAutoConsolidate
	onErr := s.onAutoConsolidateError
	s.autoMu.Unlock()

	meta := AutoConsolidateMeta{
		Event:     event,
		TriggerBy: triggerSource(trig, event, afterWritesMet),
		UserID:    userID,
		Scope:     scope,
		Namespace: namespace,
	}

	// Zero opts merges the service config inside ConsolidateMemories.
	res, err := s.ConsolidateMemories(ctx, userID, namespace, ConsolidateOptions{})

	// Commit the run timestamp regardless of success: the throttle still applies
	// after a failure so we don't retry-storm on a persistent error.
	s.autoMu.Lock()
	if s.lastConsolidation == nil {
		s.lastConsolidation = make(map[string]time.Time)
	}
	s.lastConsolidation[key] = s.nowFunc()
	s.autoMu.Unlock()

	if err != nil {
		// Swallow for the write path but surface it through the observer.
		if onErr != nil {
			onErr(err, meta)
		}
		return
	}

	s.autoMu.Lock()
	s.pendingWrites = 0
	s.autoMu.Unlock()
	if onOK != nil {
		onOK(&AutoConsolidateResult{Meta: meta, Result: res})
	}
}

// triggerSource summarises why a trigger fired for the given event and
// write-count state, for AutoConsolidateMeta.TriggerBy.
func triggerSource(trig AutoTrigger, event string, afterWritesMet bool) string {
	var parts []string
	if len(trig.On) > 0 {
		for _, e := range trig.On {
			if e == event {
				parts = append(parts, "event")
				break
			}
		}
	} else if trig.AfterWrites <= 0 {
		parts = append(parts, "event") // events-by-default also report event
	}
	if trig.AfterWrites > 0 && afterWritesMet {
		parts = append(parts, "after_writes")
	}
	if len(parts) == 0 {
		parts = append(parts, "event")
	}
	return strings.Join(parts, ",")
}

// triggerFires reports whether a trigger config wants consolidation for the
// given write event and write-count state.
//
// Event and write-count are independent triggers: with On non-empty, the named
// events fire; with AfterWrites > 0, that many writes fire. If neither is
// expressed (empty On and AfterWrites <= 0), every supported event fires as a
// sensible default for Enabled=true.
func triggerFires(trig AutoTrigger, event string, afterWritesMet bool) bool {
	if !trig.Enabled {
		return false
	}
	eventFires := false
	if len(trig.On) > 0 {
		for _, e := range trig.On {
			if e == event {
				eventFires = true
				break
			}
		}
	} else if trig.AfterWrites <= 0 {
		// No preference expressed: enable events-by-default.
		eventFires = true
	}
	countFires := trig.AfterWrites > 0 && afterWritesMet
	return eventFires || countFires
}

// supportedAutoEvents lists the events that can appear in AutoTrigger.On.
var supportedAutoEvents = map[string]bool{"ingest": true, "close": true, "diary": true}

// sortByID orders records by their ID, ascending, as a deterministic tiebreaker
// for every built-in main-memory selector.
func sortByID(cluster []*types.MemoryRecord) {
	sort.SliceStable(cluster, func(i, j int) bool { return cluster[i].ID < cluster[j].ID })
}

// SelectByStrength returns the cluster member with the highest current
// Strength(now). Ties are broken by ID (lexicographically smallest) so the pick
// is deterministic regardless of input order.
func SelectByStrength(cluster []*types.MemoryRecord, now time.Time) *types.MemoryRecord {
	best := cluster[0]
	for _, m := range cluster[1:] {
		if m.Strength(now) > best.Strength(now) ||
			(m.Strength(now) == best.Strength(now) && m.ID < best.ID) {
			best = m
		}
	}
	return best
}

// SelectByImportance returns the cluster member with the highest Importance.
// Ties broken by ID.
func SelectByImportance(cluster []*types.MemoryRecord, _ time.Time) *types.MemoryRecord {
	best := cluster[0]
	for _, m := range cluster[1:] {
		if m.Importance > best.Importance ||
			(m.Importance == best.Importance && m.ID < best.ID) {
			best = m
		}
	}
	return best
}

// SelectByRecency returns the cluster member with the latest UpdatedAt.
// Ties broken by ID.
func SelectByRecency(cluster []*types.MemoryRecord, _ time.Time) *types.MemoryRecord {
	best := cluster[0]
	for _, m := range cluster[1:] {
		if m.UpdatedAt.After(best.UpdatedAt) ||
			(m.UpdatedAt.Equal(best.UpdatedAt) && m.ID < best.ID) {
			best = m
		}
	}
	return best
}

// SelectByOldest returns the cluster member with the earliest CreatedAt.
// Ties broken by ID.
func SelectByOldest(cluster []*types.MemoryRecord, _ time.Time) *types.MemoryRecord {
	best := cluster[0]
	for _, m := range cluster[1:] {
		if m.CreatedAt.Before(best.CreatedAt) ||
			(m.CreatedAt.Equal(best.CreatedAt) && m.ID < best.ID) {
			best = m
		}
	}
	return best
}

// SelectByNewest returns the cluster member with the latest CreatedAt.
// Ties broken by ID.
func SelectByNewest(cluster []*types.MemoryRecord, _ time.Time) *types.MemoryRecord {
	best := cluster[0]
	for _, m := range cluster[1:] {
		if m.CreatedAt.After(best.CreatedAt) ||
			(m.CreatedAt.Equal(best.CreatedAt) && m.ID < best.ID) {
			best = m
		}
	}
	return best
}

// resolveMainPicker maps a ConsolidateOptions.MainBy value to a main-memory
// selector function. Unknown values and "custom" without a selector fall back
// to SelectByStrength.
func resolveMainPicker(opts ConsolidateOptions) func(cluster []*types.MemoryRecord, now time.Time) *types.MemoryRecord {
	switch opts.MainBy {
	case "", "strength":
		return SelectByStrength
	case "importance":
		return SelectByImportance
	case "recency":
		return SelectByRecency
	case "oldest":
		return SelectByOldest
	case "newest":
		return SelectByNewest
	case "custom":
		if opts.MainSelector != nil {
			return opts.MainSelector
		}
		return SelectByStrength
	default:
		return SelectByStrength
	}
}

// ConsolidateMemories finds clusters of similar memories in a user's namespace
// bucket and merges each cluster. The memory with the highest Strength is the
// main memory; the others become sub-memories. In soft mode (default) the
// sub-memories are kept and flagged; in hard mode they are deleted and the main
// memory absorbs their content.
func (s *Service) ConsolidateMemories(ctx context.Context, userID, namespace string, opts ConsolidateOptions) (*ConsolidateResult, error) {
	opts = mergeConsolidationConfig(s.loadConsolidationCfg(), opts)
	opts = consolidateDefaults(opts)

	resp, err := s.db.SearchMemory(types.MemorySearchRequest{
		Query:     "",
		UserID:    userID,
		Namespace: namespace,
		TopK:      10000,
	})
	if err != nil {
		return nil, err
	}

	// Keep only memories that carry a vector (needed for cosine clustering).
	type item struct {
		id  string
		rec *types.MemoryRecord
	}
	items := make([]item, 0, len(resp.Results))
	for i := range resp.Results {
		m := &resp.Results[i].Memory
		if len(m.Vector) == 0 {
			continue
		}
		items = append(items, item{id: m.ID, rec: m})
	}
	// Deterministic cluster assignment.
	sort.Slice(items, func(i, j int) bool { return items[i].id < items[j].id })
	recs := make([]*types.MemoryRecord, 0, len(items))
	for _, it := range items {
		recs = append(recs, it.rec)
	}

	now := time.Now()
	res := &ConsolidateResult{}

	clusterer := resolveClusterer(opts)
	clusters := dedupeClusters(clusterer(recs, opts.SimilarityThreshold))
	for _, cluster := range clusters {
		if len(cluster) < opts.MinClusterSize {
			continue // too small to consolidate; members stay as-is
		}

		res.Clusters++
		// Main = selected by strategy; remaining = sub-memories.
		main := resolveMainPicker(opts)(cluster, now)
		if !clusterContains(cluster, main) {
			main = cluster[0] // defensive: selector returned a non-member
		}
		subs := make([]*types.MemoryRecord, 0, len(cluster)-1)
		for _, m := range cluster {
			if m.ID != main.ID {
				subs = append(subs, m)
			}
		}

		mergedContent := mergeContentsWith(main, subs, opts)
		mergedMeta := mergeMetadataWith(main, subs, opts)

		// Record the back-link on the main memory: every sub-memory absorbed now
		// (plus any from earlier consolidations) so provenance survives both soft
		// and hard merges.
		subIDs := make([]string, 0, len(subs))
		for _, sub := range subs {
			if sub.ID != main.ID {
				subIDs = append(subIDs, sub.ID)
			}
		}
		mergedMeta["merged_from"] = appendMergedFrom(existingMergedFrom(main.Metadata), subIDs)

		contentPtr := mergedContent
		if _, err := s.db.UpdateMemory(types.MemoryUpdateRequest{
			MemoryID: main.ID,
			Content:  &contentPtr,
			Metadata: mergedMeta,
		}); err != nil {
			return nil, err
		}

		for _, sub := range subs {
			if opts.ReplaceOriginals {
				if err := s.db.DeleteMemory(sub.ID); err != nil {
					return nil, err
				}
				res.Removed++
			} else {
				if _, err := s.db.UpdateMemory(types.MemoryUpdateRequest{
					MemoryID: sub.ID,
					Metadata: map[string]any{
						"merged_into":  main.ID,
						"consolidated": true,
						"merged_at":    now.Format(time.RFC3339),
					},
				}); err != nil {
					return nil, err
				}
			}
		}
		res.Merged += len(subs)
	}

	return res, nil
}

// clusterContains reports whether cluster holds a record with the same ID as
// want. Used to guard against a MainSelector returning a non-member.
func clusterContains(cluster []*types.MemoryRecord, want *types.MemoryRecord) bool {
	for _, m := range cluster {
		if m.ID == want.ID {
			return true
		}
	}
	return false
}

// sortIDs orders records by ID, ascending — the deterministic input order for
// the built-in greedy clusterer.
func sortIDs(recs []*types.MemoryRecord) {
	sort.SliceStable(recs, func(i, j int) bool { return recs[i].ID < recs[j].ID })
}

// GreedySeedClusterer partitions records into clusters by greedily absorbing,
// from each unused seed, every remaining record whose vector is similar enough
// (cosine >= threshold) to the seed's. The input is sorted by ID first so the
// partition is deterministic. max caps each cluster's size (0 = unlimited).
// Records without a vector are skipped.
func GreedySeedClusterer(recs []*types.MemoryRecord, threshold float64, max int) [][]*types.MemoryRecord {
	sortIDs(recs)

	vectorized := make([]*types.MemoryRecord, 0, len(recs))
	for _, r := range recs {
		if len(r.Vector) == 0 {
			continue
		}
		vectorized = append(vectorized, r)
	}
	if len(vectorized) == 0 {
		return nil
	}

	used := make([]bool, len(vectorized))
	var clusters [][]*types.MemoryRecord
	for i := 0; i < len(vectorized); i++ {
		if used[i] {
			continue
		}
		seed := vectorized[i]
		used[i] = true
		cluster := []*types.MemoryRecord{seed}
		for j := 0; j < len(vectorized); j++ {
			if i == j || used[j] {
				continue
			}
			cand := vectorized[j]
			cos := types.CosineSimilarity(seed.Vector, cand.Vector)
			if float64(cos) >= threshold {
				cluster = append(cluster, cand)
				used[j] = true
				if max > 0 && len(cluster) >= max {
					break
				}
			}
		}
		clusters = append(clusters, cluster)
	}
	return clusters
}

// resolveClusterer maps a ConsolidateOptions to a clustering function. A custom
// Clusterer overrides the built-in greedy algorithm; MaxClusterSize is applied
// as a post-pass to whatever clustering function is in effect (so it guards
// custom clusterers too). A max <= 0 means unlimited.
func resolveClusterer(opts ConsolidateOptions) func(recs []*types.MemoryRecord, threshold float64) [][]*types.MemoryRecord {
	max := opts.MaxClusterSize
	base := opts.Clusterer
	applyMax := func(clusters [][]*types.MemoryRecord) [][]*types.MemoryRecord {
		if max <= 0 {
			return clusters
		}
		for i := range clusters {
			if len(clusters[i]) > max {
				clusters[i] = clusters[i][:max]
			}
		}
		return clusters
	}

	if base != nil {
		if max <= 0 {
			return base
		}
		return func(recs []*types.MemoryRecord, threshold float64) [][]*types.MemoryRecord {
			return applyMax(base(recs, threshold))
		}
	}
	return func(recs []*types.MemoryRecord, threshold float64) [][]*types.MemoryRecord {
		return GreedySeedClusterer(recs, threshold, max)
	}
}

// dedupeClusters drops duplicate record occurrences across clusters: a record
// whose ID appears in more than one cluster is kept only in the first cluster
// that contains it. It also drops empty clusters.
func dedupeClusters(clusters [][]*types.MemoryRecord) [][]*types.MemoryRecord {
	seen := make(map[string]bool)
	var out [][]*types.MemoryRecord
	for _, cl := range clusters {
		var kept []*types.MemoryRecord
		for _, m := range cl {
			if seen[m.ID] {
				continue
			}
			seen[m.ID] = true
			kept = append(kept, m)
		}
		if len(kept) > 0 {
			out = append(out, kept)
		}
	}
	return out
}

// mergeContentsWith concatenates the main memory's content with each sub-memory's
// content into a single consolidated string, honoring the opts separator and
// dedup toggle, or delegating entirely to a custom ContentMerger when set.
func mergeContentsWith(main *types.MemoryRecord, subs []*types.MemoryRecord, opts ConsolidateOptions) string {
	if opts.ContentMerger != nil {
		subContents := make([]string, 0, len(subs))
		for _, sub := range subs {
			subContents = append(subContents, sub.Content)
		}
		return opts.ContentMerger(main.Content, subContents)
	}

	dedup := opts.Deduplicate == nil || *opts.Deduplicate
	seen := make(map[string]bool)
	parts := make([]string, 0, 1+len(subs))
	add := func(c string) {
		c = strings.TrimSpace(c)
		if c == "" {
			return
		}
		if dedup && seen[c] {
			return
		}
		seen[c] = true
		parts = append(parts, c)
	}
	add(main.Content)
	for _, sub := range subs {
		add(sub.Content)
	}
	return strings.Join(parts, opts.MergeSeparator)
}

// mergeContents returns mergeContentsWith using default opts (existing behavior).
func mergeContents(main *types.MemoryRecord, subs []*types.MemoryRecord) string {
	return mergeContentsWith(main, subs, ConsolidateOptions{})
}

// mergeMetadataWith unions the main memory's metadata with each sub-memory's
// metadata; keys already present on the main memory win, and the result is
// tagged consolidated:true. The sub-memories' merged_into links are deliberately
// excluded so a main memory never inherits a link that claims it is a sub-memory
// of one of its own members (which would create a cycle). A custom
// MetadataMerger overrides all of this.
func mergeMetadataWith(main *types.MemoryRecord, subs []*types.MemoryRecord, opts ConsolidateOptions) map[string]any {
	if opts.MetadataMerger != nil {
		return opts.MetadataMerger([]*types.MemoryRecord{main}, subs)
	}

	out := make(map[string]any)
	for k, v := range main.Metadata {
		out[k] = v
	}
	for _, sub := range subs {
		for k, v := range sub.Metadata {
			if k == "merged_into" {
				continue
			}
			if _, exists := out[k]; !exists {
				out[k] = v
			}
		}
	}
	out["consolidated"] = true
	return out
}

// mergeMetadata returns mergeMetadataWith using default opts (existing behavior).
func mergeMetadata(main *types.MemoryRecord, subs []*types.MemoryRecord) map[string]any {
	return mergeMetadataWith(main, subs, ConsolidateOptions{})
}

// existingMergedFrom returns the merged_from list recorded in a memory's
// metadata, or nil. The list may be held as []string (in-memory path) or as
// []any (after a JSON round-trip through the store, where each element is a
// string) — both shapes are accepted.
func existingMergedFrom(meta map[string]any) []string {
	v, ok := meta["merged_from"]
	if !ok {
		return nil
	}
	switch list := v.(type) {
	case []string:
		return list
	case []any:
		out := make([]string, 0, len(list))
		for _, e := range list {
			if id, ok := e.(string); ok {
				out = append(out, id)
			}
		}
		return out
	default:
		return nil
	}
}

// appendMergedFrom returns base with additions appended, order-preserving and
// deduplicated.
func appendMergedFrom(base, additions []string) []string {
	seen := make(map[string]bool, len(base)+len(additions))
	out := make([]string, 0, len(base)+len(additions))
	for _, id := range base {
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, id := range additions {
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// mergedIntoID returns the parent memory ID when a memory was a sub-memory of a
// consolidation.
func mergedIntoID(meta map[string]any) (string, bool) {
	v, ok := meta["merged_into"]
	if !ok {
		return "", false
	}
	id, ok := v.(string)
	return id, id != "" && ok
}

// ConsolidationTrace returns the transitive consolidation chain from memoryID.
// Root is the top-most memory that nothing else merged_into; Members are every
// memory transitively absorbed beneath it. Querying the root or any of its
// members resolves to the same full chain. It returns (nil, nil) for a
// standalone memory, or when memoryID does not exist.
func (s *Service) ConsolidationTrace(ctx context.Context, memoryID string) (*ConsolidationTraceResult, error) {
	cur, err := s.db.GetMemory(memoryID)
	if err != nil {
		if errors.Is(err, types.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}

	// Climb merged_into links up to the root, guarding against cycles.
	root := cur
	visitedUp := map[string]bool{memoryID: true}
	for {
		parentID, ok := mergedIntoID(root.Metadata)
		if !ok || visitedUp[parentID] {
			break
		}
		parent, err := s.db.GetMemory(parentID)
		if err != nil {
			break
		}
		visitedUp[parentID] = true
		root = parent
	}

	// A standalone memory (root with no absorbed members).
	if root.ID == memoryID && len(existingMergedFrom(root.Metadata)) == 0 {
		return &ConsolidationTraceResult{Root: root}, nil
	}

	// BFS over merged_from to collect all transitively absorbed members.
	var members []*types.MemoryRecord
	seen := map[string]bool{root.ID: true}
	queue := append([]string{}, existingMergedFrom(root.Metadata)...)
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		m, err := s.db.GetMemory(id)
		if err != nil {
			continue // hard-merged and deleted; its ID stays in provenance
		}
		members = append(members, m)
		queue = append(queue, existingMergedFrom(m.Metadata)...)
	}

	return &ConsolidationTraceResult{Root: root, Members: members}, nil
}

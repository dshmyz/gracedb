# Advanced Memory: Consumer Integration Guide

> Applies to: this guide covers every public API of the advanced memory system (memory strength model, consolidation, layered wake-up, index persistence). 中文版见 [advanced-memory.md](advanced-memory.md).

The advanced memory capabilities are built on a **unified memory strength model**: each memory computes a live `[0,1]` strength score from its importance, how many times it was revisited, and the elapsed time since the last access. That score drives forgetting, archival, consolidation, wake-up ordering, and retrieval ranking.

---

## 1. Quick wiring

gracedb's `DB` facade fully implements `memoryflow.DBInterface`, so you can **pass `db` straight to `memoryflow.New`** to get every memory-workflow capability (no extra wrapper needed).

```go
import (
    gdb "github.com/dshmyz/gracedb"
    "github.com/dshmyz/gracedb/pkg/memoryflow"
)

db, _ := gdb.Open("./data", gdb.WithEmbedder(myEmbedder))

// Memory workflow service: consolidation, trace-back, layered wake-up.
svc := memoryflow.New(db, nil, nil)
```

- First arg `DBInterface` — pass `db`.
- Second arg `QueryPlanner` (`nil` → default `DefaultQueryPlanner`).
- Third arg `SessionExtractor` (`nil` → default empty extractor; pass `nil` to skip knowledge promotion).

---

## 2. Tuning the memory strength curve (forgetting speed)

Strength = base (importance) × familiarity (times revisited) × exponential decay. The default half-life is **7 days**; tune it to your business with a functional option.

```go
db, _ := gdb.Open("./data",
    gdb.WithMemoryStrengthConfig(&types.StrengthConfig{
        DecayHalfLife:    24 * time.Hour, // forget fast: 1 day; default 7 days
        BaseMin:          0.4,            // zero-importance baseline (default 0.4)
        AccessSaturation: 3.0,            // familiarity saturation (default 3.0); larger = harder to "stick"
    }),
)
```

**Precedence (highest first):**

| Priority | Source | Notes |
|----------|--------|-------|
| 1 | `MemoryRecord.DecayHalfLife` | per-record override; >0 ignores the rest |
| 2 | `WithMemoryStrengthConfig` (DB-level) | the whole DB's default curve |
| 3 | built-in defaults | `MemoryStrengthDecayHalfLife` etc. |

**Runtime hot-update** (no restart): forgetting speed is the kind of parameter you tune during operations, so you can swap the curve live and it takes effect on all subsequent recall/archival scoring immediately:

```go
db.SetMemoryStrengthConfig(&types.StrengthConfig{DecayHalfLife: 48 * time.Hour}) // slow forgetting
db.SetMemoryStrengthConfig(nil)                                                  // restore default curve
```

**Get a strength score** (for your own math or ordering):

```go
strength := rec.Strength(time.Now())             // default curve
strength = rec.StrengthWith(time.Now(), cfg)     // specified curve
```

---

## 3. Access accounting & weak-memory archival

> All three capabilities in this section (`TouchMemory`/`TouchMemories`/`ArchiveWeakMemories`) live on the **store layer** (`*store.BadgerStore`); they are not exposed on the `gracedb.DB` facade. Two ways to use them:
> 1. Hold a store handle at open time and call directly;
> 2. Wrap `db` in a `*store.BadgerStore`.

### 3.1 Record one "revisit" (review)

Each time a user really uses a memory (retrieved and adopted), call `TouchMemory` to increment `AccessCount` and refresh `LastAccessAt`, making the memory **stronger**. `TouchMemories` batches accounting (single transaction).

```go
// Use the memoryID (the bucket is resolved from the mem:idx: index; no
// need to pass the bucket explicitly)
err := store.TouchMemory("memory:user:user-1:diary", rec.ID)

// or in batch (just pass the memory ID array)
_ = store.TouchMemories([]string{"episode:abc:0", "episode:abc:1"})
```

> `bucketID` is determined by scope/user/namespace. Common: user domain `memory:user:<userID>:<namespace>`; session domain `memory:session:<sessionID>:<namespace>`.

### 3.2 Weak-memory archival (automatic "forgetting")

Archive old, low-strength memories (flag `Archived`; without `IncludeArchived` they no longer appear in normal retrieval). Idempotent — safe to run on a schedule.

**Facade shortcut (recommended)** — no need to assemble a bucketID yourself; `DB` exposes per-user-bucket archival directly:

```go
archived, err := db.ArchiveWeakMemoriesUser("user-1", "diary", store.ArchiveOptions{
    StrengthThreshold: 0.5,                 // strength < 0.5 counts as weak
    MaxIdle:           30 * 24 * time.Hour, // and idle for at least 30 days
})
// internally equivalent to store.ArchiveWeakMemories("memory:user:user-1:diary", opts)
```

**memoryflow auto-scheduling (recommended for routine upkeep)** — inject config via `WithArchive` and the `Service` runs a background timer that archives the listed buckets automatically:

```go
svc := memoryflow.New(db, nil, nil,
    memoryflow.WithArchive(memoryflow.AutoArchive{
        Enabled:  true,
        Interval: 30 * time.Minute,          // tick interval (default 30 min)
        Buckets: []memoryflow.ArchiveTarget{
            {UserID: "user-1", Namespace: "diary"},  // explicitly list buckets to maintain
        },
        StrengthThreshold: 0.5,              // 0 = default
        MaxIdle:           30 * 24 * time.Hour,
    }),
    memoryflow.OnAutoArchive(func(count int, meta memoryflow.AutoArchiveMeta) {
        // each successful auto-archive: count = archived, meta = UserID/Namespace
    }),
    memoryflow.OnAutoArchiveError(func(err error, meta memoryflow.AutoArchiveMeta) {
        // auto-archive failure (swallowed, never fails the caller): err + bucket
    }),
)
defer svc.Close() // stop the background timer
```

> Semantics:
> - `WithArchive` only archives the buckets explicitly listed in `Buckets`; empty `Buckets` means no timer even with `Enabled=true` — to maintain "all buckets that actually exist", enumerate them first with `svc.EnumMemoryBuckets()` (below).
> - `Enabled=false` (zero value) starts no timer — manual only; manual `svc.ArchiveWeakMemories(ctx, userID, namespace, opts)` always works.
> - Failures are never returned to the caller — only surfaced via `OnAutoArchiveError`; with no callback they are silently ignored.

> **Who runs it / when**: this background timer is created synchronously by the library at `memoryflow.New(..., WithArchive(cfg))` (WithArchive triggers the internal `startAutoArchive`), and driven by a library-owned goroutine on a `time.Ticker` (default `Interval` 30 min), archiving each bucket in `Buckets` per tick — **the caller needs no goroutine/ticker of its own**. It only starts when `Enabled` + non-empty `Buckets` + a db implementing `MemoryArchiver` are all satisfied; otherwise it degrades to manual-only. `svc.Close()` cancels its ctx and stops the ticker.

> **Enumerating all memory buckets**: the store maintains a `mem:idx:` reverse index of "memoryID → bucketID"; from it every bucket that currently holds memories can be enumerated (deduplicated across scopes/users/namespaces). Exposed on all three layers — facade, store, and memoryflow — in unspecified order:
>
> ```go
> buckets, err := svc.EnumMemoryBuckets() // memoryflow: ErrEnumeratorUnavailable when not implemented
> for _, b := range buckets {
>     // b looks like "memory:user:user-1:diary" — hand it straight to the store layer to archive/query
> }
> ```
>
> Complementary to the explicit bucket list: `EnumMemoryBuckets` answers "which buckets exist", `Buckets` answers "which I want to maintain" — a typical flow is to enumerate, pick the buckets to maintain into `Buckets` (or loop archiving manually).

**Low-level primitive** (store layer, when you don't need the facade/service):

```go
archived, err := store.ArchiveWeakMemories("memory:user:user-1:diary", store.ArchiveOptions{
    StrengthThreshold: 0.5,                       // strength < 0.5 counts as weak
    MaxIdle:           30 * 24 * time.Hour,       // and idle for at least 30 days
})
// returns how many memories changed archival state this run
```

**To pull archived memories back into results**: `MemorySearchRequest{..., IncludeArchived: true}`.

### 3.3 Precise metadata filtering on retrieval

Attach arbitrary `Metadata` (`map[string]any`, e.g. category/source/tags) when saving; filter retrieval with `MetadataFilter` under **AND** semantics — every filter key must equal the memory's own `Metadata` value to match. The empty-query list path applies it too.

```go
// Save with metadata
db.SaveMemory(types.MemorySaveRequest{
    UserID: "user-1", Namespace: "notes", Content: "The user likes cats",
    Metadata: map[string]any{"category": "preference", "source": "diary"},
})

// Search: recall only category=preference memories (can add source too)
resp, _ := db.SearchMemory(types.MemorySearchRequest{
    Query: "cat", UserID: "user-1", Namespace: "notes", TopK: 5,
    MetadataFilter: map[string]any{"category": "preference"},
})
```

> Numeric values are compared tolerantly across int/float, so `3` vs `3.0` after a JSON round-trip doesn't fail the equality match.

---

## 4. Memory consolidation + trace-back

Merge similar memories into one "main memory" to cut redundancy. Merging keys on **cosine similarity** and **strength** (default: highest-strength becomes the main memory). All four strategy families — main-memory selection, content/metadata merge, clustering, and auto-trigger — are parameterizable, with the original defaults preserved (**backward compatible**: pass zero values for defaults).

### 4.1 Basic use (defaults)

```go
res, err := svc.ConsolidateMemories(ctx, "user-1", "notes", memoryflow.ConsolidateOptions{
    SimilarityThreshold: 0.8,  // cosine-similarity threshold (default 0.8)
    MinClusterSize:      2,    // only merge when at least 2 (default 2)
    ReplaceOriginals:    false, // true=hard-delete sub-memories; false=keep but flag (default)
})
// res.Clusters / res.Merged / res.Removed
```

### 4.2 Main-memory selection strategy (`MainBy`)

Controls which member becomes the main memory. Values: `strength` (default, blended strength) / `importance` / `recency` (most recently updated) / `oldest` (earliest created) / `newest` (most recently created) / `custom` (custom selector).

```go
// Pick the main memory by importance
res, _ := svc.ConsolidateMemories(ctx, "u", "ns", memoryflow.ConsolidateOptions{
    SimilarityThreshold: 0.8, MinClusterSize: 2,
    ReplaceOriginals: true, MainBy: "importance",
})

// Custom: pick the shortest-content member as main
res, _ := svc.ConsolidateMemories(ctx, "u", "ns", memoryflow.ConsolidateOptions{
    SimilarityThreshold: 0.8, MinClusterSize: 2,
    MainBy: "custom",
    MainSelector: func(cluster []*types.MemoryRecord, now time.Time) *types.MemoryRecord {
        var best *types.MemoryRecord
        for _, m := range cluster {
            if best == nil || len(m.Content) < len(best.Content) { best = m }
        }
        return best
    },
})
```

An unknown `MainBy` falls back to `strength`; all built-in selectors break strength ties deterministically by memory ID.

### 4.3 Content & metadata merge strategy

```go
res, _ := svc.ConsolidateMemories(ctx, "u", "ns", memoryflow.ConsolidateOptions{
    SimilarityThreshold: 0.8, MinClusterSize: 2,
    Deduplicate:  boolPtr(true),  // dedupe (default true); false keeps duplicate fragments
    MergeSeparator: "\n",         // fragment separator (default " | ")
    ContentMerger: func(main string, subs []string) string { // fully custom content merge
        return main + " => " + strings.Join(subs, " + ")
    },
    MetadataMerger: func(main, subs []*types.MemoryRecord) map[string]any { // fully custom metadata merge
        out := map[string]any{}
        for _, m := range append([]*types.MemoryRecord{main[0]}, subs...) {
            for k, v := range m.Metadata { out[k] = v }
        }
        return out
    },
})
```

Defaults: content joined with `" | "` and deduped; metadata is main-wins, sub-memories overwrite, plus a `consolidated: true` marker.

### 4.4 Clustering / partitioning strategy

```go
res, _ := svc.ConsolidateMemories(ctx, "u", "ns", memoryflow.ConsolidateOptions{
    SimilarityThreshold: 0.8, MinClusterSize: 2,
    MaxClusterSize: 2, // merge at most 2 per cluster; leftover stays standalone (default 0=unlimited)
    Clusterer: func(recs []*types.MemoryRecord, threshold float64) [][]*types.MemoryRecord {
        // custom clusterer; MaxClusterSize still applies as a post-pass
        return [][]*types.MemoryRecord{recs}
    },
})
```

The default greedy seed clusterer keys on vector cosine similarity; `MaxClusterSize` still applies to a custom `Clusterer`.

### 4.5 Auto-trigger mechanism

Inject a default consolidation config into the `Service` via `WithConsolidation` and enable auto-trigger: writes (ingest/diary/close events) auto-consolidate when a threshold is reached, no manual call needed.

```go
svc := memoryflow.New(db, planner, extractor,
    memoryflow.WithConsolidation(memoryflow.ConsolidateOptions{
        SimilarityThreshold: 0.9, MinClusterSize: 2, ReplaceOriginals: true,
        Trigger: memoryflow.AutoTrigger{
            Enabled:  true,
            On:       []string{"ingest"}, // trigger events; empty + AfterWrites>0 = count-only mode
            AfterWrites: 10,              // trigger after 10 accumulated writes
        },
    }),
)
// IngestTranscript / AddDiaryEntry / CloseSession now auto-trigger consolidation
```

Auto-trigger semantics:
- `Enabled: false` (default) → never auto-consolidate.
- `On: []string{"ingest","diary","close"}` names events; fires when `AfterWrites` writes accumulate or an event hits.
- The same `scope:namespace` bucket won't re-consolidate within `1 minute` (throttle), so write bursts don't trigger a full cluster+merge each time.
- Auto-consolidation failures are swallowed and never affect the main write path (best-effort).

**Observability** — auto-consolidation is silent background work; two callbacks make "when it merged, how much, and whether an error was swallowed" visible:

```go
svc := memoryflow.New(db, planner, extractor,
    memoryflow.WithConsolidation(cfg),
    memoryflow.OnAutoConsolidate(func(r *memoryflow.AutoConsolidateResult) {
        // success: r.Result holds Clusters/Merged/Removed
        // r.Meta holds trigger source and UserID/Scope/Namespace
    }),
    memoryflow.OnAutoConsolidateError(func(err error, meta memoryflow.AutoConsolidateMeta) {
        // failure: err is the otherwise-swallowed error; meta is the trigger context
    }),
)
```

Callback semantics:
- The success callback receives the real `ConsolidateResult` and `AutoConsolidateMeta` (`Event`, `TriggerBy` = `event`/`after_writes`, `UserID/Scope/Namespace`).
- The error callback receives the otherwise-swallowed error — a merge failure still never fails the write path, it's only surfaced via the callback.
- Both fire synchronously outside the auto-trigger lock (don't trigger a blocking write from inside); unregistered (nil) leaves behavior identical to silent auto-consolidation.

### 4.6 Runtime hot-reload of the consolidation config

The consolidation config (threshold, main-memory strategy, merge strategy, auto-trigger) can be re-tuned at runtime, taking effect immediately on all subsequent merges (auto + manual), **concurrency-safe** (atomic replacement on an `atomic` pointer).

```go
// Replace the whole config atomically; nil disables auto-consolidation
// (manual ConsolidateMemories still takes an explicit per-call config)
svc.ReplaceConsolidationConfig(&memoryflow.ConsolidateOptions{
    SimilarityThreshold: 0.95, MinClusterSize: 2, ReplaceOriginals: true,
    MainBy: "importance",
    Trigger: memoryflow.AutoTrigger{Enabled: true, On: []string{"ingest"}},
})

// High-frequency granular setters — touch only the target field, keep the rest
svc.SetConsolidationThreshold(0.95)        // similarity threshold
svc.SetConsolidationMainBy("importance")   // main-memory selection strategy
svc.SetConsolidationTrigger(memoryflow.AutoTrigger{Enabled: true, On: []string{"diary"}}) // auto-trigger
```

Hot-reload semantics:
- `ReplaceConsolidationConfig(nil)` → disables auto-consolidation; manual `ConsolidateMemories` with an explicit config still merges.
- Granular setters touch only the target field; the rest (including a previously-set threshold/trigger) are preserved.
- Passing zero restores the default via the existing zero-value semantics (e.g. `SetConsolidationThreshold(0)` restores the default 0.8).
- Construct-time `WithConsolidation` is the initial value; a hot-reload setter wins (last write) and takes effect immediately.
- All setters have no failure path and are safe to call concurrently (`-race` clean).

**Bidirectional links preserved after merge** (important):
- Main memory records `merged_from: [subID...]` (lineage stays traceable even after hard-deleting subs).
- Sub-memories record `merged_into: mainID`.

**Trace-back** — given any memory (main or any sub), returns the whole consolidation chain:

```go
trace, err := svc.ConsolidationTrace(ctx, "episode:abc:0")
// trace.Root:   the chain's top main memory (nil = standalone memory)
// trace.Members: all absorbed members under the root (incl. multi-level grandchildren)
```

---

## 5. Layered wake-up (L0–L3) & context budget

`WakeUpLayers` assembles the context needed to "wake up" an AI assistant by density: L0 identity → L1 recent memories → L2 knowledge → L3 full splice. L1 memories are **sorted by strength** (strongest first).

```go
layers, err := svc.WakeUpLayers(ctx, memoryflow.WakeUpLayersRequest{
    Identity: "You are …（identity）",
    ContextBudget: 1200, // total char budget; >0 splits 40/30/30 across L1/L2/L3 for trimming
    Recall: memoryflow.RecallRequest{
        UserID:          "user-1",
        Namespace:       "notes",
        Scope:           types.MemoryScopeUser,
        TopKMemories:    20,
        TopKKnowledge:   5,
        DisableKnowledge: false,
    },
})

for _, l := range layers.Layers {
    fmt.Printf("[%s] %s\n%s\n", l.Level, l.Title, l.Text)
}
```

- `ContextBudget <= 0`: each layer outputs in full (legacy behavior); `> 0`: trim by share to keep the context from overflowing.
- `Recall` is returned as `layers.Recall`, holding the fused `Memories` and `Knowledge` (with explanation dimensions like `StrengthScore`).

---

## 6. FTS index rebuild (index healing)

When restoring from backup, or if the lexical index is corrupted, rebuild the inverted index from stored content (only the target collection/bucket — no impact on others):

```go
// Generic collections: rebuild the fts: inverted index by collection name
err := db.RebuildFTSIndex("notes_docs")

// Memory buckets: rebuild the independent mem:fts: index by bucketID
err := db.RebuildMemoryFTSIndex("memory:user:user-1:notes")
```

Also usable when you do lexical-only retrieval without vectors. Measured: a full rebuild of a 5000-doc collection ~0.66s, memory bucket ~1.06s (i7-9750H — see design doc `3.3`).

---

## 7. Full lifecycle example (best practice)

Weave the above into a "save → use → maintain" loop:

```go
// ① Open: custom forgetting curve
db, _ := gdb.Open("./data",
    gdb.WithEmbedder(myEmbedder),
    gdb.WithMemoryStrengthConfig(&types.StrengthConfig{DecayHalfLife: 48 * time.Hour}),
)
svc := memoryflow.New(db, nil, nil)
// store is the *store.BadgerStore handle held at open time (TouchMemories/archival live on the store layer)
var store *store.BadgerStore

// ② Save: write memories (diary or transcript)
rec, _ := db.SaveMemory(types.MemorySaveRequest{
    UserID: "user-1", Namespace: "notes", Content: "The user likes cats", Importance: 0.8,
})

// ③ Use: "revisit" each adopted memory on recall
hits, _ := db.SearchMemory(types.MemorySearchRequest{
    Query: "cat", UserID: "user-1", Namespace: "notes", TopK: 5,
})
var used []string
for _, h := range hits { used = append(used, h.Memory.ID) }
_ = store.TouchMemories(used) // account to strengthen (store layer)

// ④ Wake: assemble context (strength ordering + budget trimming)
layers, _ := svc.WakeUpLayers(ctx, memoryflow.WakeUpLayersRequest{ /* … */ })

// ⑤ Routine maintenance (can run in the background on a schedule):
//    a) Archive weak memories → reclaim, stop polluting recall
//    b) Consolidate similar memories → de-duplicate
//    c) Rebuild FTS when needed → self-heal
// ⑥ Trace-back: inspect any memory's lineage any time
trace, _ := svc.ConsolidationTrace(ctx, rec.ID)
```

---

## Related docs

- [Module guide modules.md](modules.md) — memoryflow / store package responsibilities
- [Design doc (memory system advancement)](superpowers/specs/2026-08-06-memory-system-advancement-design.md) — strength model & benchmark details
- [中文版接入指南](advanced-memory.md)

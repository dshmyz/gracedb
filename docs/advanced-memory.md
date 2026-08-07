# 记忆系统进阶：使用方接入指南

> 适用版本：本指南覆盖记忆系统进阶（记忆强度模型、提炼合并、分层唤醒、索引持久化）的全部对外 API。英文版见 [advanced-memory-en.md](advanced-memory-en.md)。

记忆系统的进阶能力建立在**统一的记忆强度模型**之上：每条记忆按重要性、被翻阅次数、距上次访问 elapsed 时间，实时计算出一个 `[0,1]` 的强度分，并据此驱动遗忘、归档、合并、唤醒排序与检索评分。

![](data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7)

---

## 1. 快速接线

gracedb 的 `DB` 门面完整实现了 `memoryflow.DBInterface`，因此**直接把它传给 `memoryflow.New`** 即可使用全部记忆工作流能力（无需再包一层）。

```go
import (
    gdb "github.com/dshmyz/gracedb"
    "github.com/dshmyz/gracedb/pkg/memoryflow"
)

db, _ := gdb.Open("./data", gdb.WithEmbedder(myEmbedder))

// 记忆工作流服务：合并、回溯、分层唤醒均通过它使用。
svc := memoryflow.New(db, nil, nil)
```

- 第一参数 `DBInterface`，传 `db` 即可。
- 第二参数 `QueryPlanner`（`nil` 用默认 `DefaultQueryPlanner`）。
- 第三参数 `SessionExtractor`（`nil` 用默认空提取器；传 `nil` 则不晋升知识）。

---

## 2. 配置记忆强度曲线（遗忘速度）

强度 = 基础分（重要性）× 熟悉度（翻阅次数）× 指数遗忘衰减。默认半衰期 **7 天**，可通过 functional option 调成适合你业务的遗忘速度。

```go
db, _ := gdb.Open("./data",
    gdb.WithMemoryStrengthConfig(&types.StrengthConfig{
        DecayHalfLife:    24 * time.Hour, // 想忘快：1 天；默认 7 天
        BaseMin:          0.4,            // 零重要性基线（默认 0.4）
        AccessSaturation: 3.0,            // 熟悉度饱和常数（默认 3.0），越大越难“记牢”
    }),
)
```

**优先级（从高到低）**：

| 优先级 | 来源 | 说明 |
|--------|------|------|
| 1 | `MemoryRecord.DecayHalfLife` | 单条记忆级覆盖，>0 时忽略其他 |
| 2 | `WithMemoryStrengthConfig`（DB 级） | 整个 DB 的默认曲线 |
| 3 | 内置默认常量 | `MemoryStrengthDecayHalfLife` 等 |

**运行时热更新**（无需重启）：遗忘速度是典型的"运营期才想调"的参数，可直接在运行中换曲线，立即对后续召回/归档评分生效：

```go
db.SetMemoryStrengthConfig(&types.StrengthConfig{DecayHalfLife: 48 * time.Hour}) // 调慢遗忘
db.SetMemoryStrengthConfig(nil)                                                  // 恢复默认曲线
```

**拿强度分**（自行计算或做排序）：

```go
strength := rec.Strength(time.Now())             // 用默认曲线
strength = rec.StrengthWith(time.Now(), cfg)     // 用指定曲线
```

---

## 3. 访问记账与弱记忆归档

> 本节三个能力（`TouchMemory`/`TouchMemories`/`ArchiveWeakMemories`）位于 **store 层**（`*store.BadgerStore`），`gracedb.DB` 门面未暴露。使用方式二选一：
> 1. 打开时持有 store 句柄（`Open` 的 store 实例）直接调用；
> 2. 在 `db` 之上包一层 `*store.BadgerStore`。

### 3.1 记录一次"翻阅"（复习）

每次用户真正用到某条记忆（召回并采纳），调用 `TouchMemory` 会递增 `AccessCount` 并刷新 `LastAccessAt`，让这条记忆**变强**。`TouchMemories` 批量记账（单事务）。

```go
// 用 memoryID 即可（bucket 由 mem:idx: 索引反查，无需显式传 bucket）
err := store.TouchMemory("memory:user:user-1:diary", rec.ID)

// 或批量（直接传 memory ID 数组）
_ = store.TouchMemories([]string{"episode:abc:0", "episode:abc:1"})
```

> `bucketID` 由 scope/user/namespace 决定。常见：user 域 `memory:user:<userID>:<namespace>`；session 域 `memory:session:<sessionID>:<namespace>`。

### 3.2 弱记忆归档（自动"遗忘"）

对老化且强度低的记忆做**归档**（标记 `Archived`，不开 `IncludeArchived` 时普通检索不再返回）。幂等，可定时跑。

**门面快捷方式（推荐）** —— 不用自行拼 bucketID，`DB` 直接暴露按用户桶归档：

```go
archived, err := db.ArchiveWeakMemoriesUser("user-1", "diary", store.ArchiveOptions{
    StrengthThreshold: 0.5,                 // 强度 < 0.5 视为弱
    MaxIdle:           30 * 24 * time.Hour, // 且至少 30 天未被访问
})
// 内部等价于 store.ArchiveWeakMemories("memory:user:user-1:diary", opts)
```

**memoryflow 自动调度（推荐用于定期养护）** —— 通过 `WithArchive` 注入配置，`Service` 在后台起一个定时器，对显式列出的桶自动归档，无需手动调用：

```go
svc := memoryflow.New(db, nil, nil,
    memoryflow.WithArchive(memoryflow.AutoArchive{
        Enabled:  true,
        Interval: 30 * time.Minute,          // 定时 tick 间隔（默认 30 分钟）
        Buckets: []memoryflow.ArchiveTarget{
            {UserID: "user-1", Namespace: "diary"},  // 显式列出要养护的桶
        },
        StrengthThreshold: 0.5,              // 0 = 默认
        MaxIdle:           30 * 24 * time.Hour,
    }),
    memoryflow.OnAutoArchive(func(count int, meta memoryflow.AutoArchiveMeta) {
        // 每次自动归档成功：count = 归档条数，meta 含 UserID/Namespace
    }),
    memoryflow.OnAutoArchiveError(func(err error, meta memoryflow.AutoArchiveMeta) {
        // 自动归档失败（被吞掉，不崩主路径）：err + 桶上下文
    }),
)
defer svc.Close() // 停掉后台定时器
```

> 语义：
> - `WithArchive` 只对 `Buckets` 显式列出的桶自动归档；`Buckets` 为空即使 `Enabled=true` 也不定时——若想对"实际存在的所有桶"统一养护，先用 `svc.EnumMemoryBuckets()` 枚举（见下）。
> - `Enabled=false`（零值）不启动定时器，仅手动；手动 `svc.ArchiveWeakMemories(ctx, userID, namespace, opts)` 始终可用。
> - 失败不抛给调用方，仅通过 `OnAutoArchiveError` 回调可见；未注册回调则静默忽略。

> **谁执行 / 何时执行**：这个后台定时器由 **库** 在 `memoryflow.New(..., WithArchive(cfg))` 这一行同步创建（`WithArchive` 触发了内部 `startAutoArchive`），并由库自己的 goroutine 驱动 `time.Ticker`（默认 `Interval` 30 分钟），到点遍历 `Buckets` 逐个归档——**调用方无需自建任何 goroutine/ticker**。它只在 `Enabled` + `Buckets` 非空 + `db` 实现了 `MemoryArchiver` 三者同时满足时才启动；否则退化为纯手动。`svc.Close()` 会取消它的 ctx 停止 ticker。

> **枚举所有记忆桶**：存储层用 `mem:idx:` 反查索引维护"memoryID → bucketID"，据此可枚举当前实际持有记忆的桶（跨 scope/user/namespace 去重）。门面、store、memoryflow 三层均暴露，顺序不定：
>
> ```go
> buckets, err := svc.EnumMemoryBuckets() // memoryflow：未实现时返回 ErrEnumeratorUnavailable
> for _, b := range buckets {
>     // b 形如 "memory:user:user-1:diary"，可直接交给 store 层归档/检索
> }
> ```
>
> 与"显式列桶"互补：`EnumMemoryBuckets` 回答"现在有哪些桶"，`Buckets` 回答"我要养护哪些"——典型做法是先枚举、再筛选要养护的桶写入 `Buckets`（或循环手动归档）。

**底层原语**（store 层，无需门面/服务时直接用）：

```go
archived, err := store.ArchiveWeakMemories("memory:user:user-1:diary", store.ArchiveOptions{
    StrengthThreshold: 0.5,                       // 强度 < 0.5 视为弱
    MaxIdle:           30 * 24 * time.Hour,       // 且至少 30 天未被访问
})
// 返回本次发生归档状态变化的条数
```

**检索时想找回归档记忆**：`MemorySearchRequest{..., IncludeArchived: true}`。

### 3.3 检索时按元数据精确过滤

写记忆时可附任意 `Metadata`（`map[string]any`，如分类/来源/标签）；检索时用 `MetadataFilter` 按 **AND** 语义精确过滤——每个 filter 键都必须与记忆自身的 `Metadata` 匹配相等才命中。空查询列表路径同样生效。

```go
// 记：附带元数据
db.SaveMemory(types.MemorySaveRequest{
    UserID: "user-1", Namespace: "notes", Content: "用户喜欢猫咪",
    Metadata: map[string]any{"category": "preference", "source": "diary"},
})

// 查：只召回 category=preference 的记忆（可叠加来源）
resp, _ := db.SearchMemory(types.MemorySearchRequest{
    Query: "cat", UserID: "user-1", Namespace: "notes", TopK: 5,
    MetadataFilter: map[string]any{"category": "preference"},
})
```

> 数值型值（int/float）比较时做类型宽容处理，存储经 JSON 往返后不会因 `3` vs `3.0` 误判不等。

---

## 4. 记忆提炼 / 合并 + 回溯

把相似记忆合并成一条"主记忆"，减少冗余。合并依据**向量余弦相似度**与**强度**（默认强度最高的为主记忆）。所有主记忆选择、内容/元数据合并、聚类、自动触发四类策略均可参数化，保持原有默认行为不变（**向后兼容**，传零值即默认）。

### 4.1 基本用法（默认行为）

```go
res, err := svc.ConsolidateMemories(ctx, "user-1", "notes", memoryflow.ConsolidateOptions{
    SimilarityThreshold: 0.8,  // 余弦相似度阈值（默认 0.8）
    MinClusterSize:      2,    // 至少 2 条才合并（默认 2）
    ReplaceOriginals:    false, // true=硬删子记忆；false=保留但标记（默认）
})
// res.Clusters / res.Merged / res.Removed
```

### 4.2 主记忆选择策略（`MainBy`）

控制"哪条当主记忆"。取值：`strength`（默认，混合强度）/ `importance`（重要性）/ `recency`（更新更近）/ `oldest`（创建更早）/ `newest`（创建更新）/ `custom`（自定义选择器）。

```go
// 按重要性选主记忆
res, _ := svc.ConsolidateMemories(ctx, "u", "ns", memoryflow.ConsolidateOptions{
    SimilarityThreshold: 0.8, MinClusterSize: 2,
    ReplaceOriginals: true, MainBy: "importance",
})

// 自定义：选内容最短的当主记忆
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

未知的 `MainBy` 自动回退到 `strength`；所有内置选择器在强度并列时用记忆 ID 作确定性决胜。

### 4.3 内容与元数据合并策略

```go
res, _ := svc.ConsolidateMemories(ctx, "u", "ns", memoryflow.ConsolidateOptions{
    SimilarityThreshold: 0.8, MinClusterSize: 2,
    Deduplicate:  boolPtr(true),  // 去重（默认 true）；false 保留重复片段
    MergeSeparator: "\n",         // 片段分隔符（默认 " | "）
    ContentMerger: func(main string, subs []string) string { // 完全自定义内容合并
        return main + " => " + strings.Join(subs, " + ")
    },
    MetadataMerger: func(main, subs []*types.MemoryRecord) map[string]any { // 完全自定义元数据合并
        out := map[string]any{}
        for _, m := range append([]*types.MemoryRecord{main[0]}, subs...) {
            for k, v := range m.Metadata { out[k] = v }
        }
        return out
    },
})
```

默认行为：内容以 `" | "` 拼接并去重；元数据主记忆优先、被子记忆覆盖 `consolidated: true` 标记。

### 4.4 聚类与分簇策略

```go
res, _ := svc.ConsolidateMemories(ctx, "u", "ns", memoryflow.ConsolidateOptions{
    SimilarityThreshold: 0.8, MinClusterSize: 2,
    MaxClusterSize: 2, // 每簇最多合并 2 条，超出留下独立（默认 0=不限）
    Clusterer: func(recs []*types.MemoryRecord, threshold float64) [][]*types.MemoryRecord {
        // 自定义分簇器；MaxClusterSize 仍会作为后处理裁剪
        return [][]*types.MemoryRecord{recs}
    },
})
```

默认贪心种子聚类基于向量余弦相似度；自定义 `Clusterer` 时 `MaxClusterSize` 仍生效。

### 4.5 自动触发机制

通过 `WithConsolidation` 把默认合并配置注入 `Service`，并开启自动触发：写入（ingest/diary/close）事件到达阈值时自动合并，无需手动调用。

```go
svc := memoryflow.New(db, planner, extractor,
    memoryflow.WithConsolidation(memoryflow.ConsolidateOptions{
        SimilarityThreshold: 0.9, MinClusterSize: 2, ReplaceOriginals: true,
        Trigger: memoryflow.AutoTrigger{
            Enabled:  true,
            On:       []string{"ingest"}, // 触发事件；空 + AfterWrites>0 = 纯计数模式
            AfterWrites: 10,              // 累计写满 10 次后触发
        },
    }),
)
// 之后 IngestTranscript / AddDiaryEntry / CloseSession 会自动触发合并
```

自动触发语义：
- `Enabled: false`（默认）→ 永不自动合并。
- `On: []string{"ingest","diary","close"}` 指定事件；写满 `AfterWrites` 次或事件命中即触发。
- 同一 `scope:namespace` 桶在 `1 分钟` 内不重复合并（节流），避免写突发触发全量合并。
- 自动合并失败被吞掉，不影响主写入路径（尽力而为）。

**可观测性**——自动合并是静默后台行为，可用两个回调让"何时合并、合并了几条、是否被吞错了"变得可见：

```go
svc := memoryflow.New(db, planner, extractor,
    memoryflow.WithConsolidation(cfg),
    memoryflow.OnAutoConsolidate(func(r *memoryflow.AutoConsolidateResult) {
        // 合并成功：r.Result 含 Clusters/Merged/Removed
        // r.Meta 含触发来源与 UserID/Scope/Namespace
    }),
    memoryflow.OnAutoConsolidateError(func(err error, meta memoryflow.AutoConsolidateMeta) {
        // 合并失败：err 是本被吞掉的错误；meta 含触发上下文
    }),
)
```

回调语义：
- 成功回调收到实际 `ConsolidateResult` 与 `AutoConsolidateMeta`（`Event` 触发事件、`TriggerBy` 触发来源 `event`/`after_writes`、`UserID/Scope/Namespace`）。
- 失败回调收到本被吞掉的错误——合并失败依然**不抛给写路径**，仅通过回调可见。
- 两者都在自动触发锁**之外同步调用**（回调内勿再触发阻塞性写）；未注册（nil）时行为与无声自动合并完全一致。

### 4.6 合并配置运行时热更新

合并配置（阈值、主记忆策略、合并策略、自动触发）在运行中可即时调整，立即生效于后续所有合并（自动 + 手动），**并发安全**（原子替换，基于 `atomic` 指针）。

```go
// 整体替换整个配置；nil 禁用自动合并（手动仍可传 per-call config）
svc.ReplaceConsolidationConfig(&memoryflow.ConsolidateOptions{
    SimilarityThreshold: 0.95, MinClusterSize: 2, ReplaceOriginals: true,
    MainBy: "importance",
    Trigger: memoryflow.AutoTrigger{Enabled: true, On: []string{"ingest"}},
})

// 高频细粒度 setter——只改目标字段，保留其余
svc.SetConsolidationThreshold(0.95)        // 改相似度阈值
svc.SetConsolidationMainBy("importance")   // 改主记忆选择策略
svc.SetConsolidationTrigger(memoryflow.AutoTrigger{Enabled: true, On: []string{"diary"}}) // 改自动触发
```

热更新语义：
- `ReplaceConsolidationConfig(nil)` → 禁用自动合并；手动 `ConsolidateMemories` 显式传配置仍可合并。
- 细粒度 setter 只改目标字段，其余（含已设阈值/触发）保持不变。
- 传零值按既有"零值=默认"语义兜底（如 `SetConsolidationThreshold(0)` 恢复默认阈值 0.8）。
- 构造期 `WithConsolidation` 是初始值；热更新 setter 后写者胜、立即生效。
- 所有 setter 无失败路径、可并发调用（`-race` 安全）。

**合并后保留的双向链接**（重要）：
- 主记忆记录 `merged_from: [subID...]`（来源可追溯，即使硬删子记忆）。
- 子记忆记录 `merged_into: mainID`。

**回溯查询**——给定任意一条记忆（主记忆或其任一子记忆），返回整条合并链：

```go
trace, err := svc.ConsolidationTrace(ctx, "episode:abc:0")
// trace.Root:   链顶层的主记忆（nil 表示独立记忆）
// trace.Members:根下所有被吸收成员（含多级合并的孙级）
```

---

## 5. 分层唤醒（L0–L3）与上下文预算

`WakeUpLayers` 把需要"叫醒"一个 AI 助手的上下文按密度分层组装：L0 身份 → L1 近期记忆 → L2 知识 → L3 全量拼接。L1 记忆**按强度排序**（最强优先）。

```go
layers, err := svc.WakeUpLayers(ctx, memoryflow.WakeUpLayersRequest{
    Identity: "你是……（身份设定）",
    ContextBudget: 1200, // 总字符预算；>0 时按 40/30/30 分给 L1/L2/L3 裁剪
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

- `ContextBudget <= 0`：各层全量输出（旧行为）；`> 0`：按份额裁剪，避免上下文爆仓。
- `Recall` 返回 `layers.Recall`，内含融合的 `Memories` 与 `Knowledge`（带 `StrengthScore` 等解释维度）。

---

## 6. FTS 索引重建（索引自愈）

若从备份恢复、或索引损坏导致词法检索失效，可从已存内容**重建倒排索引**（只重建目标集合/桶，不影响他人）：

```go
// 通用集合：按 collection 名重建 fts: 倒排索引
err := db.RebuildFTSIndex("notes_docs")

// 记忆桶：按 bucketID 重建独立的 mem:fts: 索引
err := db.RebuildMemoryFTSIndex("memory:user:user-1:notes")
```

无向量、仅做词法检索的场景也可用。实测：5000 条文档集合约 0.66s、记忆桶约 1.06s 全量重建（i7-9750H，见设计文档 `3.3`）。

---

## 7. 完整生命周期示例（最佳实践）

把上述串成一个"记 → 用 → 保养"的闭环：

```go
// ① 打开：自定义遗忘曲线
db, _ := gdb.Open("./data",
    gdb.WithEmbedder(myEmbedder),
    gdb.WithMemoryStrengthConfig(&types.StrengthConfig{DecayHalfLife: 48 * time.Hour}),
)
svc := memoryflow.New(db, nil, nil)
// store 为打开时持有的 *store.BadgerStore 句柄（TouchMemories/归档在 store 层）
var store *store.BadgerStore

// ② 记：写入记忆（diary 或 transcript）
rec, _ := db.SaveMemory(types.MemorySaveRequest{
    UserID: "user-1", Namespace: "notes", Content: "用户喜欢猫咪", Importance: 0.8,
})

// ③ 用：召回时对被采纳的记忆"翻阅"一次
hits, _ := db.SearchMemory(types.MemorySearchRequest{
    Query: "cat", UserID: "user-1", Namespace: "notes", TopK: 5,
})
var used []string
for _, h := range hits { used = append(used, h.Memory.ID) }
_ = store.TouchMemories(used) // 记账强化（store 层）

// ④ 唤醒：组装上下文（强度排序 + 预算裁剪）
layers, _ := svc.WakeUpLayers(ctx, memoryflow.WakeUpLayersRequest{ /* … */ })

// ⑤ 定期保养（可后台定时）：
//    a) 归档弱记忆   → 回收、不再干扰召回
//    b) 合并相似记忆 → 去冗余
//    c) 需要时可重建 FTS 自愈
// ⑥ 回溯：随时查某条记忆的来源链
trace, _ := svc.ConsolidationTrace(ctx, rec.ID)
```

---

## 相关文档

- [模块指南 modules.md](modules.md) — memoryflow / store 包职责
- [设计文档（记忆系统进阶）](superpowers/specs/2026-08-06-memory-system-advancement-design.md) — 强度模型与基准细节
- [英文版接入指南](advanced-memory-en.md)

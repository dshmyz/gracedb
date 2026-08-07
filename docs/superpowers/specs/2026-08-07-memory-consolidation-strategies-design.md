# 记忆提炼/合并策略参数化 —— 设计文档

日期:2026-08-07
状态:已批准

## 背景与目标

`pkg/memoryflow` 的 `ConsolidateMemories` 提供了"把相似记忆合并"的提炼能力,但合并过程中的关键决策全部**硬编码**:

- **合并方向/主记忆选择**:固定取簇内 `Strength(now)` 最高者为主记忆(`consolidate.go:115-117`)。
- **内容/元数据合并**:`mergeContents` 硬编码 `strings.Join(parts, " | ")` + 去重;`mergeMetadata` 硬编码 main-wins + 写死 `consolidated:true`。
- **自动触发**:`ConsolidateMemories` 只能手动调用,`Service` 完全不知道它,无法自动化。
- **聚类/分簇**:固定 greedy seed 单簇吸收,无簇大小上限,一个 seed 可能吸收整个 bucket。

本设计将这四个维度参数化,并提供**可选自动触发**,同时保持向后兼容。

### 约束

- `ConsolidateMemories(ctx, userID, ns, opts)` 签名不变;新字段零值 = 现行为。
- `New()` 不传新选项时 `Service.consol == nil`,自动触发关闭,现有调用方不受影响。
- 遵循既有 `WithPromotionPolicy`/`WithRecallStrategy` 的 functional-option 注入先例。
- 全部测试用标准库 `testing`,TDD 真实跑通。

## 架构落点

`Service` 新增可空字段 `consol *ConsolidateOptions`,由 `WithConsolidation(ConsolidateOptions)` 注入。`ConsolidateMemories` 开头用 `mergeConsolidationConfig(s.consol, opts)` 合并:**Service 配置作默认,调用方显式参数优先**。自动触发在 `IngestTranscript`/`CloseSession`/`AddDiaryEntry` 末尾挂钩。

```
Service
├── db / planner / extractor / policy / strategy   (既有)
└── consol *ConsolidateOptions                     (新增, WithConsolidation)
       └─ ConsolidateMemories(ctx, userID, ns, opts)  ← 启动时 mergeConsolidationConfig
             ├─ MainBy / MainSelector           → 维度1: 主记忆选择
             ├─ MergeSeparator / Deduplicate /
             │  ContentMerger / MetadataMerger  → 维度2: 合并策略
             ├─ Trigger(AutoTrigger)            → 维度3: 自动触发
             └─ MaxClusterSize / Clusterer      → 维度4: 聚类策略
       自动触发挂点: IngestTranscript / CloseSession / AddDiaryEntry
```

## 维度 1:合并方向 / 主记忆选择

`ConsolidateOptions` 新增:

```go
// MainBy selects which cluster member becomes the main memory.
// "" 或 "strength" = 最高 Strength(默认);
// 其余: "importance" | "recency" | "oldest" | "newest" | "custom"
MainBy string

// MainSelector 当 MainBy == "custom" 时用于挑选主记忆。
// 可选;默认用 SelectByStrength。
MainSelector func(cluster []*types.MemoryRecord, now time.Time) *types.MemoryRecord
```

内置 5 个选择器(排序稳定,ID 为 tiebreaker 保证确定性):

- `SelectByStrength`(默认,现行为)
- `SelectByImportance`
- `SelectByRecency`(最新 `UpdatedAt`)
- `SelectByOldest`
- `SelectByNewest`

**取舍**:主记忆选择是标量枚举型决策,用枚举更易配置、可 JSON 化;`MainSelector` 函数作自定义逃生门。

## 维度 2:内容与元数据合并策略

`ConsolidateOptions` 新增标量与函数两轨:

```go
// MergeSeparator 拼接内容片段的分隔符,默认 " | "。
MergeSeparator string

// Deduplicate 为 true(默认)时合并时丢弃重复内容片段。
Deduplicate bool

// ContentMerger 若设置,完全覆写内容合并 (main, subs) -> merged。
// 默认走内置 join+去重。
ContentMerger func(main string, subContents []string) string

// MetadataMerger 若设置,覆写元数据合并;默认 main-wins + consolidated:true
// + 排除 merged_into。
MetadataMerger func(main, subs *types.MemoryRecord) map[string]any
```

**取舍**:标量参数覆盖 95% 常见需求且可 JSON 化;函数形参与 `ContentMerger`/`MetadataMerger` 覆盖定制合并(如 LLM 摘要合并)的高级场景。

## 维度 3:自动触发机制

`ConsolidateOptions` 新增:

```go
// Trigger 开启自动合并。零值(或 Enabled=false)关闭自动触发。
Trigger AutoTrigger
```

```go
type AutoTrigger struct {
    // Enabled 是否开启自动合并。
    Enabled bool
    // On 列出触发合并的事件:
    //   "ingest"    — IngestTranscript 之后(情节记忆)
    //   "close"     — CloseSession 之后
    //   "diary"     — AddDiaryEntry 之后
    // 空 = 三者全部。
    On []string
    // AfterWrites 为累计写入 N 条记忆后自动触发一次合并。0 = 不用写计数触发。
    AfterWrites int
}
```

实现:`Service` 增加`pendingWrites uint64` 计数与 `lastConsolidation map[string]time.Time`(按 `scope:namespace` 节流)。`maybeAutoConsolidate(ctx, scope, ns)` 在触发事件时被调用:

```go
func (s *Service) maybeAutoConsolidate(ctx context.Context, userID, scope, ns string) {
    if s.consol == nil || s.consol.Trigger.Enabled == false { return }
    if !triggerFires(s.consol.Trigger, s.pendingWrites, s.lastConsolidation[scope+":"+ns]) { return }
    // 用 Service 配置执行(本次调用传零值 opts)
    _, _ = s.ConsolidateMemories(ctx, userID, ns, ConsolidateOptions{})
    s.pendingWrites = 0
}
```

- `IngestTranscript` 批量写入后调用(scope/namespace 来自请求)。
- `CloseSession` 在成功收尾后调用。
- `AddDiaryEntry` 写入后调用(scope/namespace=diary 解析值;userID 来自请求)。
- 每次 `SaveMemory` 成功后 `pendingWrites++`;触发合并后清零。
- 节流:同一 `scope:namespace` 在短时间窗口(默认 1 分钟)内不重复自动合并,避免高频场景抖动。

**取舍**:用"事件枚举 + 写计数"而非无脑每次写入后跑,避免高频写入下每次 SaveMemory 都触发全量聚类。

## 维度 4:聚类 / 分簇策略

`ConsolidateOptions` 新增:

```go
// MaxClusterSize 限制单个簇的最大成员数。0 = 不限。
// 防止一个 seed 吸收整个 bucket 形成巨型簇与超大合并内容。
MaxClusterSize int

// Clusterer 若设置,完全替换内置 greedy 聚类。
// 返回簇的成员索引分组;每个记忆恰好属于一个簇。
// 默认 GreedySeedClusterer。
Clusterer func(recs []*types.MemoryRecord, threshold float64) [][]*types.MemoryRecord
```

内置:`GreedySeedClusterer`(现行为 + `MaxClusterSize` 裁剪)。函数式 `Clusterer` 允许接入更高阶算法(连通分量、DBSCAN 风格),默认实现保持确定性。

## 向后兼容

- `ConsolidateMemories(ctx, userID, ns, opts)` 签名不变;`opts` 新字段零值 = 现行为。
- `New()` 不传 `WithConsolidation` 时 `Service.consol == nil`;`ConsolidateMemories` 走默认,auto-trigger 关闭。
- 自动触发默认 `Enabled=false`,需显式开启。

## 错误处理

- `ConsolidateMemories` 现有错误语义不变(Search/Update/Delete 透传)。
- `maybeAutoConsolidate`:自动触发失败仅**记错误、不中断主流程**(合并是后台增强,不应让 ingest/close/diary 失败)。
- `MainSelector`/`ContentMerger`/`Clusterer` 等注入函数若返回异常结果(如 selector 返回非簇内成员),采用防御性降级:选取首个成员/原内容/原聚类,不 panic。

## 测试计划(TDD)

1. **主记忆选择**:`importance`/`recency`/`oldest`/`newest` 各选出正确主记忆;`custom` 走自定义 selector。
2. **合并**:自定义 `MergeSeparator`;`Deduplicate=false` 保留重复;`ContentMerger` 全覆写;`MetadataMerger` 覆写。
3. **自动触发**:`On=["ingest"]` ingest 后自动合并;`AfterWrites=N` 计数触发;节流(短时间同 bucket 不重复跑);`Enabled=false` 不触发。
4. **聚类**:`MaxClusterSize` 上限生效;自定义 `Clusterer` 生效。
5. **回归**:所有新字段零值时,结果与现有 `advanced-memory`/consolidate 测试一致。

## 范围外(不做)

- 不改搜索/记忆强度模型本身(那是独立特性,已在上次固化)。
- 不引入并发合并队列或后台定时器 goroutine。
- 不改变 `ConsolidationTrace`/`ConsolidationTraceResult` 语义。

# 记忆提炼/合并策略参数化 —— 实施计划

日期:2026-08-07
设计文档: [2026-08-07-memory-consolidation-strategies-design.md](../specs/2026-08-07-memory-consolidation-strategies-design.md)

## 阶段总览

| 阶段 | 内容 | 提交类型 |
|------|------|---------|
| P1 | `ConsolidateOptions` 扩展 + 四维度策略落点(数值/函数字段) | feat |
| P2 | 维度1: 主记忆选择(枚举 + 5 选择器 + 注入) | feat |
| P3 | 维度2: 内容/元数据合并策略(标量 + 函数覆写) | feat |
| P4 | 维度4: 聚类策略(MaxClusterSize + Clusterer) | feat |
| P5 | 维度3: 自动触发(Trigger + Service 接线 + 节流) | feat |
| P6 | 文档(advanced-memory.md / 变更类) | docs |
| P7 | 全仓回归验证 | test |

P2–P5 每阶段各自带对应 TDD 测试(先 RED 后 GREEN),分别提交;P1 扩展字段与 P6 文档各自成 commit。

## 关键文件

- `pkg/memoryflow/consolidate.go` — `ConsolidateOptions` 扩展、策略注入、内置选择器/聚类器/合并器
- `pkg/memoryflow/service.go` — `consol` 字段、`WithConsolidation` 选项、自动触发挂点与 `maybeAutoConsolidate`
- `pkg/memoryflow/consolidate_auto_test.go`(新)— 自动触发测试
- `pkg/memoryflow/consolidate_strategy_test.go`(新)— 选择/合并/聚类策略测试
- `docs/advanced-memory.md` — 文档更新

## P1: ConsolidateOptions 扩展

在 `consolidate.go` 的 `ConsolidateOptions` 上新增全部字段(声明齐备):

```go
type ConsolidateOptions struct {
    SimilarityThreshold float64
    MinClusterSize      int
    ReplaceOriginals    bool

    // 维度1: 主记忆选择
    MainBy        string
    MainSelector  func(cluster []*types.MemoryRecord, now time.Time) *types.MemoryRecord

    // 维度2: 内容/元数据合并
    MergeSeparator string
    Deduplicate    *bool // nil = true
    ContentMerger  func(main string, subContents []string) string
    MetadataMerger func(main, subs *types.MemoryRecord) map[string]any

    // 维度3: 自动触发
    Trigger AutoTrigger

    // 维度4: 聚类
    MaxClusterSize int
    Clusterer      func(recs []*types.MemoryRecord, threshold float64) [][]*types.MemoryRecord
}
```

新增类型:

```go
type AutoTrigger struct {
    Enabled     bool
    On          []string
    AfterWrites int
}
```

同时在 `consolidateDefaults` 中补默认值:`MergeSeparator` 默认 `" | "`,`Deduplicate` nil→true。其余零值语义保持现行为。

> `Deduplicate` 用 `*bool` 区分"未设置(默认 true)"与"显式 false"。若改用裸 `bool`,则无法表达"显式关闭去重"——这不可省略。

**测试(在 P2–P5 各阶段补,本阶段仅测默认值)**:`consolidateDefaults` 注入默认 `MergeSeparator`/`Deduplicate`。

## P2: 主记忆选择(维度1)

- 抽出 `resolveMainPicker(opts) func(cluster, now) *MemoryRecord`:
  - `MainBy` ∈ {"", "strength"} → `SelectByStrength`
  - `"importance"` → `SelectByImportance`
  - `"recency"` → `SelectByRecency`
  - `"oldest"` → `SelectByOldest`
  - `"newest"` → `SelectByNewest`
  - `"custom"` → 用 `opts.MainSelector`(nil 则降级 `SelectByStrength`)
  - 未知值 → 降级 `SelectByStrength`。
- 定义 5 个 `SelectBy*` 顶层函数:排序稳定 + ID tiebreaker 保确定性。
- `ConsolidateMemories` 内 `main := resolveMainPicker(opts)(cluster, now)` 替换现 `sort.Slice`。
- 防御:selector 返回非簇内成员时降级为 `cluster[0]`(排序后首个)。

**测试**:`importance` 选出 Importance 最高者;`recency` 选出 UpdatedAt 最新;`oldest`/`newest` 按 CreatedAt;`custom` 用注入函数;未知值降级;默认仍为 strength。

## P3: 内容/元数据合并(维度2)

- 新增 `resolveContentMerger(opts)`:`opts.ContentMerger` 非 nil 用之;否则内置合并,`MergeSeparator` 取自 `opts`(默认 `" | "`),`Deduplicate` 决定是否去重。
- 改造 `mergeContents` → 接受 opts(或改为方法):去重与否由 `Deduplicate` 控制;分隔符用 `MergeSeparator`。
- `resolveMetadataMerger(opts)`:`opts.MetadataMerger` 非 nil 用之;否则现 `mergeMetadata`。
- 现有 `mergeContents(main, subs)` 裸函数签名可改为接收 opts 或改为 `mergeContentsWith(main, subs, opts)` 并保留薄包装。

**测试**:自定义 `MergeSeparator`(如 `"; "`);`Deduplicate=false` 保留重复片段;`ContentMerger` 完全覆写(如拼接为单行并用 LLM 占位);`MetadataMerger` 覆写(如改成"旧的也保留 key 冲突时 sub 胜出")。

## P4: 聚类策略(维度4)

- 抽出 `resolveClusterer(opts)`:`opts.Clusterer` 非 nil 用之;否则 `GreedySeedClusterer`(现 greedy 逻辑,抽出为顶层函数)。
- `GreedySeedClusterer(recs, threshold) [][]*MemoryRecord`:返回按 id 排序、seed 吸收、含 `MaxClusterSize` 裁剪的分组。`MaxClusterSize<=0` 表示不限。
- `ConsolidateMemories` 改为:先 `clusters := resolveClusterer(opts)(itemsRecs, opts.SimilarityThreshold)`,再逐簇走选主/合并逻辑。现 `used`/外层 seed 循环替换为遍历 `clusters`。
- 防御:Clusterer 返回同一成员多次时,后一次忽略(去重)。

**测试**:`MaxClusterSize=2` 时 3+ 成员的簇被裁剪到 2;自定义 `Clusterer`(如按 index 两两分组)生效;重复成员去重;默认行为与现状一致。

## P5: 自动触发(维度3)

- `Service` 新增字段:`consol *ConsolidateOptions`、`pendingWrites uint64`、`lastConsolidation map[string]time.Time`(带 `autoTriggerMu sync.Mutex`)。
- 新增 `WithConsolidation(cfg ConsolidateOptions) Option`:存入 `svc.consol = &cfg`。为便于判 `Enabled` 并将 trigger 缺省 `On` 补全,可存副本。
- `ConsolidateMemories` 开头改为 `opts = mergeConsolidationConfig(s.consol, opts)`,合并规则:`s.consol` 非 nil 时,凡 opts 中对应字段为零值(或 nil)则用 s.consol 值;显式传入的非零值优先。
- `IngestTranscript` 每次 `SaveMemory` 成功后 `s.pendingWrites++`;循环末尾(有写入时)`s.maybeAutoConsolidate(ctx, req.Transcript.UserID, scope, namespace)`。
- `CloseSession` 在成功返回前调用 `maybeAutoConsolidate`(scope/namespace 同 ingest 解析)。
- `AddDiaryEntry` 写入成功后 `s.pendingWrites++` 并调用 `maybeAutoConsolidate`(scope/namespace 为该入口解析值,userID=req.UserID)。
- `maybeAutoConsolidate(ctx, userID, scope, ns)`:
  1. `s.consol == nil || !consol.Trigger.Enabled` → return。
  2. 判定 `triggerFires(trigger, s.pendingWrites, lastAt)`:`On` 含当前事件(空集=全触发)或 `AfterWrites>0 && pendingWrites>=AfterWrites`;再查节流窗口(默认 1 分钟,固定常量)未过期。
  3. 触发:`s.ConsolidateMemories(ctx, userID, ns, ConsolidateOptions{})`;成功后 `pendingWrites=0`、记录 lastAt;失败仅记错误不中断主流程。
- 事件字符串归一化:ingest/close/diary。

**测试**:`On=["ingest"]` → ingest 后自动合并;`AfterWrites=2` → 写满 2 条触发;节流(1 分钟内同 bucket 不重复跑,用可控 `now` 注入或等待/简化的节流窗口便于断测);`Enabled=false` 不触发;`On` 不含当前事件不触发;触发失败不打断主流程(注入会失败的 DB)。

> 节流依赖 `time.Now()`,为可测性用 `nowFunc` 字段或把节流窗口作为可注入小值。计划采用:`Service` 增 `nowFunc func() time.Time`(默认 `time.Now`),测试注入可控时间。

## P6: 文档

- `docs/advanced-memory.md`:补 ConsolidateOptions 新字段说明 + `WithConsolidation` + AutoTrigger 事件表。
- 若 README/API 参考提到 ConsolidateOptions,同步更新。

**测试**:`go vet`、`gofmt`;无新增行为测试(纯文档)。

## P7: 全仓回归

```bash
go build ./...
go test ./...
go test -count=1 ./pkg/memoryflow/   # 重点,防 flaky
```

验证既有 consolidate advanced-memory/trace 测试与新增策略测试全绿,且无 flaky。

## 验收标准

1. 四维度均可通过 `ConsolidateOptions` 定制,零值 = 现行为。
2. `WithConsolidation` 注入后 `ConsolidateMemories` 使用 Service 配置,显式参数优先。
3. 自动触发在 ingest/close/diary 可配开,节流生效,失败不中断主流程。
4. 全仓 `go test ./...` 通过,无 flaky,新增测试为真实 TDD。
5. 双语 commit,分阶段提交。

---
name: 记忆系统进阶设计
description: 记忆强度模型（Memory Strength Model）四期落地——记忆增强与遗忘、提炼合并、触发智能化、索引持久化
type: project
---

# gracedb 记忆系统进阶设计

> 2026-08-06
> 目标：以**记忆强度模型（Memory Strength Model）**为统一底座，四期落地记忆系统进阶——①记忆增强与遗忘、②记忆提炼/合并、③分层触发智能化、④记忆索引持久化。

## 动机与现状

记忆系统现状（`pkg/memoryflow` + `pkg/store/memory.go` + `pkg/types/memory.go`）：

| 能力 | 现状 | 缺口 |
|------|------|------|
| 记忆增强/遗忘 | `MemoryRecord` 仅动态 TTL 过期，`SearchMemory` 按 Importance+recency 排序 | 无访问记账、无记忆强度、无遗忘分级 |
| 提炼/合并 | `pkg/memoryflow` 有 promotion（晋升/分类保留），无合并 | 相似记忆不融合成高层级摘要 |
| 触发智能化 | `WakeUpLayers` 硬编码无条件触发 L0→L3 | 层内容不按强度/复杂度裁剪 |
| 索引持久化 | `RebuildVectorIndex` 仅重建内存向量索引 | FTS 倒排索引（`fts:`）无重建路径 |

四个能力**层层递进**：①存储强度模型是②③的共享地基；④相对独立但落在同一 store 层。因此采用**一个统一设计 + 四期分期落地**。

## 核心决策（已与用户确认）

| 决策点 | 选择 |
|--------|------|
| 组织方式 | 统一设计+分期（一个记忆强度模型，四期落地） |
| Strength 存储形态 | **导出函数实时计算**（非持久化字段，随访问状态同步） |
| 归档机制 | **`Archived bool` 标记**（不物理搬迁） |
| 触发智能化级别 | **基于强度动态裁剪**（L0-L3 全触发，内容按强度裁剪，非完整相关度路由） |
| FTS 重建范围 | **通用 collection + 记忆**（补齐「向量可重建、FTS 不可」缺口） |

---

## 共享底座：记忆强度模型（MemoryStrengthModel）

### 存储层字段（`pkg/types/memory.go` `MemoryRecord` 新增）

```go
type MemoryRecord struct {
    // ... 现有字段 ...
    AccessCount  uint64     `json:"access_count,omitzero"`  // 访问次数（复习计数）
    LastAccessAt *time.Time `json:"last_access_at,omitempty"` // 最近一次访问时间
    Archived     bool       `json:"archived,omitempty"`      // 是否已归档（弱遗忘）
}
```

- **只持久化这三个最小字段**；`Strength` 不持久化，由导出函数实时计算，避免反序列化失同步与刷写开销。
- `AccessCount`/`LastAccessAt`/`Archived` 具备默认零值安全性：存量记录取零值仍可正确计算（`AccessCount=0`、`LastAccessAt=nil` → 视为从未复习的原始记忆）。

### Strength 导出函数

```go
// Strength 返回记忆实时记忆强度（0~1）。
// 融合：初始重要性 + 访问复习强化 + Ebbinghaus 遗忘衰减 + 记忆年龄折扣。
func (m *MemoryRecord) Strength(now time.Time) float64
```

**算法要点（Ebbinghaus 遗忘曲线）**：

- **基准**：`Importance` 提供基准线（`Importance∈[0,1]`，`Strength` 基线 = `0.4 + 0.6*Importance`，弱记忆不至于归零但强记忆更高）。
- **复习强化**：`AccessCount` 越高，遗忘曲线起点越高（`Δbase = AccessCount` 的饱和项 `AccessCount/(AccessCount+K)`，K 为饱和常数）。
- **遗忘衰减**：距上次访问越久强度指数衰减 `exp(-Δt/τ)`，`Δt = now - (LastAccessAt 或 CreatedAt)`，`τ` 为强度衰减时间常数（可与 TTL 关联的配置项）。
- **年龄折扣**：记忆年龄越小权重越高（`AgeFactor = exp(-age/ageHalfLife)`），模拟「新记忆更生动」。

**导出形式**：函数签名 `Strength(now time.Time) float64`，`now` 由调用方注入（便于测试确定性）。内部所有时间依赖以 `now` 为基准。

### 调用方约定

- **排序**：`SearchMemory` 排序主键从 `Importance+recency` 改为融合 `Strength`（importance 仍是成分之一）。
- **默认过滤**：检索默认 `Archived=false`；提供参数 `IncludeArchived` 显式带回归档记忆。
- **本模型为所有 P1/P2 提供强度信号**：P1 用它定合并优先级，P2 用它裁剪 L1 内容。

---

## P0 — 记忆增强与遗忘

### 0.1 原子访问记账（`pkg/store/memory.go`）

```go
// TouchMemory 原子记录一次访问：AccessCount++、LastAccessAt=now。
func (s *BadgerStore) TouchMemory(bucketID, memoryID string) error
// TouchMemories 批量原子记账（单事务），供 recall 命中后统一记一笔。
func (s *BadgerStore) TouchMemories(bucketID string, ids []string) error
```

- 读-改-写在**一个 badger txn** 内完成，保证原子性。
- `TouchMemories` 供 `memoryflow.Recall` 命中一批记忆后一次性记账（避免每条一次事务）。

### 0.2 弱记忆归档（`pkg/store/memory.go`）

```go
type ArchiveOptions struct {
    StrengthThreshold float64 // 低于此强度视为弱
    MaxIdle time.Duration     // 超过此闲置时长视为应归档
    Archived   bool           // true=执行归档，false=反归档
}
// ArchiveWeakMemories 扫描 bucket，将 低强度 && 长闲置 的记忆标记 Archived。
func (s *BadgerStore) ArchiveWeakMemories(bucketID string, opts ArchiveOptions) (int, error)
```

- 扫描 `mem:<bucketID>:` 全桶，对每条求 `Strength(now)`，满足阈值+闲置条件 → `Archived=true`。
- 返回归档条数。幂等（重复执行不重复计新条，仅对新满足者标记）。
- 触发方式：暴露给 `memoryflow` 由会话生命周期（如批量会话结束/定期）调用；不在单次读路径内触发（避免读放大）。

### 0.3 SearchMemory 接入

- 排序主导改为 `Strength`。
- 默认排除 `Archived=true`；`MemorySearchRequest` 增 `IncludeArchived bool`。

### 0.4 P0 测试

- `Strength` 单元测试：`Importance` 不同 → 基准不同；`AccessCount` 增 → 强度未降；距上次访问远 → 衰减；`now` 注入保证确定性。
- `TouchMemory`/`TouchMemories`：记账原子、计数单调、LastAccessAt 更新。
- `ArchiveWeakMemories`：弱记忆被标记、强记忆保留、幂等、`IncludeArchived` 检索可见。

---

## P1 — 记忆提炼/合并

### 1.1 合并入口（新增 `pkg/memoryflow/consolidate.go`）

```go
type ConsolidateOptions struct {
    SimilarityThreshold float64 // 余弦相似度阈值，聚到同簇
    MinClusterSize      int     // 达到多少条才合并
    ReplaceOriginals    bool    // true=替换原始记忆为合并项；false=保留原始软合并
    TopPerCluster       int     // 每簇最多合成几条摘要（默认1）
}
func (s *Service) ConsolidateMemories(ctx context.Context, bucketID string, opts ConsolidateOptions) (*ConsolidateResult, error)
```

### 1.2 算法

1. **聚类**：对 bucket 内未归档记忆取向量，按余弦相似度聚类（贪心：以当前最高 `Strength` 的记忆为种子，吸收相似度 ≥ 阈值的邻居成簇）。
2. **合成**：每簇以**最高 Strength 的记忆为主干**（主记忆），其余为子记忆；合并 `Metadata`（union）；可选调用既有摘要能力生成合并摘要作为 Content。
3. **落库**：
   - 软合并（默认）：主记忆保留，子记忆 `Metadata["merged_into"]=主记忆ID`，标记 `metadata["consolidated"]=true`；
   - 硬合并（`ReplaceOriginals=true`）：删除子记忆，主记忆承载合并内容。
4. **强度保护**：仅对尚未稳定的弱到中记忆合并（高 Strength 记忆本身就稳定，避免反复拆并）。

### 1.3 P1 测试

- 相似记忆聚簇并合成一条；不相似不合并。
- `ReplaceOriginals` 两种模式的落库差异。
- 合并后检索仍能通过主记忆召回子记忆主题。
- `MinClusterSize`/`SimilarityThreshold` 边界。

---

## P2 — 触发智能化（基于强度动态裁剪）

### 2.1 修改 `pkg/memoryflow/service.go` `WakeUpLayers`

- **L1（近期记忆）**：召回排序主键从 recency 改为 **`Strength`**，取 top N；条数/单条长度按 `Recall.Request` 的 query 复杂度与其他层预算自适应裁剪。
- **层文本预算**：`WakeUpLayersRequest` 增 `ContextBudget int`（总字符预算）。L0 身份固定少量；L1 记忆按 Strength 从高到低填充预算，超预算截断；L2/L3 按剩余预算分配。
- **开关**：`WakeUpLayersRequest` 增 `LayerConfig`（各层 Enabled + 预算比例），默认启用新行为，可回退旧「全量」模式。
- 仍**全触发各层**（不做完整相关度路由），仅内容按强度/预算裁剪——符合已确认「基于强度动态裁剪」级别。

### 2.2 P2 测试

- L1 按 Strength 取 top（弱记忆不挤占）。
- 预算裁剪：超预算时截断、各层按比例分配。
- `LayerConfig` 开关：开启新行为 vs 回退旧全量。
- query 复杂度影响 L1 条数。

---

## P3 — 记忆索引持久化

### 3.1 通用 FTS 重建（`pkg/store/search.go` / `fts.go`）

```go
// RebuildFTSIndex 从存储的 embedding 内容列重建 collection 的 fts: 倒排索引。
func (s *BadgerStore) RebuildFTSIndex(collectionID string) error
func (db *DB) RebuildFTSIndex(collectionName string) error // gracedb 门面
```

- 流程：遍历 collection 内全部 `emb:` 内容 → 清除该 collection 的旧 `fts:<token>:<collectionID>:` 键 → 对每条内容重新 `IndexFTS`。
- 补齐「`RebuildVectorIndex` 只重建向量、FTS 无重建路径」的缺口，与向量重建并列提供能力。

**注意（存储隔离）**：记忆走**独立键前缀体系**（`mem:` / `memCont:` / `memVec:` / `mem:fts:`），与通用 collection（`emb:` / `fts:`）不共享索引。因此记忆 FTS 重建**不能复用**上述 collection 路径，需独立实现：

```go
// RebuildMemoryFTSIndex 从记忆 content 重建 bucket 的 mem:fts: 倒排索引。
func (s *BadgerStore) RebuildMemoryFTSIndex(bucketID string) error
func (db *DB) RebuildMemoryFTSIndex(scope, namespace string) error // gracedb 门面
```

- 流程：遍历 bucket 内全部 `mem:<bucketID>:` 内容键 → 清除该 bucket 的旧 `mem:fts:` 键 → 对每条内容重新 `indexMemoryFTSTxn`（复用现有记忆 FTS 索引函数，索引逻辑保持一致）。
- `memoryflow` 暴露 `RebuildMemoryFTSIndex(bucketID)`（内部委托 store）。

### 3.2 P3 测试

- 篡改/清空 `fts:` 后重建，检索恢复。
- collection 隔离：重建 A 不影响 B。
- 记忆 bucket 重建路径 end-to-end：清空 `mem:fts:` 后 `RebuildMemoryFTSIndex` 恢复，且不影响通用 `fts:`（验证两套前缀隔离）。

### 3.3 P3 实测基准（`pkg/store/rebuild_bench_test.go`）

在 i7-9750H 上实测全量重建耗时（`go test -bench=BenchmarkRebuild -benchtime=3x ./pkg/store/`）：

| 规模 | 集合 `RebuildFTSIndex` | 记忆桶 `RebuildMemoryFTSIndex` |
|------|----------------------|------------------------------|
| 100 | 13.7 ms | 11.3 ms |
| 1000 | 121.8 ms | 119.8 ms |
| 5000 | 662.8 ms | 1.06 s |

- 两端均近似 **O(N) 线性缩放**，符合全量遍历 + 重建索引的固有成本。
- 记忆桶略慢于集合，源于其逐条删除 `mem:fts:`（`deleteMemoryFTSEntries`）相对集合 prefix 批量删除的更细粒度清理。
- 量级结论：万条级偶发重建（备份恢复 / 索引损坏自愈）在亚秒到数秒内完成，作为低频运维操作可接受，无需异步后台化。

---

## 依赖顺序与分期交付

```
P0 字段+Strength+归档（地基，唯一共享模型返工风险点，先行充分测试）
   ↓
P1 提炼/合并（消费 Strength 定优先级）
   ↓
P2 触发智能化（消费 Strength 裁剪 L1 + 预算）
P3 FTS 重建（相对独立，可与 P2 并行）
```

每期独立验收：P0 完成 → 提交 → P1 → P2 → P3。

## API 变更清单（对外可见）

| 层 | 变更 |
|----|------|
| `types.MemoryRecord` | + `AccessCount`/`LastAccessAt`/`Archived` |
| `types.MemoryRecord` | + `Strength(now) float64` 方法 |
| `types.MemorySearchRequest` | + `IncludeArchived bool` |
| `store` | + `TouchMemory`/`TouchMemories`/`ArchiveWeakMemories`/`RebuildFTSIndex`/`RebuildMemoryFTSIndex` |
| `memoryflow.Service` | + `ConsolidateMemories`；改 `WakeUpLayers`（预算+按强度裁剪）；+`RebuildMemoryFTSIndex` |
| `gracedb.DB` | + `RebuildFTSIndex`/`RebuildMemoryFTSIndex` |
| 新文件 | `pkg/memoryflow/consolidate.go` |

## 错误处理

- 空 bucket / 无候选：归档、合并、重建返回空结果而非错误（幂等语义）。
- 事务冲突：TouchMemories/归档批量操作依赖 badger 重试（由现有 Update 封装处理）；单事务失败整体回滚。
- `StrengthThreshold` 等参数非法（如阈值不在 [0,1]）：读取时钳制到合法区间，避免 panic。

## 测试策略（TDD）

- 全部能力遵循 RED → GREEN → REFACTOR，用真实 `go test`（`go test ./pkg/store/ ./pkg/memoryflow/`）验证，不伪造结果。
- `Strength` 用注入 `now` 保证时间确定性。
- 测试固定在 `pkg/store/memory_test.go`、新增 `pkg/memoryflow/consolidate_test.go`、FTS 重建并入 `pkg/store` 既有搜索测试。

## 实现回顾与追加能力

四期（P0–P3）按本设计的 API 清单全部落地并提交。实现过程中追加了两项能力，一并记录以便文档与代码保持同步。

### 追加 1：合并链回溯查询（`ConsolidationTrace`）+ 双向合并链接

- 合并时**主记忆**记录 `merged_from: [subID...]`（累计去重），配合既有子记忆的 `merged_into`，形成双向链接；hard 合并删除子记忆后来源仍可追溯。
- 新增 `memoryflow.Service.ConsolidationTrace(memoryID) *ConsolidationTraceResult{Root, Members}`：任意成员可反查顶层 `Root` 与全部被吸收成员，支持多级（传递闭包）合并。
- **发现并修复真实 bug**：`mergeMetadata` 会把子记忆的 `merged_into` 并进主记忆，导致主记忆被误标成自身成员的子记忆、形成 `a↔b` 环路，污染多级合并链——现已在合并时剔除 `merged_into`。

### 追加 2：记忆强度曲线配置化（`StrengthConfig`）

- 新增 `types.StrengthConfig{BaseMin, AccessSaturation, DecayHalfLife}` + `MemStrengthDefault()`，`MemoryRecord.DecayHalfLife` 提供记录级覆盖。
- 新增 `StrengthWith(now, cfg)`；`Strength(now)` 保持原签名向后兼容。
- `types.Config.StrengthConfig` + `gracedb.WithMemoryStrengthConfig` functional option，传入 store 供 `SearchMemory`/`listBucketMemories`/`ArchiveWeakMemories` 评分使用。
- 顺带补齐 `listBucketMemories`（空查询列出路径）未暴露 `StrengthScore` 的信息缺口。

### API 变更补充

| 层 | 追加 |
|----|------|
| `types.MemoryRecord` | + `DecayHalfLife time.Duration`；+ `StrengthWith(now, cfg)` |
| `types` | + `StrengthConfig` / `MemStrengthDefault()`；`Config` + `StrengthConfig` |
| `memoryflow.Service` | + `ConsolidationTrace(memoryID)`；合并写 `merged_from` |
| `gracedb.DB` | + `WithMemoryStrengthConfig(sc)` |

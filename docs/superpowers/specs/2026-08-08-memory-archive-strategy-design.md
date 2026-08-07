# 记忆淘汰/归档策略：门面 + 定时器自动调度

> 状态：设计定稿。目标：把已有的 store 层 `ArchiveWeakMemories` 原语提升为 memoryflow 生命周期策略，门面暴露 + 后台定时器自动调度（镜像 `WithConsolidation` 的模式与语义）。中文文档；代码注释保持现状语种。

---

## 1. 背景与问题

记忆系统已有 `MemoryRecord` 强度模型（重要性 × 熟悉度 × 指数遗忘衰减）与 `Archived` 软删除标志。**store 层已完整实现**`BadgerStore.ArchiveWeakMemories(bucketID, ArchiveOptions)`，能扫描一个桶、把"强度低且闲置久"的记忆标记为 `Archived`（`IncludeArchived=false` 时普通检索不再返回），幂等、单事务、返回本次变更条数，且有测试覆盖。

但该能力**零调用方**：

- gracedb `DB` 门面未暴露；
- memoryflow `Service` 未集成；
- 无人安排它自动运行（只能靠外部手动持有 store 句柄调用）。

**本文档目标**：让"淘汰低价值记忆"成为与"合并去冗余"同等的一等生命周期策略——门面可用于手动触发，memoryflow 可按定时器自动调度，二者共享同一既有归档原语。

## 2. 方案总览

三层职责，与 consolidation 的归属一致（生命周期策略归 memoryflow，原语归 store）：

```
memoryflow.Service                 ← 策略 + 定时调度（新增）
    └─ db.(MemoryArchiver)         ← 可选接口断言，桥接到门面
          └─ db.ArchiveWeakMemoriesUser(...)   ← 门面代理（新增）
                └─ store.BadgerStore.ArchiveWeakMemories(...)  ← 既有原语（复用）
```

- **memoryflow 拥有策略与调度**：新增 `WithArchive` option + `AutoArchive` 配置，Service 内部起一个后台定时器 goroutine，每 `Interval` 对显式配置的桶自动归档。完全镜像 `WithConsolidation` 的生命周期管理模型。
- **可选能力接口 `MemoryArchiver`**：`DBInterface` 不新增方法，改为类型断言 `db.(MemoryArchiver)`。损坏不破坏既有 `DBInterface` 实现；断言失败则该能力缺失，Service 退化为仅手动（不 panic）。
- **门面 `DB` 新增 `ArchiveWeakMemoriesUser`**：代理到 `db.Vector().ArchiveWeakMemories("memory:user:<userID>:<namespace>", opts)`，把 bucketID 组装从调用方隐藏。

## 3. API 设计

### 3.1 门面层（pkg/gracedb/memory.go）

```go
// ArchiveWeakMemoriesUser archives weak, long-idle memories in a user
// scope:namespace bucket. It marks candidates Archived (soft delete) so they no
// longer surface in normal retrieval. Returns the number of memories archived.
// It is idempotent. Options:
//   - StrengthThreshold: memories with Strength strictly below this are weak.
//     Zero uses the store default (0.4).
//   - MaxIdle: memories idle longer than this qualify. Zero means any positive
//     idle qualifies.
func (db *DB) ArchiveWeakMemoriesUser(userID, namespace string, opts store.ArchiveOptions) (int, error)
```

bucketID 组装：`"memory:user:" + userID + ":" + namespace`。

### 3.2 memoryflow 可选接口（pkg/memoryflow/service.go）

```go
// MemoryArchiver, implemented by the gracedb DB facade, bridges the service to
// the store-level archive primitive so archived weak memories can be reclaimed.
type MemoryArchiver interface {
    ArchiveWeakMemoriesUser(userID, namespace string, opts store.ArchiveOptions) (int, error)
}
```

> 决策：**复用 `store.ArchiveOptions`**。memoryflow 已直接依赖 store 包其它部分，无循环导入风险；避免为同一概念造平行类型。

### 3.3 自动归档配置（pkg/memoryflow/archive.go）

```go
// ArchiveTarget names a user scope:namespace bucket the auto-archiver should
// maintain on its timer.
type ArchiveTarget struct {
    UserID    string
    Namespace string
}

// AutoArchive configures the background auto-archiver. Zero value (Enabled=false)
// disables it; manual ArchiveWeakMemories still works.
type AutoArchive struct {
    Enabled           bool            // false (default) → no background timer
    Interval          time.Duration   // tick interval; <=0 uses ArchiveDefaultInterval
    Buckets           []ArchiveTarget // buckets to auto-maintain; empty → no auto
    StrengthThreshold float64         // 0 → ArchiveDefaultThreshold
    MaxIdle           time.Duration   // 0 → ArchiveDefaultMaxIdle
}
```

常量默认（与既有 store 归档测试语义对齐）：

```go
const (
    ArchiveDefaultInterval = 30 * time.Minute // background tick
    ArchiveDefaultThreshold = 0.4             // strength below this is weak
    ArchiveDefaultMaxIdle   = 30 * 24 * time.Hour // idle longer than this
)
```

### 3.4 Service 方法与 option

```go
// WithArchive injects the automatic archive config into the Service and (if
// Enabled) starts the background timer goroutine.
func WithArchive(cfg AutoArchive) Option

// ArchiveWeakMemories manually archives a user bucket now. StrengthThreshold /
// MaxIdle zero → defaults. Requires the db to implement MemoryArchiver; returns
// ErrArchiverUnavailable otherwise.
func (s *Service) ArchiveWeakMemories(ctx context.Context, userID, namespace string, opts store.ArchiveOptions) (int, error)

// OnAutoArchive registers a success observer (optional).
func OnAutoArchive(fn func(count int, meta AutoArchiveMeta)) Option

// OnAutoArchiveError registers a failure observer — archive errors are otherwise
// swallowed and never fail the caller.
func OnAutoArchiveError(fn func(err error, meta AutoArchiveMeta)) Option

type AutoArchiveMeta struct {
    UserID    string
    Namespace string
}

// ErrArchiverUnavailable is returned by manual ArchiveWeakMemories when the db
// does not implement MemoryArchiver.
var ErrArchiverUnavailable = errors.New("memoryflow: archive primitives unavailable on this DB")
```

### 3.5 生命周期

- `WithArchive` 在 `New` 构造期调用即启动定时器。
- Service 增加一个 `Close(ctx)`（或 `archiveStop` channel + `sync.Once`），用于停掉定时器。`New` 时不自动起 goroutine 之外的生命周期，`Service` 需持有 `archiveCancel context.CancelFunc`。
- 定时器只对 `cfg.Buckets` 中显式列出的桶做养护；`Buckets` 为空 → 即使 `Enabled=true` 也不定时（没有可枚举的桶来源，见 §4）。

## 4. 关键设计决策

1. **桶来源：显式列出（用户已确认）**。store 归档需要具体 bucketID，`Service` 无法枚举"所有 memory 桶"（那需要感知 store 的 `mem:idx:` 索引细节）。因此自动调度必须显式配置要养护的桶。门面 `DB` 不承担定时职责。
2. **调度：后台定时器（用户已确认）**，而非写事件触发。归档是周期养护，与写入频率弱耦合；复用 `StartMemoryCleanup` 已验证的 `ticker + select + context cancel` 模式。与 consolidation 的写事件调度互补、各自独立。
3. **桥接用可选接口断言**，避免破坏既有 `DBInterface`（已有很多实现/测试）。`db, ok := s.db.(MemoryArchiver)`；`!ok` → 手动/自动均优雅降级（返回 `ErrArchiverUnavailable` 或忽略自动）。
4. **错误可观测但吞掉**：后台归档失败不崩主路径，走 `OnAutoArchiveError` 回调（复用自动合并可观测性已确立的模式）。
5. **默认值语义向后兼容**：零值 `AutoArchive` = 不启动定时器 = 与现状完全一致；传 0 的字段用默认常量兜底（`mergeAutoArchive` 语义同 consolidation 的 `mergeConsolidationConfig`）。

## 5. 测试计划（TDD，red → green）

1. **门面代理**（pkg/gracedb）：`ArchiveWeakMemoriesUser` 正确代理到 store、返回条数；低强度+闲置记忆被归档（RED：方法未定义，编译不过）。
2. **手动路径**（pkg/memoryflow）：`Service.ArchiveWeakMemories` 返回条数、幂等、`!MemoryArchiver` 时优雅降级。
3. **定时触发**（pkg/memoryflow）：注入可控时钟，推进 Interval 断言自动归档发生（RED：未实现）。
4. **Enabled=false 不启动**：零值配置不归档、不起 goroutine。
5. **Buckets 过滤**：只养护显式列出的桶，未列桶不归档。
6. **失败可观测**：后台归档错误走 `OnAutoArchiveError`、不 panic（RED：回调未实现）。
7. **-race 并发**：启动/停止定时器 + 手动归档并发执行不 panic、无数据竞争。

## 6. 边界与不做的事

- **不做硬删除/导出**：归档是软标记（`Archived`），用户明确选择"门面 + 自动调度"，非"清除/导出"。
- **不做门面层定时**：Service 不枚举全部桶（§4.1 用户确认显式列桶）。
- **不改归档原语本身**：`ArchiveWeakMemories` 的扫描/标记逻辑已测试通过，本次不动。
- **不做全仓 gofmt**：`Service` 结构体附近历史未格式化区块延后（#4 另行处理）。

## 7. 文档更新

- `docs/advanced-memory.md` / `advanced-memory-en.md`：新增"记忆淘汰/归档"小节（手动 + 自动定时 + 可观测回调），并加入 `§7 全生命周期示例`。
- 已知：store 层 `ArchiveOptions` 注释、门面新方法注释。

## 8. 相关

- 依赖：`store.BadgerStore.ArchiveWeakMemories`（已有、已测）。
- 关联设计：`docs/superpowers/specs/2026-08-08-consolidation-hot-reload-design.md`（atomic 配置与生命周期管理的先例）。

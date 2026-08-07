# 合并配置运行时热更新 设计文档

日期：2026-08-08
状态：已批准（用户确认整体替换 + 高频细粒度）

## 背景与动机

`pkg/memoryflow` 的记忆合并配置（`ConsolidateOptions`）目前只能通过构造期 `WithConsolidation` 注入，一旦创建即不可变：

- `s.consol *ConsolidateOptions` 是 `autoMu` 保护下的普通字段，构造后不再变。
- `maybeAutoConsolidate` 与 `ConsolidateMemories` 每次从 `s.consol` 读取。

生产场景往往需要在运行中调节——例如提升清晰度阈值、切换主记忆依据（importance↔strength）、或临时关闭/开启自动触发。本特性为合并配置增加**运行时热更新**，立即生效且并发安全。

## 设计目标

1. 运行中整体替换或局部调整合并配置，立即生效于后续所有合并（手动 + 自动触发）。
2. 并发安全：与记忆强度 `SetMemoryStrengthConfig` 的 `atomic` 先例一致，`-race` 干净。
3. 细粒度 setter 只改目标字段、保留其余；零值恢复默认语义与既有 `consolidateDefaults`/`mergeConsolidationConfig` 一致。
4. 纯增量，不改动既有控制流；热更新是可选能力。

## 形态决策（用户已确认）

- **整体替换 + 高频细粒度**：提供一个整体替换 setter，外加三个高频细粒度 setter（`SimilarityThreshold`、`MainBy`、`Trigger`）；其余低频项靠整体替换。

## 存储变更：原子指针

`Service.consol` 从普通 `*ConsolidateOptions` 字段改为 **`atomic.Pointer[ConsolidateOptions]`**，呼应 `pkg/store.BadgerStore.strengthCfg` 的 `atomic.Pointer[types.StrengthConfig]` 先例。

- 读路径通过 `Load()` 获取当前配置快照（无锁、无争用）。
- 写路径通过 `Store()` 原子替换。
- 热更新立即对后续所有合并（自动 `maybeAutoConsolidate`、手动 `ConsolidateMemories`）生效。

新增私有辅助：

```go
// loadConsolidationCfg returns the current injected config (nil if none).
func (s *Service) loadConsolidationCfg() *ConsolidateOptions { return s.consol.Load() }
```

`WithConsolidation(cfg)` 仍然写初始值：`svc.consol.Store(&cfg)`。

## 新增 API（service.go）

```go
// ReplaceConsolidationConfig atomically replaces the injected consolidation
// config, taking effect immediately for all subsequent consolidation runs
// (manual and auto-triggered). A nil cfg disables automatic consolidation and
// makes manual ConsolidateMemories fall back to explicit per-call config.
func (s *Service) ReplaceConsolidationConfig(cfg *ConsolidateOptions)

// SetConsolidationThreshold updates SimilarityThreshold, keeping the rest.
func (s *Service) SetConsolidationThreshold(threshold float64)

// SetConsolidationMainBy updates MainBy, keeping the rest.
func (s *Service) SetConsolidationMainBy(mainBy string)

// SetConsolidationTrigger updates Trigger, keeping the rest.
func (s *Service) SetConsolidationTrigger(trig AutoTrigger)
```

语义：
- `ReplaceConsolidationConfig(nil)` → `s.consol.Store(nil)`。自动合并路径读到 `s.consol == nil` 即禁用（与未注入一致）；手动 `ConsolidateMemories` 仍可显式传 per-call config。
- 细粒度 setter：基于当前 `Load()` 浅拷贝一份，改目标字段，再 `Store`。当前为 nil 时以零值 `ConsolidateOptions` 为基（后续由 `consolidateDefaults` 兜底）。传给 setter 的零值字段维持“不覆盖”语义——例如 `SetConsolidationThreshold(0)` 会把阈值置 0，随后读路径 `consolidateDefaults` 恢复默认 0.8（与既有“零值=默认”一致）。
- 构造 `WithConsolidation` 是初始值；热更新 setter 覆盖之（后写者胜）。

实现细节：细粒度 setter 用一个小私有帮助方法 `mutateConsolidationCfg(func(*ConsolidateOptions))`：`Load` → 拷贝 → 回调改字段 → `Store`。拷贝需复制 `ConsolidateOptions` 值，并保持 `Trigger` 作为值类型整体复制（无共享可变字段，浅拷贝安全）。

## maybeAutoConsolidate 调整

当前 `maybeAutoConsolidate` 在 `autoMu.Lock()` 内读 `s.consol`（consolidate.go:201/211）。改造为**锁外载配置快照**：

1. 锁外：`cfg := s.loadConsolidationCfg()`；若 `cfg == nil || !cfg.Trigger.Enabled` 直接返回。
2. 锁外：用 `cfg.Trigger` 计算 `afterWritesMet` 依赖的 `s.pendingWrites` 计数——注意计数受 `autoMu` 保护，需在锁内读。调整为：
   - 锁内判断 `cfg.Trigger` 触发；`cfg` 为锁外已载快照，仅 `pendingWrites` 在锁内读。
   - `triggerFires` 仍是纯函数，锁外调用即可，只需 `pendingWrites` 快照值。
3. 触发通过后沿用既有簿记（autoRuns++ 锁内、合并完成后 pendingWrites=0 & lastConsolidation）。

核心不变式：**配置由原子指针独立管理，`autoMu` 只保护易变簿记状态与回调引用**。原子指针无锁读取，锁内不再接触 `s.consol` 字段，热更新与合并判断互不阻塞。

具体重构建议（consolidate.go `maybeAutoConsolidate`）：

```
cfg := s.loadConsolidationCfg()
if cfg == nil || !cfg.Trigger.Enabled { return }
now := s.nowFunc()
key := scope + ":" + namespace
s.autoMu.Lock()
if last, ok := s.lastConsolidation[key]; ok && now.Sub(last) < throttle { s.autoMu.Unlock(); return }
afterWritesMet := cfg.Trigger.AfterWrites > 0 && s.pendingWrites >= uint64(cfg.Trigger.AfterWrites)
if !triggerFires(cfg.Trigger, event, afterWritesMet) { s.autoMu.Unlock(); return }
s.autoRuns++
onOK, onErr := s.onAutoConsolidate, s.onAutoConsolidateError
s.autoMu.Unlock()
...（沿用后续合并 + 回调接线，TriggerBy 用 cfg.Trigger）...
```

`TriggerBy` 计算 `triggerSource` 现接收 `trig AutoTrigger`，改用 `cfg.Trigger`，与触发判断同源，保证一致。

`ConsolidateMemories` 内 `mergeConsolidationConfig(s.consol, opts)`（consolidate.go:415）改为 `mergeConsolidationConfig(s.loadConsolidationCfg(), opts)` —— 读路径同样走原子 Load。

## 错误处理

- setter 无失败路径（纯内存原子更新）。无效值（如 threshold<=0）不报错，由既有零值→默认语义兜底。
- 并发读写由 `atomic.Pointer` 保证无数据竞争；`-race` 验证。

## 测试计划（TDD，标准库 testing）

新增 `pkg/memoryflow/consolidate_hotupdate_test.go`：

1. **整体替换立即生效**：构造 `AfterWrites=1` 触发；`ReplaceConsolidationConfig` 换成 `Trigger{Enabled:false}`；再写入不再触发合并（替换后禁用）。
2. **整体替换 nil 禁用**：`ReplaceConsolidationConfig(nil)` 后自动合并不触发（`autoRuns` 不增），手动 `ConsolidateMemories` 传 per-call config 仍可合并。
3. **细粒度阈值 setter**：初值高阈值不合并两条相似记忆；`SetConsolidationThreshold` 放宽后再次写入合并成功；收紧后又不合并。
4. **细粒度 MainBy setter**：`SetConsolidationMainBy("importance")` 后主记忆按 importance 选择（复用 `TestConsolidateMemories_MainByImportance` 断言模式）。
5. **细粒度 Trigger setter**：`SetConsolidationTrigger(AutoTrigger{Enabled:true,On:["diary"]})` 后 diary 写入触发合并。
6. **高频 setter 保留其余字段**：设阈值后改 `MainBy`，断言阈值未被破坏（仍生效）。
7. **零值 setter 恢复默认**：`SetConsolidationThreshold(0)` 后读路径合并按默认 0.8 阈值。
8. **并发安全**：多 goroutine 交替 `ReplaceConsolidationConfig` 与触发合并/手动合并，`-race` 干净、不 panic。

既有测试回归：`TestAutoTrigger_*`、`TestOnAutoConsolidate_*` 必须保持 GREEN（读路径从字段改原子 Load 后行为不变）。

## 文档更新

- `docs/advanced-memory.md` / `docs/advanced-memory-en.md`：4.5 自动触发机制 或新增 4.6 小节，说明：
  - `ReplaceConsolidationConfig` 整体替换、nil 禁用。
  - 三个高频细粒度 setter：`SetConsolidationThreshold` / `SetConsolidationMainBy` / `SetConsolidationTrigger`。
  - 原子生效、零值恢复默认、并发安全。

## 兼容性

- 纯增量：新增方法，不改既有方法签名/字段语义（仅 `s.consol` 存储从普通字段改原子指针——对外不可见，`autoRuns` 等内部字段行为不变）。
- 构造 `WithConsolidation` 与热更新 setter 并存：setter 覆盖其后合并的配置。
- 零值/默认语义完全沿用既有 `consolidateDefaults` / `mergeConsolidationConfig`，无行为改变。

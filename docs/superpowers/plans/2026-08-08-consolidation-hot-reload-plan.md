# 合并配置运行时热更新 实施计划

日期：2026-08-08
依据：`docs/superpowers/specs/2026-08-08-consolidation-hot-reload-design.md`

## 概述

为 `pkg/memoryflow` 的记忆合并配置增加运行时热更新：`s.consol` 改原子指针，新增整体替换 + 三个高频细粒度 setter，立即生效且并发安全。分 4 步（O1–O4，TDD）。

## 相关文件

- `pkg/memoryflow/service.go` — `Service.consol` 改 `atomic.Pointer[ConsolidateOptions]`；新增 4 个热更新方法 + `loadConsolidationCfg`。
- `pkg/memoryflow/consolidate.go` — `ConsolidateMemories` 读路径改 `Load()`；`maybeAutoConsolidate` 锁外载配置快照。
- `pkg/memoryflow/consolidate_hotupdate_test.go` — 新增测试（TDD）。
- `docs/advanced-memory.md` / `docs/advanced-memory-en.md` — 热更新文档。

## O1: RED —— 先写失败测试

新建 `pkg/memoryflow/consolidate_hotupdate_test.go`，定义待实现 API 并写失败用例（编译失败为预期，因方法未定义）：

1. 整体替换立即生效：`AfterWrites=1` 触发 → `ReplaceConsolidationConfig(…{Trigger:False})` → 再写入不触发。
2. 整体替换 nil 禁用：`ReplaceConsolidationConfig(nil)` 后自动不触发、手动仍可合并。
3. 细粒度阈值 setter：`SetConsolidationThreshold` 放宽→合并成功；收紧→不合并。
4. 细粒度 MainBy setter：`SetConsolidationMainBy("importance")` 后按 importance 选主记忆。
5. 细粒度 Trigger setter：`SetConsolidationTrigger({Enabled:true,On:["diary"]})` 后 diary 触发。
6. 高频 setter 保留其余：设阈值后改 MainBy，阈值仍生效。
7. 零值 setter 恢复默认：`SetConsolidationThreshold(0)` 后阈值回默认。
8. 并发安全：多 goroutine 交替 Replace + 合并，`-race` 干净不 panic。

## O2: GREEN —— 实现原子指针 + setter

在 service.go / consolidate.go 实现：

1. `Service.consol` 字段类型改为 `atomic.Pointer[ConsolidateOptions]`；`sync/atomic` 导入。
2. `WithConsolidation` 改为 `svc.consol.Store(&cfg)`。
3. 新增 `loadConsolidationCfg() *ConsolidateOptions` 返回 `s.consol.Load()`。
4. 新增 `ReplaceConsolidationConfig(cfg *ConsolidateOptions)`（`s.consol.Store(cfg)`）。
5. 新增私有 `mutateConsolidationCfg(func(*ConsolidateOptions))`：Load→拷贝→改→Store。
6. 新增 `SetConsolidationThreshold` / `SetConsolidationMainBy` / `SetConsolidationTrigger`，走 mutate。
7. `consolidate.go:415` `mergeConsolidationConfig(s.consol, …)` → `mergeConsolidationConfig(s.loadConsolidationCfg(), …)`。
8. 使测试转 GREEN（此步编译过但 maybeAutoConsolidate 仍锁内读字段——见 O3，需一并调整才真正绿）。

## O3: GREEN —— maybeAutoConsolidate 锁外载配置

在 consolidate.go 改造 `maybeAutoConsolidate`：

1. 锁外 `cfg := s.loadConsolidationCfg()`；`cfg == nil || !cfg.Trigger.Enabled` → 返回。
2. 锁内判断节流、读 `s.pendingWrites` 计算 `afterWritesMet`、`triggerFires(cfg.Trigger, …)`、autoRuns++、取回调引用。
3. `TriggerBy` 用 `cfg.Trigger` 算（与触发判断同源）。
4. 使测试全绿（含并发用例 `-race`）。

## O4: 文档更新 + 全仓回归

1. `advanced-memory*.md`：4.5 小节追加或新增 4.6 小节——`ReplaceConsolidationConfig`（nil 禁用）、三个细粒度 setter、原子生效/零值恢复默认/并发安全。
2. 全仓回归：`go build ./...`、`go vet ./pkg/memoryflow/`、`go test ./...`、`go test -count=1 -race ./pkg/memoryflow/`。
3. 提交（双语 commit）：
   - O1–O3 为 `feat: support runtime hot-reload of consolidation config / 支持合并配置运行时热更新`
   - O4 为 `docs: document consolidation config hot-reload / 文档化合并配置热更新`

## 验收标准

- 整体替换与三个高频细粒度 setter 运行中即时生效于自动与手动合并。
- `ReplaceConsolidationConfig(nil)` 禁用自动、手动仍可 per-call。
- 细粒度 setter 只改目标字段，零值由 defaults 恢复默认。
- `-race` 干净；既有 `TestAutoTrigger_*` / `TestOnAutoConsolidate_*` 保持 GREEN。

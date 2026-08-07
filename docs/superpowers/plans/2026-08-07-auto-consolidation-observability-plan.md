# 自动触发可观测性 实施计划

日期：2026-08-07
依据：`docs/superpowers/specs/2026-08-07-auto-consolidation-observability-design.md`

## 概述

为 `pkg/memoryflow` 的自动记忆合并增加分类型回调可观测性：合并成功、失败各一个回调，同步锁外触发。纯增量，未注册回调时行为与现状一致。分 4 个实施步骤（O1–O4）。

## 相关文件

- `pkg/memoryflow/consolidate.go` — 新增类型 `AutoConsolidateMeta`/`AutoConsolidateResult`；改造 `maybeAutoConsolidate`。
- `pkg/memoryflow/service.go` — Service 新增回调字段；新增 `OnAutoConsolidate` / `OnAutoConsolidateError` option。
- `pkg/memoryflow/consolidate_obs_test.go` — 新增测试（TDD）。
- `docs/advanced-memory.md` / `docs/advanced-memory-en.md` — 4.5 小节补回调文档。

## O1: RED —— 先写失败测试

新建 `pkg/memoryflow/consolidate_obs_test.go`，定义待实现 API 并转 GREEN 前的失败用例：

1. 成功回调收到结果：注册 `OnAutoConsolidate`，`On:["ingest"]` + 两条相似记忆触发合并，断言回调收到 `Clusters=1 / Merged=1`，`Meta.Event=="ingest"`、`TriggerBy` 含 `"event"`。
2. 成功回调带正确桶/用户：断言 `Meta.UserID/Scope/Namespace`。
3. 失败回调收到被吞错误：注入 `fakeDB.searchErr = types.ErrNotFound`，注册 `OnAutoConsolidateError`，断言收到非 nil 错误 + `Meta.Event` 正确；同时断言写路径主调用**不报错**。
4. 触发来源组合：`AfterWrites` 触发 → `TriggerBy` 含 `"after_writes"`；计数+事件双触发 → `"event,after_writes"`。
5. 未注册不 panic：成功/失败路径不注册回调均不 panic。
6. 锁外回调不重入死锁：回调内触发 `AddDiaryEntry` 不阻塞（`-race` 验证）。

此阶段编译失败（API 未定义）为预期。

## O2: GREEN —— 实现类型 + options + 字段

在 `consolidate.go` / `service.go` 实现：

1. **consolidate.go**：新增 `AutoConsolidateMeta`（`Event/TriggerBy/UserID/Scope/Namespace`）与 `AutoConsolidateResult`（`Meta` + `Result *ConsolidateResult`）类型。
2. **service.go**：`Service` 结构体新增 `onAutoConsolidate func(*AutoConsolidateResult)` 与 `onAutoConsolidateError func(error, AutoConsolidateMeta)` 字段（受 `autoMu` 保护）。
3. **service.go**：新增 `OnAutoConsolidate(fn)` 与 `OnAutoConsolidateError(fn)` 两个 `Option`，闭包写入对应字段（缺省 nil）。
4. 使全部测试转 GREEN。

## O3: GREEN —— 改造 maybeAutoConsolidate

在 `consolidate.go` 的 `maybeAutoConsolidate` 中接线回调：

1. 组装 `AutoConsolidateMeta`（`Event`=入参 event；`TriggerBy` 按 `trig.On`/`trig.AfterWrites` 计算；其余传参）。
2. **成功路径**：`ConsolidateMemeries` 返回 nil 错误 → 锁内 `pendingWrites=0` + 更新 `lastConsolidation[key]` → 解锁 → 锁外调 `onAutoConsolidate(&AutoConsolidateResult{meta, res})`（res 非 nil）。
3. **失败路径**：返回错误 → 锁内更新 `lastConsolidation[key]`（节流仍生效）→ 解锁 → 锁外调 `onAutoConsolidateError(err, meta)`。**错误不向上抛**。
4. 回调一律在 `autoMu.Unlock()` 之后同步触发（重入安全）。
5. 使测试全绿（含 `-race`）。

## O4: 文档更新 + 全仓回归

1. `docs/advanced-memory.md` / `docs/advanced-memory-en.md` 4.5 小节：补充两个回调 option 的注册方式、触发语义（成功/失败、同步锁外、不抛错）、未注册不回调。spec 中对应内容对齐。
2. 全仓回归：`go build ./...`、`go vet ./pkg/memoryflow/`、`go test ./...`、`go test -count=1 -race ./pkg/memoryflow/`。
3. 提交计划（双语 commit）：
   - O1–O3 合并为一次 `feat: add auto-consolidation observability callbacks / 为自动合并添加可观测性回调`
   - O4 为 `docs: document auto-consolidation callbacks / 文档化自动合并可观测性回调`

## 验收标准

- 成功与失败两种自动合并的结果/错误可通过回调可见，写路径不被失败影响。
- 未注册回调时行为与 P5 现状完全一致（回归由既有 `TestAutoTrigger_*` 保证）。
- 回调锁外同步、`-race` 干净。

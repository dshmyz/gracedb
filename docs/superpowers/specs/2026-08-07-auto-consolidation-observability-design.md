# 自动触发可观测性 设计文档

日期：2026-08-07
状态：已批准（用户确认分类型回调形态）

## 背景与动机

`pkg/memoryflow` 的记忆合并已支持自动触发机制（P5，`AutoTrigger` + `WithConsolidation`）：

- `IngestTranscript` / `AddDiaryEntry` / `CloseSession` 写入时由 `maybeAutoConsolidate` 判断是否触发合并。
- 自动合并是**静默、尽力而为**的：合并失败被吞掉（`return // swallow`），外部无任何感知。

结果：调用方无从得知"何时发生了自动合并、合并了几条、是否被吞掉了错误"。本特性为自动触发增加**可观测性**，让静默的自愈变得可见。

## 设计目标

1. 让调用方感知自动合并的**成功**（合并了哪些簇、吞并了几条、删除了多少）。
2. 让调用方感知自动合并的**失败**（当前被静默吞掉的信息黑洞）。
3. 保持低侵入：纯增量 API，不改变既有控制流；未注册回调时行为与现状完全一致。
4. 线程安全、无重入死锁。

## 形态决策（用户已确认）

- **回调事件钩子**（非轮询快照、非 OTel 埋点）。
- **分类型回调**：成功、失败两个独立回调，签名各自贴合语义，调用方无需 switch。
- **同步、锁外调用**：与项目既有同步接口（`SessionExtractor`、`PromotionPolicy`）风格一致；在 `autoMu` 之外触发，避免重入死锁。

## 新增类型

位于 `pkg/memoryflow/consolidate.go`：

```go
// AutoConsolidateMeta 描述一次自动合并的触发上下文。
//
// TriggerBy 说明触发来源：
//   "event"         按 AutoTrigger.On 事件触发
//   "after_writes"  按 AutoTrigger.AfterWrites 写计数触发
//   "event,after_writes"  两者同时满足
type AutoConsolidateMeta struct {
    Event     string // 触发的写事件："ingest" / "close" / "diary"
    TriggerBy string
    UserID    string
    Scope     string
    Namespace string
}

// AutoConsolidateResult 包裹一次成功自动合并的结果与触发上下文。
type AutoConsolidateResult struct {
    Meta   AutoConsolidateMeta
    Result *ConsolidateResult // Clusters / Merged / Removed
}
```

## Service 变更

### 新增字段（service.go `Service` 结构体）

```go
onAutoConsolidate      func(*AutoConsolidateResult)               // 合并成功回调；nil=未注册
onAutoConsolidateError func(error, AutoConsolidateMeta)           // 合并失败回调；nil=未注册
```

两者受 `autoMu` 保护（与既有 `pendingWrites`、`lastConsolidation`、`autoRuns` 同锁）。

### 新增 functional options

```go
// OnAutoConsolidate 注册自动合并成功时的回调。销毁语义：合并完成后、锁外同步调用；
// 回调内请不要再次触发写或做重活。
func OnAutoConsolidate(fn func(*AutoConsolidateResult)) Option

// OnAutoConsolidateError 注册自动合并失败时的回调。收到的是当前被静默吞掉的错误。
// 锁外同步调用；同销毁语义。
func OnAutoConsolidateError(fn func(error, AutoConsolidateMeta)) Option
```

两个 `Option` 通过闭包写入 `svc.onAutoConsolidate` / `svc.onAutoConsolidateError`，缺省为 nil（不回调，行为与现状一致）。

## maybeAutoConsolidate 改造

`maybeAutoConsolidate(ctx, userID, scope, namespace, event)` 当前流程：

1. 锁内判断 `consol==nil || !Trigger.Enabled` → 返回。
2. 锁内判断节流 → 返回。
3. 锁内 `triggerFires(...)` 判定 → 不触发返回；触发则 `autoRuns++` 后解锁。
4. **锁外** `s.ConsolidateMemories(ctx, userID, namespace, ConsolidateOptions{})`。
5. 成功：锁内 `pendingWrites=0`、更新 `lastConsolidation[key]`。
6. 失败：直接 `return // swallow`。

改造后：

- **成功路径**（步骤 4 返回 `nil` 错误时）：先锁内完成 `pendingWrites=0` + 更新 `lastConsolidation`（提交状态），**再解锁**，然后锁外组装 `AutoConsolidateResult`（从零值 opts 实际合并出的结果 + `Meta`）并同步调用 `onAutoConsolidate`（若已注册）。
- **失败路径**（步骤 4 返回错误时）：**不再静默**。锁内更新 `lastConsolidation[key]`（节流仍生效，防止失败后立刻重试风暴），解锁后锁外同步调用 `onAutoConsolidateError(err, meta)`（若已注册）。**合并失败依旧不向上抛**——回调是通知通道，写路径仍不被失败影响。

`Meta` 组装：
- `Event`：入参 `event`。
- `TriggerBy`：根据 `trig.On` 是否包含 event 与 `trig.AfterWrites > 0` 计算（`event` / `after_writes` / `event,after_writes`）。
- `UserID` / `Scope` / `Namespace`：入参。

### 重入安全

回调在 `maybeAutoConsolidate` 中 `autoMu.Unlock()` **之后**才调用，因此回调内触发写不会死锁。（回调触发写入→`bumpPendingWrites`/`maybeAutoConsolidate` 会重新获取锁，此时持锁方已释放，正常排队。）

## 错误处理

- 自动合并失败**不向上抛**，仅通过 `onAutoConsolidateError` 通知——保持"自动合并是后台增强、绝不让写路径失败"的既有约定。
- 回调本身 panic 会向上传播（project 无 recover 约定，视为调用方责任）。

## 测试计划（TDD，标准库 testing）

新增 `pkg/memoryflow/consolidate_obs_test.go`：

1. **成功回调收到结果**：注册 `OnAutoConsolidate`，用两条相似记忆 + `On:["ingest"]` 触发，断言回调收到 `Clusters=1 / Merged=1`，且 `Meta.Event=="ingest"`、`TriggerBy` 含 `"event"`。
2. **成功回调带正确桶/用户**：断言 `Meta.UserID/Scope/Namespace` 匹配写入参数。
3. **失败回调收到被吞错误**：注入 `fakeDB.searchErr = types.ErrNotFound`，注册 `OnAutoConsolidateError`，断言回调收到非 nil 错误且 `Meta.Event` 正确；同时断言写路径主调用（如 `IngestTranscript`）**不报错**（失败被通知、不抛出）。
4. **触发来源组合**：`AfterWrites` 触发时 `TriggerBy` 含 `"after_writes"`；事件+计数双触发为 `"event,after_writes"`。
5. **未注册不 panic**：不注册回调时自动合并继续静默（现有 `TestAutoTrigger_*` 已覆盖，补一个不注册 + 成功/失败路径不 panic 的用例）。
6. **锁外回调不重入死锁**：回调内触发一次 `AddDiaryEntry` 不阻塞（随机化时序下 `go test -race` 验证）。

## 文档更新

- `docs/advanced-memory.md` / `docs/advanced-memory-en.md` 的 **4.5 自动触发机制** 小节补充：两个回调 option 的注册方式与触发语义（成功/失败、同步锁外、不抛错）。
- 说明"合并失败通过 `OnAutoConsolidateError` 可见，但不会让写路径失败"。

## 兼容性

- 纯增量：新增两个 `Option`，既有 `Option`/字段/控制流不变。
- 未注册回调（`nil`）→ 不调用，自动合并行为与 P5 现状完全一致。
- 不新增任何导出状态字段到 `Service` 外部可观察的 API（`autoRuns` 维持内部）。

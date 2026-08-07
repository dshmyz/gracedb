# 实现计划：记忆淘汰/归档策略（门面 + 定时器自动调度）

> 依据：`docs/superpowers/specs/2026-08-08-memory-archive-strategy-design.md`
> 方式：TDD（红 → 绿）。每一步用真实 `go test` 验证，绝不虚构结果。

## 验收目标

1. 门面 `DB.ArchiveWeakMemoriesUser` 代理到 store 原语，返回条数。
2. memoryflow `WithArchive` 启动后台定时器，对显式列出的桶自动归档。
3. 手动 `Service.ArchiveWeakMemories` 可用；无 `MemoryArchiver` 时优雅降级。
4. 后台失败走 `OnAutoArchiveError` 回调，不崩主路径。
5. 全仓回归绿；`-race` 干净；文档更新。

## O1：门面代理（RED）

**改动**：`pkg/gracedb/memory.go` 新增方法：

```go
func (db *DB) ArchiveWeakMemoriesUser(userID, namespace string, opts store.ArchiveOptions) (int, error) {
    bucketID := "memory:user:" + userID + ":" + namespace
    return db.store_.ArchiveWeakMemories(bucketID, opts)
}
```

需确认 `pkg/gracedb/memory.go` 是否已 import `store`（`db.store_` 类型在 db.go 用，但该文件内需 import）。

**测试**：`pkg/gracedb/memory_test.go` 增
`TestArchiveWeakMemoriesUser_ArchivesWeakLongIdle`：开真实内存/临时 store，存强/弱记忆，调用门面方法，断言弱且闲置的被归档、强的保留、返回条数≥1；二次调用幂等返回 0。

## O2：memoryflow 可选接口 + 手动路径（RED）

**改动** `pkg/memoryflow/service.go`：
- 新增 `MemoryArchiver` 接口。
- Service 增 `archiveCancel context.CancelFunc`、`archiveOnce sync.Once`。

**改动** `pkg/memoryflow/archive.go`（新文件）：
- `ArchiveTarget`、`AutoArchive`、`AutoArchiveMeta` 类型。
- 常量 `ArchiveDefaultInterval/Threshold/MaxIdle`。
- `ErrArchiverUnavailable` sentinel。
- `WithinWithArchive(cfg AutoArchive) Option`：存 cfg + 起定时器。
- `OnAutoArchive`、`OnAutoArchiveError` option（存回调）。
- `Service.ArchiveWeakMemories(ctx, userID, namespace, opts store.ArchiveOptions) (int, error)`：断言 `s.db.(MemoryArchiver)`，降级返回 `ErrArchiverUnavailable`；合并默认值后调用。
- `Service.Close()`：sync.Once 停定时器。

**测试** `pkg/memoryflow/archive_test.go`：
- `TestArchiveWeakMemories_Manual`：fakeDB 实现 MemoryArchiver（耦合计数器），手动归档返回条数、传默认值。
- `TestArchiveWeakMemories_NotArchiver`：fakeDB 断言失败 → `ErrArchiverUnavailable`。
- fakeDB 需新增一个可选的 `archiveFn`，或在测试里用包装类型实现 `MemoryArchiver`。

## O3：定时器自动归档（RED）

**改动** `archive.go`：
- `startAutoArchive(cfg AutoArchive)`：若 `Enabled && len(Buckets)>0`，用 `time.NewTicker` + `context`，每 tick 遍历 `cfg.Buckets` 调 `archiveOne`（使用注入 clock `s.nowFunc` 判断节流/间隔，或直接用 ticker 间隔）。
- `archiveOne(target, opts)`：断言 MemoryArchiver 后调用；失败走 `onAutoArchiveError`，成功走 `onAutoArchive`。
- 定时器 goroutine 通过 `archiveCancel` 停止；`Close()` 触发。

**测试**：
- `TestWithArchive_TimerTicksAndArchives`：注入可控时钟 + 短 Interval，断言到点后 archiveFn 被调用、回调触发。
- `TestWithArchive_DisabledNoTimer`：零值配置不起 goroutine（用计数器验证未调用）。
- `TestWithArchive_FilterBuckets`：只归档列出的桶。
- `TestWithArchive_ErrorCallbacks`：archiveFn 返回 err → `OnAutoArchiveError` 收到、不 panic。

## O4：文档 + 全仓回归

- 更新 `docs/advanced-memory.md` / `advanced-memory-en.md`：新增"记忆淘汰/归档"小节 + §7 生命周期示例补充。
- `gofmt -w` 仅格式自己新增的文件；不碰 `service.go`/`types.go` 历史未格式化区块。
- `go build ./...`、`go test ./...`、`go test -race ./pkg/memoryflow/ ./pkg/gracedb/`。
- 双语提交（feat / docs）。

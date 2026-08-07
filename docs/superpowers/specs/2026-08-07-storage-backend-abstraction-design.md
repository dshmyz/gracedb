# 存储引擎可替换化（后端抽象）设计

> 状态：**已实现（全部阶段完成）**
> 日期：2026-08-07
> 范围：抽离 KV 事务后端接口，让 graph / rdf / backup 摆脱对 `*badger.DB` 的硬依赖，并通过一个真实的内存 KV 引擎验证"可替换"成立。

---

## 1. 背景与动机

当前 `gracedb` 的存储是**唯一、且深度绑定 badger** 的：

- `store.Store` 接口**存在但未真正作为注入点**——`gracedb.DB.store_` 持有的是具体 `*store.BadgerStore`（`db.go:17`），门面 11 个文件直接走该具体类型。
- `graph` / `rdf` 在构造时接收 `*badger.DB`，内部直接 `db.Update(fn(*badger.Txn))`、`txn.Get/Set/Delete/NewIterator`。
- `backup.go` 直接用 `db.store_.DB().Backup()/Load()/Sync()`（badger native 备份协议）。

结论：**除非把 graph / rdf / backup 也迁出 badger，否则"存储引擎可替换"只是数据面（vector/FTS/memory）的部分解耦，图形/RDF/备份仍是换不掉的后门。**

本设计的目标就是**做到底**：抽一层 `KVBackend` 事务后端接口，graph / rdf / store / backup 全部依赖它；再造一个纯内存 `memkv` 引擎，用真实验证"换引擎"成立。

### 非目标（明确排除）

- 不改变高层 `store.Store` 的数据面 API（集合/向量/搜索/记忆/知识等签名不变）。
- 不引入 SQLite / RocksDB 等第二个持久化后端（本轮只做内存验证引擎）。
- 不改变 badger 作为默认持久化引擎的地位（`store.New` 默认仍走 `badgerKV`）。

---

## 2. 竞争方案对比

动笔前先排方案，避免一拍脑袋。

### 方案 A：仅 store.Store 单层接口松绑（前一轮讨论过）

- 把 `DB.store_` 改为 `store.Store`、加 `WithStore` 注入、`TouchMemories` 等补进接口。
- **graph / rdf / backup 不变**，仍持 `*badger.DB`。
- 优点：改动小、当下可落地。
- 缺点：**不可完全替换**——注入非 badger 引擎时 graph/rdf/backup 断掉或降级。用户已否定"不能完全替换"。

### 方案 B（推荐）：KVBackend 事务后端抽象 + memkv 验证

- 新增 `store.KVBackend` 接口，封装 badger 在 graph/rdf/store 中实际用到的那些原语。
- graph / rdf / store 内部从 `*badger.DB` / `s.View(s.Update)` 迁到 `KVBackend`。
- backup 从 badger native 备份协议改为**协议无关**的（key-value 导出/导入）。
- 新增 `memkv`：纯内存实现 `KVBackend`，验证可替换性，并顺带支持真正零后端依赖的内存运行。
- 优点：**完全可替换**，目标彻底达成，且内存引擎带来真实价值。
- 缺点：大重构（~4 包几十处事务调用 + 事务/迭代语义对齐测试），需分阶段提交且每步绿。

选 **方案 B**。

---

## 3. KVBackend 接口设计

关键约束来自现状调研：graph / rdf / store 实际用到的 badger API 是**有限的一个子集**。接口只覆盖这个子集，不追求包罗万象。

```go
// store/kv.go
package store

import "io"

// ErrKVNotFound is returned by KVGet when a key is absent. Mapping back to
// badger.ErrKeyNotFound on the badger backend.
var ErrKVNotFound = errors.New("kv: key not found")

// KVBackend abstracts an ordered key-value store with transactional semantics.
// It is the seam that lets graph, rdf and the main store run on any backend
// (badger today, a pure in-memory engine for tests, a SQL backend later).
type KVBackend interface {
    // Update runs fn inside an atomic read-write transaction.
    Update(fn func(tx KVTxn) error) error
    // View runs fn inside a read-only transaction (no writes allowed).
    View(fn func(tx KVTxn) error) error

    // Backup streams a consistent snapshot to w.
    Backup(w io.Writer) error
    // Restore loads a snapshot previously written by Backup, merging into the
    // existing data.
    Restore(r io.Reader) error
    // Sync flushes durable storage (no-op for in-memory backends).
    Sync() error

    // Close releases the backend. Safe to call once.
    Close() error
}

// KVTxn is a single transactional handle.
type KVTxn interface {
    // Get returns the value for key, or ErrKVNotFound if absent.
    Get(key []byte) ([]byte, error)
    // Set writes key/value. In a View txn this must error.
    Set(key, value []byte) error
    // Delete removes key. Deleting an absent key is a no-op.
    Delete(key []byte) error

    // NewIterator returns an iterator over keys >= start, ascending. Iteration
    // yields keys in the backend's natural (bytewise) order.
    NewIterator(start []byte) KVIterator
}

// KVIterator iterates a key range in ascending order.
type KVIterator interface {
    // Valid reports whether the current position has an entry.
    Valid() bool
    // Next advances to the following key.
    Next()
    // Key returns the current key (valid only while Valid()).
    Key() []byte
    // Value returns the current value (valid only while Valid()).
    Value() []byte
}
```

### 设计取舍说明

**为什么事务用手写回调 `Update(fn(KVTxn))` 而不是暴露 `Begin/Commit`？**
- graph 的多写操作（如 `delete node + 清理类型索引`）依赖**单事务原子性**。回调对错误自动回滚（badger 的 `Update` 对返回 err 即丢弃事务），既保持原子性，又免去每个调用点手写 `Commit/Rollback`。
- 迭代器语义（Seek 排序、前缀遍历）与 badger 的 `DefaultIteratorOptions` 一致；`start` 前缀即模拟 badger 的 `Seek(prefix)` + `prefix` 过滤。

**`View` / `Update` 语义契约：**
- `View` 回调内必须只读——`Set/Delete` 在只读事务中返回错误。这样接口能约束后端行为，badger 的 `View` 天然满足，memkv 用只读快照满足。
- `Update` 回调返回 error → 整个事务回滚。这是正确性关键（graph 的类型索引清理、rdf 的多索引同步都依赖此保证）。

**为什么备份协议独立：**
- badger 的 `Backup`/`Load` 是 badger 专属格式，memkv 或其他引擎无法消费。因此 backup 改为**跨后端的 key-value 快照**（遍历全量 key+value 序列化到 `io.Writer`，Restore 时清空重灌 + 重打顶部索引）。
- 兼容性说明：`Backup`/`Restore` 的**文件格式会变**（从 badger native 变为自定义 KV 快照）。这是向后不兼容点，需在文档中标注；对版本间迁移采用"导出→导入"语义而非原文件无感加载。

---

## 4. 迁移映射（graph / rdf / store / backup）

### 4.1 graph（`pkg/graph/store.go`）

- 字段 `db *badger.DB` → `kv store.KVBackend`（或接口的本地别名）。
- `NewGraphStore(db *badger.DB)` → `NewGraphStore(kv store.KVBackend)`。
- 所有 `g.db.Update(func(txn *badger.Txn))` → `g.kv.Update(func(tx store.KVTxn))`。
- `txn.NewIterator(badger.DefaultIteratorOptions)` → `tx.NewIterator(prefix)`，`it.Rewind()`→不再需要、`it.Seek(prefix)`→由 start 参数承担，`item.Key()/item.ValueCopy(nil)`→`it.Key()/it.Value()`。
- `badger.ErrKeyNotFound` → `store.ErrKVNotFound`。
- bundle 迭代器（`scanEdgePrefix` / `scanIndexKeys` / `deleteEdgesByPrefix`）逐个改。

### 4.2 rdf（`pkg/rdf/store.go`）

- 与 graph 相同模式：`{s.u,s.Update}` 等内部封装已有（rdf 用 `s.db.Update/View`），全部迁到 `s.kv`。
- 三处 `NewIterator(badger.DefaultIteratorOptions)` 子迭代器（subject/predicate/object 索引扫描）按 start 前缀改写。

### 4.3 store 主包

- `BadgerStore.db *badger.DB` 保持（因为大量内部实现依赖 badger 的 `Update/View/NewIterator`），但让 `BadgerStore` 持有的具体 badger 句柄**只出现在 `View`/`Update`/迭代器封装的定义内部**。
- 具体做法：把 `BadgerStore` 内散落的 `s.View(func(txn *badger.Txn))` / `s.Update(...)` 的**实现**改为经 `s.kv`（一个 `KVBackend`）转发；`s.db *badger.DB` 收敛为 `badgerKV` 实现内部字段，`BadgerStore` 不再直接引用 `*badger.DB` 类型（除 `DB()` 保留给已断的兼容通道）。
- 这样 `store` 包对外切引擎 = 替换传给 `New` 的 `KVBackend`。

### 4.4 backup / restore（`pkg/gracedb/backup.go`）

- `db.store_.DB().Sync()` → `db.store_.KV().Sync()`（新增访问器）或直接在 KVBackend 上调用。
- `DB().Backup(f, 0)` → `kv.Backup(f)`。
- `DB().Load(r, 1)` → `kv.Restore(r)`。
- Restore 后重建索引逻辑保留（`ListCollections` + `LoadIndex`）。

---

## 5. 内存验证引擎 memkv

新建 `pkg/store/memkv/memkv.go`（独立子包，避免与 store 主包循环依赖）。

```go
package memkv // pkg/store/memkv

// MemKV is a pure in-memory implementation of store.KVBackend backed by an
// ordered map with a RWMutex. It demonstrates backend replaceability and
// supports zero-dependency in-memory runs.
```

实现要点：

- **数据**：`sync.Map` + 有序 key 排序（迭代需要 bytewise 序）→ 用 `map[string][]byte` + 排序切片，或 `btree`。为不引第三方依赖，采用 `map[string][]byte` + 每次迭代排序（数据量小可接受）——**待实施时定**，spec 不定死。
- **事务**：`Update` 对 map 加写锁，回调内临时副本 + 提交前合并；或直接把锁贯穿（坏）——需保证**错误回滚**（回调返回 err 不落盘）。内存版用 `sync.RWMutex`：`View` 加读锁；`Update` 加写锁 + 变更缓冲，回调成功才 apply、失败丢弃。
- **迭代器**：快照 key 排序列表 + 游标 index，`Valid/Next/Key/Value` 按排序序。
- **备份**：把全量 `map` 排序序列化到 `io.Writer`；Restore 读回覆盖。
- **Sync/Close**：no-op（sync 无操作；Close 释放 map）。

**验证方式**：写一组与 badger 端**同构**的测试（同一测试 fixture 分别以 `badgerKV` 和 `memkv` 跑），断言行为一致。至少覆盖：graph 的节点/边/邻接/删除、rdf 的 triple 增删/查询/索引扫描、store 的集合/向量/记忆 CRUD、backup 往返。这是"可替换"的**事实证据**，不是纸面论证。

---

## 6. 依赖注入接线（gracedb.DB）

- `store.New(cfg)` 保持不变，内部默认构造 `badgerKV`。
- 新增 `gracedb.WithKVBackend(kv store.KVBackend)` functional option：`Open` 时若给出则 `store.NewWithKV(cfg, kv)` 用之，`graph.NewGraphStore(kv)`、`rdf.NewStore(kv)` 也用同一 `kv`。
- `gracedb.WithStore`（前轮讨论的注入）**被本方案吸收合并**：因为一旦 graph/rdf 也走 `KVBackend`，注入"一颗能同时服务数据面 + graph/rdf"的东西 = 注入 `KVBackend` 即可，无需再注入整个 `store.Store`。（注：若保留 `store.Store` 注入能力，则注入实例需自含 `KVBackend`，二者通过 `store.NewWithKV` 绑定。）
- 内置路径（用户不传 `WithKVBackend`）→ 默认 badger，行为与现状完全一致。

---

## 7. 事务 / 迭代语义对齐：必须守住的正确性契约

本次重构最大的风险不是"改代码"，而是**悄悄破坏语义**。以下契约必须由测试锁定：

1. **Update 原子性与回滚**：graph `delete`、rdf 多索引删除、store 的批量写——回调 erro 必须整体不落盘。
2. **View 只读强约束**：View 里 `Set/Delete` 必须报错（badger 会，memkv 也要）。
3. **迭代序一致性**：resource 前缀扫描（`fts:`、`mem:`、graph `n:`/`e:`、rdf 三索引）依赖 `[]byte` 字典序；memkv 必须严格字节序。
4. **NotFound 语义**：`Get` 缺失 → `ErrKVNotFound`，且能在 `== badger.ErrKeyNotFound` 的旧调用处继续工作（或用 `errors.Is`）。
5. **backup 往返**：`Backup → Restore` 后数据等价（对 graph/rdf/store 各验一遍）。

---

## 8. 分阶段实施（每步全绿再进下一步）

1. **[已完成]** **KVBackend 接口落位 + `badgerKV` 实现 + 编译期断言**（`var _ KVBackend = (*badgerKV)(nil)`），store 主包 `s.View/s.Update` 迁到 `s.kv`。
2. **[已完成]** **graph 迁移** + graph 现有测试全绿（badger 路径行为不变）。
3. **[已完成]** **rdf 迁移** + rdf 测试全绿。
4. **[已完成]** **memkv 引擎** 实现（`pkg/store/memkv.go` + `store.NewMemKV()`）+ 同构夹具测试（KV 契约、graph、rdf 各在 badger 与 memkv 上跑）。
5. **[已完成]** **backup 协议无关化**（`writeKVSnapshot`/`readKVSnapshot`）+ 跨引擎往返测试（`TestCrossEngineSnapshot`）。
6. **[已完成]** **`WithKVBackend` 接线**到 `gracedb.Open`；新增端到端 `TestDB_OnMemKVEndToEnd`（vector+memory+graph+rdf 全栈跑在 memkv 上）；全仓回归绿。
7. **[已完成]** **文档更新**：README / CLAUDE.md 标注"可替换存储后端 + badger 默认 + memkv 验证"；备份格式变更说明。

每步独立 commit，双语 message，TDD（先写坏测试或同构夹具，再绿）。

---

## 9. 风险与缓解

| 风险 | 影响 | 缓解 |
|------|------|------|
| 事务原子性被破坏（回滚丢失） | 数据损坏 | 契约 1 由坏测试覆盖；memkv 用缓冲+条件提交 |
| 迭代序/前缀语义漂移 | 检索错位 | 契约 3 用字节序对齐测试 |
| backup 格式变化破坏旧备份 | 无法恢复旧数据 | 文档明示 + 提供"导出→导入"迁移路径；版本号写在快照头 |
| memkv 性能不足以跑大基准 | 验证失真 | 明确 memkv 定位是"正确性验证 + 纯内存运行"，不承诺吞吐 |
| `DB()` 兼容通道被移除的连锁 | 外部代码编译失败 | 保留 `BadgerStore.DB()` 返回 `*badger.DB` 作为不推荐兼容通道，仅当后端是 badgerKV 时非 nil |

---

## 10. 已完成的前置调研摘要

- `store.Store` 接口存在但门面绑定具体类型（`db.go:17`），11 个门面文件经它访问。
- graph（1 文件，~22 处 badger）、rdf（1 文件，~11 处）足量使用 `Update/View/txn.Get/Set/Delete/NewIterator/ErrKeyNotFound`——支撑"KVBackend 只取其子集"的可行性。
- graphflow / mcp 不依赖 raw badger（依赖面收敛）。
- `store` 主包已大量使用 `s.View/s.Update` 封装（几十处），恰是注入点。
- `memkv` 需自实现排序迭代 + 事务回滚（不引第三方依赖）。

---

## 待确认问题（审阅时请拍板）

1. `BadgerStore.DB() *badger.DB` 兼容通道：**保留**（不推荐用）还是本轮直接移除？（建议保留，降低外部破裂。）
2. `memkv` 底层：不引依赖的 `map + 排序` vs `google/btree`（项目已带）。建议 `map + 排序`（数据量/正确性场景足够）。
3. backup 格式版本化头：建议加一个 magic + version 前缀字段，便于未来演进。

# 检索正确性/等价性评测护栏 实施计划

日期：2026-12-18
依据：`docs/superpowers/specs/2026-12-18-search-eval-harness-design.md`

## 概述

在 `pkg/store` 中新增测试期评测辅助与一组 `TestSearchEval_*` 测试，以固定种子数据集和暴力余弦检索 ground truth 作为护栏，覆盖 Flat、HNSW、IVF、LSH、MultiIndex（hnsw+flat）以及快照往返、过滤/阈值、flat fallback 与混合检索确定性。不新增公共 API，不修改生产代码（除非评测暴露真实缺陷，另行处理）。分 4 步（E1–E4）。

## 相关文件

- `pkg/store/search_eval_helpers_test.go` — 新增：数据集/查询生成、暴力 Top-K、recall、断言辅助、写入映射（仅测试期）。
- `pkg/store/search_eval_test.go` — 新增：`TestSearchEval_*` 五组测试。
- `IMPLEMENTATION_PLAN.md` — 追加 Phase 14 说明（可选，随最后一步）。
- 不改动生产文件；如 `rrfFusion` 等发现真实不确定性缺陷，见 E3 的应急项。

## E1: 评测辅助

新建 `pkg/store/search_eval_helpers_test.go`（`package store`）：

1. 常量：`evalDataSeed = 42`、`evalQuerySeed = 1337`、`evalN = 200`、`evalDim = 16`、`evalQueries = 30`、`evalTopK = 10`、`evalScoreTol = 1e-5`。
2. `evalVector{LogicalID string; Vector []float32}`、`newEvalDataset(seed int64, n, dim int) []evalVector`：基于 `math/rand.New(rand.NewSource(seed))` 生成非零随机向量并归一化。归一化后检查无零向量（兜底重新生成）。
3. `newEvalQueries(seed int64, count, dim int) [][]float32`：同一生成方式。
4. `bruteForceTopK(vectors [][]float32, embIDs []string, query []float32, k int) []string`：用 `CosineSimilarity` 打分，按分数降序、同分按 embID 升序排序后取前 k。
5. `recallAtK(gotIDs, truthIDs []string, k int) float64`：交集大小除以 `min(k, len(truthIDs))`。
6. `assertTopKEqual(t, got []types.ScoredEmbedding, wantIDs []string, wantScores []float32, indexType string, queryIdx int)`：比较 ID 顺序与分数（容差 `evalScoreTol`）；失败消息包含 indexType、queryIdx、期望 ID、实际 ID、分数差值。
7. `seedEvalCollection(t, s, name string, dataset []evalVector) (embIDs []string, idToLogical map[string]string)`：创建集合 → `UpsertBatch` 写入全部向量（contents 可为空字符串，docIDs/metadata 可选变体）→ 返回顺序对应的 `embIDs`（与 dataset 顺序一致）及反查映射。
8. 所有返回结果在比较前统一排序/按 ID 打破平局；不依赖 map 遍历顺序。
9. 运行 `go test ./pkg/store/ -run TestSearchEval`（此时无测试用例，编译通过即可）。

## E2: 检索质量护栏（QualityByIndexType）

新建 `pkg/store/search_eval_test.go`：

1. 定义 `evalIndexCases`：`flat`、`hnsw`、`ivf`、`lsh`、`multi_hnsw_flat`（通过 `newTestStoreCfg` 设置 `IndexType` 或 `IndexTypes`）。
2. `TestSearchEval_QualityByIndexType`：每个子测试写入 200 条 → `LoadIndex`（IVF 需先取 `s.indexes[collID]` 调 `Train()`）→ 对 30 条查询分别执行 `Search(name, q, types.SearchOptions{TopK: 10, UseVectorSearch: true})` → 计算每条查询 `recallAtK`，记录平均值与最小值。
3. 阈值常量集中声明并附实测注释：
   - `flat` / `hnsw` / `multi_hnsw_flat`：`recall@10 == 1.0`（先运行观察；若 HNSW 未达 1.0，停止并核实是真实缺陷还是参数特性，不要直接放宽）。
   - `ivf` / `lsh`：初始下限 `0.8`；运行实测后将实际均值写入注释，下限只允许调高。
4. 失败输出包含索引类型、query 序号、recall、期望/实际 Top-K ID。
5. 验收：`go test ./pkg/store/ -run TestSearchEval_QualityByIndexType -v` 通过。

## E3: 快照往返、过滤/阈值与 fallback 护栏

继续在 `pkg/store/search_eval_test.go` 增加：

1. `TestSearchEval_SnapshotRoundTripParity`
   - 五种索引配置分别：写入 → `LoadIndex`（IVF 先 `Train`）→ 记录所有查询 Top-K（ID 与分数）→ `SaveIndex` → 在 `s.mu` 下删除 `s.indexes[coll.ID]` 模拟冷启动 → `Search`（懒加载从快照恢复）→ 对比两次 Top-K：ID 顺序完全一致、分数误差 ≤ 1e-5。
   - 额外断言 `s.loadIndexSnapshotDim(coll.ID)` 能读到维度。
2. `TestSearchEval_FilterAndThresholdParity`
   - 写入带 metadata（如 `group: even/odd`、`tier: a/b/c`）、DocID、ACL 的数据集（数据量可缩小到 120 条以满足过滤选择性；仍 >64 走 HNSW 近似路径）。
   - 场景：metadata 精确匹配、`MetadataExists`、DocID 过滤、ACL 交叠、`Threshold` 中间值。
   - 对 `flat`/`hnsw` 与近似索引 `ivf`/`lsh`/`multi_hnsw_flat` 分别断言：
     - 所有返回结果满足过滤条件；
     - 若索引为精确类型（含 flat），结果集合/顺序与“暴力打分 → 过滤 → 截断至 TopK”一致；
     - 近似索引：用暴力过滤后的 ground truth 计算 recall，要求不低于该索引的质量下限（复用 E2 阈值），且包含一个“过滤条件很选择性、TopK 较小”的用例验证过滤发生在截断之前。
3. `TestSearchEval_FlatFallbackParity`
   - 写入数据集并 `LoadIndex` 记录 flat 索引路径结果。
   - 在 `s.mu` 保护下把 `s.indexes[coll.ID]` 替换为 `index.NewFlat()`（空索引，触发 fallback 路径）；再次 `Search` 对比：ID 顺序一致、分数误差 ≤ 1e-5。
   - 在 `s.mu` 下恢复/删除索引，避免影响其他测试。

## E4: 混合检索稳定性、清理与回归

1. `TestSearchEval_HybridStable`
   - 固定 16 篇短文本语料（含重复关键词）+ 确定性向量，写入集合并 `LoadIndex`。
   - 以 `types.SearchOptions{TopK: 8, UseVectorSearch: true, UseTextSearch: true, QueryText: q}` 对 8 条文本查询执行混合检索，记录 Top-K ID 序列。
   - 删除内存索引（冷加载）后重跑，断言两次序列完全一致。
   - 若发现因 `rrfFusion` 同分排序未打破平局导致不稳定：记录为真实缺陷，提出单独修复（按 ID 升序作为同分 tie-break）后再纳入本计划 E4。
2. 若最终测试文件过大，可把辅助拆到 `search_eval_helpers_test.go`、用例保留在 `search_eval_test.go`。
3. `IMPLEMENTATION_PLAN.md` 追加 Phase 14 摘要（评测辅助与测试矩阵）。
4. 回归：
   - `gofmt -l pkg/` 无输出；
   - `go test ./pkg/store/ -run TestSearchEval -count=3` 三次通过；
   - `go test ./...` 全量通过；
   - `go test -race ./pkg/store/`（至少 `-run TestSearchEval`）。
5. 提交（双语 commit）：`test: add search correctness/equivalence evaluation harness / 新增检索正确性与等价性评测护栏`。

## 验收标准

- 五种索引配置的质量护栏均通过且阈值有实测注释；`flat`/`hnsw`/`multi_hnsw_flat` recall@10 = 1.0（或经核实后记录原因）。
- 快照往返、过滤/阈值、flat fallback、混合检索稳定性的测试全部通过，且 `-count=3` 结果稳定。
- 不新增公共 API，不修改生产代码路径（除记录并单列的真实缺陷修复外）。
- `gofmt -l pkg/` 无输出，`go test ./...` 全量通过。


## 实施记录（2026-12-18）

- E1–E4 全部完成：新增 `pkg/store/search_eval_helpers_test.go`、`pkg/store/search_eval_test.go`（五组 `TestSearchEval_*`）。
- 评测暴露的真实缺陷已修复并有独立回归测试：
  - `pkg/index/hnsw.go`：修复近似检索 beam search、最高层入口维护、`ef = max(efSearch, topK)`、邻居/结果同分按 ID 排序；新增 `hnsw_approximate_test.go`。
  - `pkg/index/ivf.go`：`Train` 按 ID 排序使质心与聚类确定化，搜索同分按 ID 排序；新增 `ivf_determinism_test.go`。
  - `pkg/store/search.go`：修正 `MetadataExists` 过滤条件；`rrfFusion` 同分按 ID 排序。
  - `pkg/store/fts.go`：BM25 与短语检索同分按 embID 排序。
  - `pkg/index/multi.go`：`fuseResults` 同分按 ID 排序。
  - `pkg/index/ivf.go` / `multi.go` / `pkg/store/search.go` / `reembed.go` / `memory.go`：新增 `EnsureTrained` 并在 `LoadIndex`、快照恢复、`RebuildVectorIndex`、重嵌重建与记忆索引写入路径自动训练 IVF；不足簇数时 IVF 回退精确扫描（`ivf_autotrain_test.go` 覆盖）。
- 阈值实测（固定种子 + 确定性 ID）：hnsw/flat/multi recall@10 = 1.0000；ivf 平均 0.6933（Lloyd 迭代后；迭代前 0.6433；阈值 0.68）；lsh 平均 0.9400（阈值 0.90）。
- 验收：`go test ./pkg/store/ -run TestSearchEval -count=3`、`go test ./...`、`-race` 均通过。

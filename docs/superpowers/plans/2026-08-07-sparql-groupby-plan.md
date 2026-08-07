# SPARQL GROUP BY / 聚合 / AS / HAVING — 实施计划

> 依据：`docs/superpowers/specs/2026-08-07-sparql-groupby-design.md`
> 日期：2026-08-07
> 方法：TDD（红→绿→重构），真实 `go test` 验证；每阶段独立 commit，双语 message。

---

## 现状关键事实（读代码确认）

- 求值主链在 `pkg/rdf/store.go` 的 `SPARQLSelect`：解析 → 每个 whereGroup 调 `evalGroup` → `mergeBindings` 并 → 投影 → **FILTER → ORDER BY → OFFSET → LIMIT** 链。
- 解析在 `pkg/rdf/sparql.go` 的 `parseSimplifiedSPARQL`。返回 `([]whereGroup, []string, solutionModifiers, error)`；`solutionModifiers` 现含 `FilterVar/FilterOp/FilterVal/OrderVar/OrderDesc/Offset/Limit`。
- `solutionModifiers` 由 `parseTailModifiers(query)` 填充（regex：`orderByRe/offsetRe/limitRe`），同时返回 WHERE 闭括号索引 `close`，`whereClause := query[whereStart+1:bodyEnd]`。
- **SELECT 变量提取目前只看 `?`/`$` 开头的裸 token**（`sparql.go:55-63`）：`SELECT (COUNT(?o) AS ?c) ?s` 里的 `(COUNT(?o)...)` 会被忽略、`?c`/`?s` 会被当成普通变量——这正好暴露了缺口：聚合表达式要从 SELECT 里剥离、且不能把它们当成分组前就存在的绑定。
- `projection` 阶段在 `store.go` 按 `variables` 从 binding 里拷贝投影键。
- 行模型 `[]map[string]Term`；分组键需要为此结果集做 `map[string][]map[string]Term` 分组。
- 聚合语义基于现有 `compareTerms`（`store.go:483`，数值先比、否则字符串比）与 `parseFloat`（`store.go:500`）。
- 现有测试：`sparql_modifiers_test.go`（FILTER/ORDER/LIMIT）、`sparql_offset_test.go`、`sparql_union_test.go`、`sparql_optional_test.go`，全部用 `seedNames/namesOf` 等 helper。新增测试沿用 helper 风格。

> **解析缺口确认**：聚合投影 `(COUNT(?o) AS ?c)` 需要在 SELECT 阶段（而非 tail）提取。`parseSimplifiedSPARQL` 的 selectPart 现在用 `strings.Fields` 直接切，会把 `(COUNT(?o)` 和 `AS` 和 `?c)` 切成三个 token——需要重写为能识别 `(expr AS ?alias)` 括号组的扫描，把其中表达式剥离、`?s` 这类普通变量加入 `variables`。

---

## 阶段 1：GROUP BY + 7 聚合 + AS 投影（核心）

**目标**：无 HAVING 的完整支持：`GROUP BY ?x`、`(COUNT(*|?o) AS ?a)` 等 7 聚合、无 GROUP BY 时隐式单组。

### 1a. TDD 测试（先红）：`pkg/rdf/sparql_aggregate_test.go`

新增 `seedFactsFixture(t,s)` helper：若干 `(item, type, value)` 风格三元组，便于分组断言。例如每个 item 一个 `type`、若干带数值的 property。测试断言：

1. **分组 COUNT**：`SELECT ?type (COUNT(?item) AS ?c) WHERE { ?item <#type> ?type } GROUP BY ?type` → 每组 `?c` 正确。
2. **分组 SUM/AVG**：`SELECT ?type (SUM(?v) AS ?s) (AVG(?v) AS ?a) WHERE { ?item <#type> ?type . ?item <#val> ?v } GROUP BY ?type` → 数值和/均值正确。
3. **MIN/MAX**：组内极值正确（用 mixed 数值验证字符串/数值比较走 `compareTerms`）。
4. **GROUP_CONCAT**：`(GROUP_CONCAT(?v) AS ?gc)` → 组内值空格拼接。
5. **SAMPLE（首行）**：`(SAMPLE(?v) AS ?sm)` → 组内首条绑定的值。
6. **隐式单组**：`SELECT (COUNT(*) AS ?t) WHERE {...}`（无 GROUP BY）→ 返回 1 行，`?t`=总行数。
7. **COUNT(*) vs COUNT(?o)**：部分行缺 `?o` 绑定时，`COUNT(*)` 计全部、`COUNT(?o)` 只计绑定非空。
8. **AS 投影键**：返回的 map key 是 `?c`/`?s` 别名，不是 `?item` 原变量。
9. **组合**：`GROUP BY` + 既有 `ORDER BY ?c DESC` + `LIMIT` → 分组合并后排序截断正确（验证求值顺序：聚合→投影→FILTER→ORDER→OFFSET→LIMIT）。
10. **分组变量投影约束**：`GROUP BY ?type` 但 SELECT 只有聚合别名（`SELECT (COUNT(?item) AS ?c)` 无 `?type`）→ 报错（约束：GROUP BY 变量必须出现在 SELECT）。
11. **非数值静默跳过**：SUM/AVG 遇到不可解析数值的词项（如 IRI 或非数字字面量）跳过，不报错、不 panic。

### 1b. 实现

**`pkg/rdf/sparql.go`**：

- 新增类型（放 `sparql.go` 或新 `aggregate.go`）：
  ```go
  type aggregateExpr struct {
      fn    string // COUNT | SUM | MIN | MAX | AVG | GROUP_CONCAT | SAMPLE
      varOr string // 输入变量 "?o"，或 "*"（仅 COUNT）
      asVar string // 别名，去掉前导 "?"，如 "c"
  }
  ```
- `solutionModifiers` 增字段：`GroupVars []string`、`Aggregates []aggregateExpr`。
- 重写 **SELECT 变量 + 聚合提取**：在 `parseSimplifiedSPARQL` 里对 `selectPart` 做一次括号感知扫描：
  - 遇到 `(expr AS ?alias)` 组 → 解析 `expr` 为 `fn(varOr)`（`COUNT(*)` 特判），取 `?alias` 记为 `aggregateExpr`；`alias` 加入投影变量（用 `?`+alias）。
  - 遇到裸 `?`/`$` token → 加入 `variables`（现有行为）。
  - `*`（`SELECT *`）维持现状（若有）。
  - 该扫描要求括号平衡、`AS` 大小写不敏感；复用 `findCloseBrace` 找组边界。
- `parseTailModifiers` 增 GROUP BY 解析：扫 tail 中 `GROUP BY <var>[,<var>...]`（regex 或手工），填充 `GroupVars`。

**`pkg/rdf/store.go`**：

- 新增 `execGrouped(bindings []map[string]Term, mods *solutionModifiers) []map[string]Term`，在投影**之后**、FILTER 之前插入 `SPARQLSelect` 主链。逻辑：
  1. 无 `Aggregates` 且无 `GroupVars` → 原样返回（不改变现状路径）。
  2. 有聚合（无论是否有 GroupVars）→ |
     - 分组键拼接：无 GroupVars 时为单一空键（隐式单组）。
     - 每组：对每个 `aggregateExpr` 求值 -> `map[alias]Term`；组键变量从同组首条 binding 取值。
     - 汇总每组为一条新 binding：组键变量 + 聚合别名；覆盖原 `bindings`（用于后续 FILTER/ORDER 链）。
  3. `GroupVars` 存在但无 Aggregates → 按 GROUP BY 去重分组（同键合并）。
- 新增 `applyGroupVars`：`GROUP BY ?type` 而 `?type` 不在 SELECT 的投影别名/变量里 → 返回错误。**校验点**：从 `mods.GroupVars` 逐个检查 `variables`（投影后）是否含该变量，缺则 `error`。
- 新增聚合函数实现（放 `store.go` 或新 `aggregate.go`）：
  - `aggCount(bindings, varOr)`：`*`=len；否则统计绑定值非 nil/非空。
  - `aggSum` / `aggAvg`：遍历，`parseFloat` 成功的累加、计数；非数值跳过；AVG 除数为 0 时给 0 或留空。
  - `aggMin`/`aggMax`：用 `compareTerms` 遍历取极值。
  - `aggGroupConcat`：按绑定顺序 `strings.Join(values," ")`。
  - `aggSample`：首条绑定值。
  - 纯数值聚合（SUM/AVG）结果为数值类型（NewLiteral 数值字符串）。
- 别名映射记住 `alias → ?alias`，保证结果 map 键带 `?`。

**验证**：`go test ./pkg/rdf/ -run Aggregate -count=1` 绿；`go build ./...`；`go vet ./pkg/rdf/`。

### 1c. commit
`feat: add SPARQL GROUP BY with seven aggregate functions and AS projection / 为 SPARQL 添加分组聚合与别名投影`

---

## 阶段 2：HAVING 过滤

**目标**：`HAVING <cond>` 对聚合后的组结果二次过滤（可引用聚合别名 / 与字面量比较）。

### 2a. TDD 测试（先红）：`pkg/rdf/sparql_having_test.go`

1. **聚合比较**：`SELECT ?type (COUNT(?item) AS ?c) ... GROUP BY ?type HAVING (COUNT(?item) > 1)` → 只返回计数>1 的类型组。
2. **别名比较**：同一个查询用 `HAVING (?c >= 2)`（引用 `AS ?c` 别名）→ 等效结果。
3. **过滤原分组保留**：被 HAVING 淘汰的组不影响别的组；`WHERE` 无匹配组时不报错、返回空。
4. **别名在结果**：通过 HAVING 后，结果投影仍只含 GROUP BY 变量 + 聚合别名。

### 2b. 实现

- `solutionModifiers` 增 `*havingExpr`（`lhs string`/`op string`/`rhs string`，`lhs` 可为聚合调用 `(COUNT(?x) AS ?c)` 的别名或裸变量）。
- `parseTailModifiers` 增 HAVING 解析：识别 `HAVING (...)`,用 `parseFilterExpr` 风格解析内部比较（复用现有 `op` 列表与 `parseTerm`，但左侧允许是别名）。
- `execGrouped` 在生成组结果后、返回前套一层 HAVING 过滤：对每组结果 binding，把 `lhs`（别名 → 该 binding 的值；聚合调用 → 先对同组求值拿值）与 `rhs` 用 `evalFilter` 比较；不满足的组丢弃。
- HAVING 必须发生在投影之后、FILTER 之前（顺序见 spec）。

**验证**：`go test ./pkg/rdf/ -run Having -count=1` 绿；`go build ./...`。

### 2c. commit
`feat: add SPARQL HAVING filter on aggregated groups / 为 SPARQL 分组添加 HAVING 过滤`

---

## 阶段 3：文档与全仓回归

### 3a. 文档
- `docs/api-reference.md`：RDF/SPARQL 一节补充 GROUP BY + 7 聚合 + AS + HAVING 的说明与示例代码。
- `README.md` / `README_CN.md`：成熟度表 SPARQL 行更新（新增 GROUP BY/聚合/HAVING）；示例增补一个分组聚合查询片段。

### 3b. 全仓回归
- `go test ./...` 全绿。
- `go vet ./...`、`gofmt -l .` 干净。

### 3c. commit
`docs: document SPARQL GROUP BY, aggregation and HAVING / 文档化 SPARQL 分组聚合与 HAVING`

---

## 验收清单（终态）

- [ ] `go test ./...` 全绿。
- [ ] 阶段 1 的 11 个聚合测试 + 阶段 2 的 4 个 HAVING 测试全部 RED→GREEN 通过。
- [ ] 求值顺序正确：聚合→HAVING→投影→FILTER→ORDER BY→OFFSET→LIMIT。
- [ ] 既有 FILTER/UNION/OPTIONAL/OFFSET/LIMIT 测试不回归。
- [ ] 每阶段独立双语 commit，每步保持全绿再进下一步。
- [ ] 全仓 `go vet` / `gofmt` 干净。

---

## 实现中需确认的公开/内部 API

- **SELECT 表达式组扫描**：`parseSimplifiedSPARQL` 现用 `strings.Fields(selectPart)`（`sparql.go:56`），需改为括号感知扫描以识别 `(fn(?) AS ?)`。确认 `findCloseBrace` 可复用（它处理引号/尖括号平衡，SELECT 内无引号/尖括号问题）。
- **`variables` 语义**：现作为投影键列表。阶段 1 后它=普通 SELECT 变量 + 聚合别名（两者都进投影）。分组校验以它为准。
- **`COUNT(*)` 中 `*` 解析**：`tokenizeSPARQL` 会把它当单个 token `*`，需在聚合表达式解析里特判 `COUNT(*)`。
- **聚合结果类型**：SUM/AVG 产数值字面量；COUNT 产整数；MIN/MAX/GROUP_CONCAT/SAMPLE 保持原词项类型。沿用 `compareTerms`/`parseFloat` 语义保证与现有 FILTER/ORDER 一致。

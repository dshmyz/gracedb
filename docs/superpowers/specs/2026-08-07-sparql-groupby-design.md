# SPARQL GROUP BY / 聚合 / AS / HAVING 设计

## 背景与目标

gracedb 的 `pkg/rdf` 已实现简化 SPARQL SELECT/ASK，支持 FILTER（比较）、ORDER BY、
OFFSET、LIMIT、`{...} UNION {...}` 析取与 `OPTIONAL { }` 左外连接组（见
`docs/api-reference.md` RDF/SPARQL 一节，及 `pkg/rdf/sparql.go` / `store.go`）。

评估点名的完整 SPARQL 1.1 短板中，尚缺 GROUP BY 与聚合这一块。本设计为现有
简化引擎增量补齐：**GROUP BY 分组 + 7 个聚合函数 + `(expr AS ?alias)` 投影 + HAVING 过滤**。

### 调研结论：不引第三方库

考察 Go 生态最知名的两个 SPARQL 库，均不适用，故自研：

| 库 | 版本 | 定位 | 为何不用 |
|----|------|------|----------|
| `github.com/knakk/sparql` | 2024-01（725 行） | **SPARQL 协议 HTTP 客户端**：把查询 POST 到远程 endpoint，再解码 `sparql-results+json` 结果。源码不含任何 GROUP/HAVING/COUNT/SUM/... 实现字符。 | 不解析、不求值、无聚合，且接我们的 KVBackend 需自建 HTTP endpoint，等于重写引擎 |
| `github.com/knakk/rdf` | 2026-03（活跃） | RDF 术语/三元组模型 + N-Triples/Turtle 编解码 | 质量不错，但我们已有自有 `pkg/rdf` 模型，无需引入 |

完整 SPARQL 引擎（Apache Jena、RDF4J）为 Java 生态，无法嵌入 Go。故分类的
`GROUP BY` 采用**自研增量扩展**，在现有架构主线上叠加。

## 语义：标准 SPARQL 1.1 求值顺序

```
WHERE → GROUP BY → HAVING → 聚合投影(SELECT) → FILTER → ORDER BY → OFFSET → LIMIT
```

关键点：**聚合发生在 SELECT 投影之前**，因此：
- `SELECT (COUNT(?o) AS ?c) WHERE {...}` —— 无 GROUP BY 时整个结果集作为**单一隐式组**，返回一行。
- `SELECT ?s (COUNT(?o) AS ?c) WHERE {...} GROUP BY ?s` —— `?c` 按 `?s` 分组分别计数。
- 投影仅允许：GROUP BY 变量 + 聚合别名（+ `*`）。

## 语法扩展

沿用现有字符串解析（无独立 lexer），在 `parseSimplifiedSPARQL` 输出上新增结构：

```go
// pkg/rdf/sparql.go 新增
type aggregateExpr struct {
    fn    string // COUNT | SUM | MIN | MAX | AVG | GROUP_CONCAT | SAMPLE
    varOr string // 聚合输入：?o，或 "*"（仅 COUNT）
    asVar string // AS ?alias（去掉前导 ?）
}

type solutionModifiers 内新增字段：
    GroupVars    []string          // GROUP BY ?a ?b
    Aggregates   []aggregateExpr   // SELECT (expr AS ?alias) 提取
    HavingFilter *havingExpr       // HAVING ...（可选）
```

`parseTailModifiers` 负责解析 WHERE 之后的修饰符链，识别 `GROUP BY <var>[,<var>...]`、
`HAVING <条件>`（可包含聚合比较，见下），与既有 ORDER BY / OFFSET / LIMIT 并存。

`HAVING` 条件形式与现有 FILTER 一致：
- `HAVING (COUNT(?o) > 1)` —— 引用聚合别名式（比较数为字面量）
- `HAVING (?alias <op> <值>)` —— 引用投影别名
- `op` ∈ `= != < <= > >=`

## 求值流程（`store.go` 新增 `execGrouped`）

```
[主语绑定列表]（既有 evalGroup 产出 []map[string]Term）
   │ 1. 按 GroupVars 分组：key = 各分组变量值拼接 → []map[string]Term
   │ 2. 每组对每个 aggregationExpr 求值 → 组内聚合值（map[alias]Term）
   │ 3. 组键变量值 + 聚合别名 → 重建每组一条结果 binding
   │ 4. HAVING 过滤：对组结果二次过滤（可引用聚合别名）
   └→ 进入既有 FILTER → ORDER BY → OFFSET → LIMIT 链
```

无 `GROUP BY` 但有聚合函数：视为单一隐式组；
无聚合函数时不做变化（GROUP BY 无意义场景仍按组投影）。

### 聚合函数语义（已锁定）

| 函数 | 行为 |
|------|------|
| `COUNT(*)` | 组内行数 |
| `COUNT(?o)` | 组内 `?o` 绑定非空的行数（未绑定不计） |
| `SUM(?o)` | 组内数值总和；非数值项**静默跳过** |
| `AVG(?o)` | 组内数值均值；非数值项静默跳过 |
| `MIN(?o)` / `MAX(?o)` | 按现有 `compareTerms` 词项比较序取极值 |
| `GROUP_CONCAT(?o)` | 组内值按绑定顺序拼接，**默认空格分隔** |
| `SAMPLE(?o)` | 组内**首行**的值 |

约束：
- `GROUP BY` 变量必须出现在 SELECT 中（否则报错）——保证只投影分组键 + 聚合别名。
- `HAVING` 作为**第二阶段**实现（见实施分期），第一版不实现其解析，但设计预留其位置。

## 实施分期

- **阶段一（核心）**：GROUP BY 分组 + 7 聚合 + `AS ?alias` 投影 + 隐式单组。
- **阶段二**：HAVING 过滤（解析 + 求值）。

## 测试计划（TDD，RED→GREEN）

新增 `pkg/rdf/sparql_aggregate_test.go`（阶段一）+ `pkg/rdf/sparql_having_test.go`（阶段二）：

- 多个 `?type` 分组，每种 `COUNT/SUM/AVG/MIN/MAX` 正确。
- 无 GROUP BY 的 `COUNT(*)` 返回单行。
- `AS ?alias` 投影，别名进入结果键。
- `GROUP_CONCAT` 空格拼接、`SAMPLE` 首行。
- 非数值 SUM/AVG 静默跳过。
- 未绑定 `?o`：`COUNT(?o)` 不计，`COUNT(*)` 计（STAR）。
- 与既有 FILTER / ORDER BY / OFFSET / LIMIT 组合，验证顺序。
- （阶段二）HAVING 过滤组。
- 全仓回归 + `go vet` + `gofmt` 干净。

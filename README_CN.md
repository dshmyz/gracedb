# gracedb

Go 嵌入式 AI 记忆 + 知识图谱数据库

## 成熟度

gracedb 的核心引擎已相当成熟：存储、向量检索、全文检索、语义记忆、图、RDF 与 MCP 接口均有实现，并有近万行 Go 测试与基准测试覆盖。构建于其上的高级 AI 工作流仍是简化实现或需要调用方注入能力，且整体尚未在生产负载下验证。更适合本地应用、实验和受控内部场景；生产使用前应结合实际负载继续做稳定性和恢复验证。

### 相对稳定的核心能力

Embedder 接口、文本自动向量化、Quick 接口、向量 CRUD、HNSW/IVF/Flat/LSH 四种索引、全文检索、Metadata 过滤、语义 Agent Memory、知识存储、会话/文档管理、备份/恢复、OpenTelemetry。

### 实验性或简化能力

| 能力 | 当前状态 |
|------|----------|
| LLM 驱动实体提取 | 内置为规则/启发式实现，调用方可注入 LLM extractor。 |
| LLM Reflect | 内置为规则版，调用方可注入 LLM reflector。 |
| SPARQL | SELECT/ASK 支持 FILTER（比较）、ORDER BY、OFFSET、LIMIT、`{...} UNION {...}` 析取与 `OPTIONAL { }` 左外连接组、`GROUP BY` 及 7 个聚合函数（`COUNT/SUM/MIN/MAX/AVG/GROUP_CONCAT/SAMPLE`）、`AS` 别名投影与 `HAVING` 组过滤；尚不支持完整 SPARQL 1.1（子查询内聚合、联邦查询等）。 |
| GraphRAG 工作流 | 提供可组合流水线原语，不是完整托管 RAG 产品。 |
| 索引恢复 | 向量持久化后重启可检索；索引首次搜索时惰性加载（快照或从向量重建），快照损坏时自动从向量重建；生产场景仍建议按负载补充崩溃/恢复验证。 |

---

## 文档

| 文档 | 内容 |
|------|------|
| [入门指南](docs/getting-started.md) | 安装、配置、快速开始、常见问题 |
| [API 参考](docs/api-reference.md) | 完整 API 接口、数据类型、存储键格式 |
| [架构概述](docs/architecture.md) | 分层架构、数据流、索引体系、扩展点 |
| [模块说明](docs/modules.md) | 各子包职责、关键类型、依赖关系 |
| [实施计划](IMPLEMENTATION_PLAN.md) | 分阶段开发路线图 |
| [记忆系统进阶](docs/advanced-memory.md) | 记忆强度模型、提炼合并、分层唤醒、FTS 重建 |

## 特性

- **向量检索** — HNSW / IVF / Flat / LSH 多种索引，支持余弦相似度搜索
- **全文检索** — 中文分词 + 停用词过滤 + Levenshtein 模糊匹配 + RRF 混合融合
- **知识存储** — 自动分块 + FTS 索引 + 按文档聚合检索
- **Agent Memory** — scope/namespace/TTL 隔离，支持语义 + 词法混合检索
- **属性图** — 节点/边 CRUD，BFS/DFS/最短路径遍历
- **RDF/SPARQL** — N-Triples 导入导出，SPARQL SELECT/ASK，GROUP BY 聚合，RDFS 推理，SHACL 验证
- **GraphRAG 工具集** — 9 个开箱即用工具，供 LLM 编排调用
- **MCP 服务** — 完整 Model Context Protocol 服务器（工具 + 资源 + 提示词 + 能力协商），stdio 传输
- **备份/恢复** — Badger native 全量备份
- **OpenTelemetry** — 核心操作自动 span 和指标上报
- **KnowledgeMemory** — 融合记忆+知识召回，支持 Reflect/Consolidate
- **AutoRetain** — 对话中自动提取事实并存储
- **维度与模型安全** — 向量记录维度与模型身份，读写/检索不一致时返回类型化错误，`Reembed*` 可迁移旧数据

## 快速开始

```bash
go get github.com/dshmyz/gracedb
```

```go
package main

import (
    "fmt"
    "log"

    "github.com/dshmyz/gracedb/pkg/gracedb"
)

func main() {
    // 打开数据库
    db, err := gracedb.Open("/tmp/gracedb-data")
    if err != nil {
        log.Fatal(err)
    }
    defer db.Close()

    // 创建集合
    coll, _ := db.CreateCollection("my_docs")
    fmt.Println("created:", coll.Name)

    // 插入向量
    vec := []float32{0.1, 0.2, 0.3, 0.4, 0.5, 0.6, 0.7, 0.8}
    embID, _ := db.Upsert("my_docs", "doc-1", vec, "Hello world", nil, nil)
    fmt.Println("embedded:", embID)

    // 搜索
    results, _ := db.Search("my_docs", vec, gracedb.SearchOptions{
        TopK:            5,
        UseVectorSearch: true,
    })
    fmt.Println("found:", len(results), "results")

    // 备份
    db.Backup("/tmp/gracedb-backup.db")

    // Quick 接口
    q := db.Quick()
    id, _ := q.AddToCollection(ctx, "my_docs", vec, "Quick add")
    fmt.Println("quick add:", id)
}
```

## 配置

```go
db, _ := gracedb.Open("/tmp/data",
    gracedb.WithIndexType("hnsw"),                      // hnsw / ivf / flat / lsh
    gracedb.WithIndexTypes([]string{"hnsw", "lsh"}),    // 多索引混合搜索
    gracedb.WithSimilarity("cosine"),                   // cosine / euclidean
    gracedb.WithEmbedder(myEmbedder),                   // types.Embedder 接口实现
    gracedb.WithVectorDim(1536),                        // 可选：固定并校验期望维度
    gracedb.WithEmbedderModel("text-emb-3"),            // 可选：模型身份（或实现 types.ModelIdentifier）
    gracedb.WithIVFConfig(10, 3),                       // 可选：IVF 簇数、每查询探测簇数（1 <= probes <= clusters）
    gracedb.WithHNSWConfig(16, 64, 50),                 // 可选：HNSW M、EfConstruction、EfSearch
)
```

## 架构

```
┌─────────────────────────────────────────────┐
│                gracedb.DB                    │  ← 门面层
│  Quick / Toolbox / Backup / Trace / Ontology │
├─────────────────────────────────────────────┤
│              KnowledgeMemory                 │  ← Recall/Reflect/Consolidate
│  AutoRetain / GroupAggregate                 │
├─────────────────────────────────────────────┤
│              BadgerStore                     │  ← 持久化层 (含内存索引)
│  CRUD / Search / FTS / Index / Aggregation   │
├─────────────────────────────────────────────┤
│              GraphStore / RDF                │  ← 图引擎
│  Nodes/Edges/Traversal/SPARQL/RDFS/SHACL     │
├─────────────────────────────────────────────┤
│              Badger v4                       │  ← 存储引擎
│  LSM-tree / MVCC / ACID                      │
└─────────────────────────────────────────────┘
```

## 使用示例

### 知识管理

```go
record, _ := db.SaveKnowledge("docs", "wiki-1", "Go 语言",
    "Go 是一种静态类型、编译型编程语言...",
    gracedb.KnowledgeSaveRequest{ChunkSize: 500, ChunkOverlap: 50})

resp, _ := db.SearchKnowledge("docs", "编程语言", 5)
```

### Agent Memory

```go
db.SaveMemory(types.MemorySaveRequest{
    MemoryID:  "mem-1",
    Content:   "用户喜欢 Go 语言",
    Scope:     "user",
    UserID:    "user-123",
    Namespace: "preferences",
    TTLSeconds: 3600,
})
```

### KnowledgeMemory 召回/反思/固化

```go
km := db.KnowledgeMemory(nil) // nil = 使用规则版反射器

// 召回：融合记忆 + 知识 + 图展开
resp, _ := km.Recall(ctx, knowledge.KnowledgeMemoryRecallRequest{
    Query:         "用户有什么偏好？",
    TopKMemories:  5,
    TopKKnowledge: 4,
    MaxHops:       2,
})

// 反思：合成结构化摘要
reflection, _ := km.Reflect(ctx, knowledge.KnowledgeMemoryReflectRequest{
    Query: "用户偏好",
})

// 固化：存储摘要 + 可选晋升为知识
consolidated, _ := km.Consolidate(ctx, knowledge.KnowledgeMemoryConsolidateRequest{
    Reflect: knowledge.KnowledgeMemoryReflectRequest{Query: "用户偏好"},
    PromoteToKnowledge: true,
})
```

### 属性图

```go
g := db.Graph()
g.UpsertNode(&graph.GraphNode{ID: "person-1", Type: "person"})
g.UpsertNode(&graph.GraphNode{ID: "lang-1", Type: "language"})
g.UpsertEdge(&graph.GraphEdge{
    FromNodeID: "person-1", ToNodeID: "lang-1",
    Type: "likes", Weight: 1.0,
})

nodes, edges, _ := g.GetNeighbors("person-1", graph.NeighborOptions{Direction: "out"})
```

### RDF/SPARQL

```go
rdf := db.RDF()
rdf.UpsertTriple(&rdf.Triple{
    Subject:   rdf.NewIRI("http://example.org/person/1"),
    Predicate: rdf.NewIRI("http://example.org/likes"),
    Object:    rdf.NewIRI("http://example.org/lang/go"),
})

results, _ := rdf.SPARQLSelect(`SELECT ?s ?p ?o WHERE { ?s ?p ?o . }`)

// 解决方案修饰符：FILTER、ORDER BY、LIMIT
top, _ := rdf.SPARQLSelect(
    `SELECT ?person ?name WHERE { ?person <http://schema.org/name> ?name FILTER(?name >= "A") } ORDER BY DESC(?name) LIMIT 3`)

// GROUP BY 聚合：按类型分组计数，HAVING 只保留计数 > 1 的组
counts, _ := rdf.SPARQLSelect(`
    SELECT ?type (COUNT(?item) AS ?c) WHERE {
      ?item <http://ex.com/type> ?type
    } GROUP BY ?type HAVING (COUNT(?item) > 1)`)
```

### Ontology 管理

```go
o := db.Ontology()
o.DefineClass("http://example.org/Person", "")
o.DefineClass("http://example.org/Developer", "http://example.org/Person")
o.DefineProperty("http://example.org/knows",
    "http://example.org/Person", "http://example.org/Person")

o.AddFact("http://example.org/person/alice", "http://example.org/knows", "Bob")

count, _ := o.Infer()    // RDFS 推理
report, _ := o.Validate() // SHACL 验证
```

### 自动记忆提取（AutoRetain）

```go
db.SetFactExtractor(func(ctx context.Context, msgs []*types.Message) ([]gracedb.ExtractedFact, error) {
    // 从对话中提取事实（可接入 LLM）
    return []gracedb.ExtractedFact{
        {ID: "fact-1", Content: "用户喜欢 Go", Type: "preference"},
    }, nil
})

db.SetAutoRetain(gracedb.AutoRetainConfig{
    Enabled:      true,
    WindowSize:   6,
    TriggerEvery: 2, // 每 2 条消息触发
})

db.AddMessage(&types.Message{SessionID: "sess-1", Role: "user", Content: "我喜欢 Go"})
db.AddMessage(&types.Message{SessionID: "sess-1", Role: "assistant", Content: "Go 很棒！"})
// → AutoRetain 触发，自动提取并存储为记忆
```

### 聚合查询

```go
// 简单聚合
result, _ := db.Aggregate("docs", "score", store.AggAvg)
fmt.Printf("平均分: %.2f\n", result.Avg)

// 分组聚合 (GROUP BY)
groups, _ := db.GroupAggregate("docs", "category", "price", store.AggAvg)
for category, r := range groups {
    fmt.Printf("%s: 平均=%.2f, 数量=%d\n", category, r.Avg, r.Count)
}
```

### MCP 服务

`db.MCPServer()` 将工具、资源、提示词三大能力簇组合为完整的 Model Context
Protocol 服务器，是标准 MCP 客户端接入的推荐入口：

```go
server := db.MCPServer()
server.RunStdio(context.Background())
```

一个完整服务器暴露：

- **工具** — 15 个 GraphRAG 工具箱（`search_knowledge`、`save_memory`、
  `vector_search`、`sparql_query` 等），任意 MCP 客户端均可调用。
- **资源** — 可寻址的 `gracedb://` URI，按需实时读取，例如
  `gracedb://memory/{id}`、`gracedb://knowledge/{collection}/{id}`、
  `gracedb://graph/node/{id}`、`gracedb://rdf/triple/{id}` 及
  `gracedb://collections`。
- **提示词** — 四个模板（`memory_augmented_reply`、`knowledge_qa`、
  `consolidation`、`graph_rag_expand`），渲染为携带实时数据库上下文的
  消息序列。
- **能力协商** — `initialize` 握手根据启用的能力簇进行通告；打开 DB 时传入
  `gracedb.WithCapabilities(tools, resources, prompts bool)` 可裁减暴露范围。

如需仅工具的服务器（向后兼容），继续使用 `db.NewMCPServer(name, version)`。

### 备份与恢复

```go
db.Backup("/tmp/backup.db")

db2, _ := gracedb.Open("/tmp/restored")
db2.Restore("/tmp/backup.db")
```

## 索引管理

```go
db.LoadIndex("docs")   // 预热索引（可选）
db.SaveIndex("docs")   // 持久化索引快照
db.RebuildIndex("docs") // 重建 FTS 索引
```

向量索引为**惰性加载**：首次搜索某集合时会在内存中自动根据持久化快照构建索引（或从存储向量重建），因此忘记调用 `LoadIndex` 不会静默退化为慢速全量扫描。仅当希望首次查询前索引已就绪时才需要 `LoadIndex`。

快照会记录构建时的维度；加载时若维度不匹配，会丢弃快照并按当前维度的向量重建索引。重嵌会清除被迁移集合的旧快照。

## 模型与维度切换

每个集合和记忆桶都会记录已有向量的维度与模型身份。使用不同维度或模型的嵌入器写入或向量检索时，会返回 `types.ErrDimensionMismatch` / `types.ErrModelMismatch`，而不会 panic 或返回错误结果。

```go
// 可选：嵌入器实现 types.ModelIdentifier（ModelID() string）。
db, err := gracedb.Open("/tmp/data", gracedb.WithEmbedder(embA))
// ... 写入数据 ...

// 运行时热切换新模型（维度可相同或不同）。
if err := db.SetEmbedder(embB); err != nil { /* 配置了 WithVectorDim 且维度不同时返回 ErrDimensionMismatch */ }

// 迁移旧数据前，检索会失败：
_, err = db.Search("docs", query, opts) // ErrDimensionMismatch / ErrModelMismatch

// 用当前嵌入器重嵌已存内容并重建索引：
res, err := db.ReembedAll()
// 也可按范围执行：db.ReembedCollection("docs")、db.ReembedMemoryBucket("memory:user:u1:default")
// 支持取消、批量大小与进度回调：
res, err = db.ReembedAllWithOptions(&types.ReembedOptions{
    Context:   ctx,
    BatchSize: 32,
    OnProgress: func(p types.ReembedProgress) {
        fmt.Printf("%s: %d/%d\n", p.Scope, p.Done, p.Total)
    },
})
fmt.Println(res.Total, res.Migrated, res.Skipped, res.Dimension, res.Model)
```

注意：
- 没有存储内容的记录无法重嵌，计入 `Skipped`，其旧维度向量不会进入向量索引。
- 旧版本数据库缺少 `dim:*` 元数据时，会从第一条存储向量推断维度。
- 无法自行报告模型身份的嵌入器可使用 `WithEmbedderModel` 或 `db.SetEmbedderModel`。

## 重排（Rerank）

重排是向量/全文/混合检索之后的可选第二阶段：先用 `RerankCandidates` 扩大候选池，再用 `types.Reranker`（内置 BM25/Cosine、自定义 cross-encoder 或 HTTP 适配器）重新打分，最后截断到 `TopK`。

```go
import "github.com/dshmyz/gracedb/pkg/rerank"

results, err := db.Search("docs", queryVec, types.SearchOptions{
    TopK:             10,
    UseVectorSearch:  true,
    QueryText:        query,
    Reranker:         rerank.NewHTTPReranker("https://api.jina.ai/v1/rerank", model, apiKey),
    RerankCandidates: 50, // 先对 50 个候选重排，再返回前 10
})
```

Reranker 返回的错误会从 `Search` 直接返回。可运行示例见 `examples/rerank_cross_encoder`（环境变量 `RERANK_ENDPOINT`、`RERANK_MODEL`，可选 `RERANK_API_KEY`）。

## 示例

```bash
go run examples/main.go              # 完整 API 演示
go run examples/llm_reflector        # 接入自定义 LLM KnowledgeMemoryReflector
go run examples/llm_extractor        # 接入自定义 LLM 实体/关系提取器
go run examples/sparql_modifiers     # 通过内嵌 Go API 使用 SPARQL FILTER / ORDER BY / LIMIT
go run examples/rerank_cross_encoder # 使用 RerankCandidates 与远程 cross-encoder 重排
```

## 测试

```bash
go test ./...              # 全部测试
go test -v ./pkg/index/    # 详细输出
go test -bench=. ./pkg/store/  # 基准测试
```

## 致谢

gracedb 的灵感与构建离不开以下优秀项目：

- [CortexDB](https://github.com/liliang-cn/cortexdb) — gracedb 以 CortexDB 的功能对等为设计参照，其 KnowledgeMemory、AutoRetain、GraphRAG 工具箱与 MemoryFlow 工作流均借鉴自 CortexDB 的架构与 API。
- [Badger](https://github.com/dgraph-io/badger) — gracedb 默认存储引擎，通过 `badgerKV` 后端接入。Badger 的高性能 LSM-tree、MVCC 与 ACID 事务支持成就了 gracedb 的嵌入式设计；`KVBackend` 接口允许替换为其他引擎（如纯内存 `memkv`）。
- [智算多多](https://zsdodo.com/) — 致谢智算多多（zsdodo）提供算力支持。

## 许可证

MIT

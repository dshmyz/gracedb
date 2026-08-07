# MCP 服务增强 — 实施计划

> 依据：`docs/superpowers/specs/2026-08-07-mcp-service-enhancement-design.md`
> 日期：2026-08-07
> 方法：TDD（红→绿→重构），真实 `go test` 验证；每阶段独立 commit，双语 message。

---

## 现状关键事实（读代码确认）

- `pkg/mcp/server.go`：`Server` 仅 `tools map[*Tool]`；`HandleRequest` 处理 `initialize`/`tools/list`/`tools/call` 三方法；`initialize` 只报 `{tools:{}}` capability；错误码已含 `-32700/-32601/-32602/-32603`；`protocolVersion` 已是 `2024-11-05`；`InputSchema` 是**裸 map 类型映射**（`{"query":"string"}`）。
- `pkg/gracedb/db.go:144` `NewMCPServer(name,version)` = `mcp.FromToolbox(name,version,defs,toolbox.Call)`。
- `pkg/gracedb/toolbox.go`：9 工具，`Definitions()` 的 `InputSchema` 全是裸 map（`{"query":"string"}` 形式）；`Call` switch 分派。
- `FromToolbox` 现有行为必须**向后兼容**（`db_test.go:133 TestDB_NewMCPServer` 依赖）。

> **设计决策**：裸 map 映射 `{"query":"string", "top_k":"int"}` 是简写，`NormalizeSchema` 需把它转成合法 JSON Schema（`{"type":"object","properties":{...},"required":[...]}`）。类型名 `string/int/bool/float64/[]string` 分别映射到 JSON schema 的 `string/integer/boolean/number/array`。

---

## 阶段 1：协议层重构（pkg/mcp）

**目标**：一等公民模型 + JSON Schema 规范化 + capabilities + 8 方法分派 + 错误码；`FromToolbox` 兼容。

### 1a. TDD 测试（先红）：`pkg/mcp/protocol_test.go`

写测试断言：

1. **NormalizeSchema**：短写 `{"query":"string"}` → `{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}`；带 required 时入 required；未知类型不 panic。
2. **initialize capability**：开了 tool+resource+prompt 各自注册后，`initialize` 响应 capabilities 含三簇；`serverInfo.name/version` 正确。
3. **8 方法分派**：`resources/list`、`resources/read`、`prompts/list`、`prompts/get` 各返回结构正确；`tools/list`/`tools/call` 回归。
4. **错误码**：未知 method → `-32601`；resources/read 不存在 URI → `-32002`；Handler panic → `-32603`（`Serve` 层 recover）；缺参 → `-32602`。
5. **FromToolbox 兼容**：用旧签名构建服务器后 `tools/list` 返回的 inputSchema 是**合法 JSON Schema**（含 `type:"object"`），且 `tools/call` 能调用。

### 1b. 实现：`pkg/mcp/server.go` 重构

- 新增 `Resource`/`Prompt` 类型与 `RegisterResource/RegisterPrompts`、`RegisterResource`/`RegisterPrompt` 注册器；`Server` 增加 `resources map`、`prompts map`。
- `Server` 增加 `tools/resources/prompts` 能力开关字段（默认 true*），`handleInitialize` 据此组装 capabilities。
- 新增 `NormalizeSchema(map[string]any, required []string) map[string]any`（放新文件 `pkg/mcp/schema.go`）。
- `FromToolbox` 对每个 `ToolDef.InputSchema` 调用 `NormalizeSchema`。
- `HandleRequest` 扩展 `notifications/initialized`、`resources/list`、`resources/read`、`prompts/list`、`prompts/get`。
- `handleResourceRead`：URI 不存在 → `-32002`。
- `Serve` 的 Handler 调用加 recover：panic → `-32603` 并保住守护循环。
- JSON-RPC 错误码常量定义（`pkg/mcp/errors.go`）。

**功能开关细节**：`Server.enableTools/enableResources/enablePrompts`（默认 true）。`FromToolbox` 仅工具（enableTools=true，其余 false）。新增 `DisableResource(s)/DisablePrompts(s)` 或构造 option 来裁剪（供后续 `WithCapabilities` 用）。

**验证**：`go test ./pkg/mcp/` 绿；`go build ./...`。

### 1c. commit
`feat: enrich MCP protocol with resources, prompts and capabilities / 为 MCP 协议层添加资源、提示词与能力协商`

---

## 阶段 2：业务工具扩充（pkg/gracedb/toolbox.go）

**目标**：新增 6 工具，复用现有数据面。

### 2a. TDD 测试（先红）：`pkg/gracedb/toolbox_test.go`

新增 6 个工具的测试，每个 `testDB(t)` 上跑：

| 工具 | 测试断言 |
|------|----------|
| `vector_search` | 建集合+Upsert 向量 → 搜索命中所插向量 |
| `list_collections` | 建 2 集合 → 返回含两者 |
| `graph_query` | Upsert 节点/边 → 邻接查询返回 |
| `sparql_query` | Upsert triple → SPARQL SELECT 行数正确 |
| `list_memories` | SaveMemory 多条 → 列表含它们 |
| `knowledge_summary` | SaveKnowledge → 汇总返回 |

定义 `Definitions()` 现含 15 工具（9+6），断言 `defs` 长度与集群。

### 2b. 实现：`toolbox.go`

- `Definitions()` 追加 6 个 `ToolDef`（InputSchema 用短写，阶段 1 会规范化）。
- `Call` 追加 6 个 case，各自调用新 `callVectorSearch/callListCollections/callGraphQuery/callSparqlQuery/callListMemories/callKnowledgeSummary`。
- 复用 `db.Search`/`db.ListCollections`/`db.Graph()`/`db.RDF()`/`db.SearchMemory`/`db.SearchKnowledge`。
- 参数解析沿用现有风格：`payload["x"].(string)` / `.(int)` 默认值兜底。

**验证**：`go test ./pkg/gracedb/ -run TestToolbox` 绿；`ToolDef` 中 `.GetCollection` 等若断言失败再对齐签名。

### 2c. commit
`feat: add six vector/graph/rdf/memory query tools to MCP toolbox / 为 MCP 工具集新增六个检索类工具`

---

## 阶段 3：资源与提示词提供方（pkg/gracedb）

**目标**：`GraphRAGResources` + `GraphRAGPrompts`，URI 读取与 prompt 渲染。

### 3a. TDD 测试（先红）：`pkg/gracedb/resources_test.go` + `prompts_test.go`

- **resources**：`GraphRAGResources.List()` 返回 ≥5 条（memory/knowledge/graph node/rdf triple/collections）；`Read("gracedb://memory/{id}")` 返回已存记忆文本；不存在 id → 资源未找到错误；未知 URI 前缀 → 错误。
- **prompts**：`GraphRAGPrompts.List()` 返回 4 条；`Get("memory_augmented_reply", {"query","top_k"})` 渲染成 `[system..., user...]` 消息序列且 content.type=="text"；缺参校验。

### 3b. 实现：`pkg/gracedb/resources.go` + `pkg/gracedb/prompts.go`

- `GraphRAGResources{ db *DB }`：`List() []mcp.ResourceDef`、`Read(ctx, uri) (*mcp.ResourceContent, error)`。URI 解析：`gracedb://memory/{id}` 等。
  - 记忆读：`db.GetMemory`（需确认存在该公开方法；否则走 `SearchMemory` 按 id 过滤）。
  - 节点读：`db.Graph().GetNode(id)`（确认签名）。
  - RDF 读：`db.RDF().GetTriple(id)` 或按需 Query。
  - collections：`db.ListCollections()`。
- `GraphRAGPrompts{ db *DB }`：`List() []mcp.PromptDef`、`Get(ctx, name, args) ([]mcp.PromptMessage, error)`。四个模板各渲染 `[system, user]`。

**验证**：`go test ./pkg/gracedb/ -run 'TestResource|TestPrompt'` 绿。

### 3c. commit
`feat: add GraphRAG resources and prompts for standard MCP access / 为 MCP 标准接入添加资源与提示词提供方`

---

## 阶段 4：门面接线 + 模拟客户端握手测试 + 全仓回归

**目标**：`db.MCPServer()` 组合三提供方；`NewMCPServer` 保持兼容；握手测试。

### 4a. TDD 测试（先红）：`pkg/gracedb/mcpserver_test.go`

**模拟客户端握手测试**（关键验收）：用 `mcp.NewPipeTransport` 直连，按规范序：

1. `initialize` → 断言 `result.capabilities.tools/resources/prompts` 均存在、`protocolVersion=="2024-11-05"`。
2. `notifications/initialized` → 无 error。
3. `resources/list` → 非空。
4. `resources/read`（`gracedb://memory/{seed}`）→ 返回 content.text。
5. `prompts/list` → 非空。
6. `prompts/get`（memory_augmented_reply）→ 返回 messages。
7. `tools/list` → 合法 schema。
8. `tools/call`（vector_search）→ 返回结果 content。

另：`NewMCPServer("t","1.0")` 非 nil 且 `tools/list` 可用（回归 `db_test.go:133`）。

`db_test.go:133 TestDB_NewMCPServer` 已存在——保持绿，不破坏。

### 4b. 实现

- `pkg/gracedb/db.go` 增 `MCPServer() *mcp.Server`：构建 `toolbox := db.GraphRAGTools()`、`resources := db.GraphRAGResources()`、`prompts := db.GraphRAGPrompts()`，`mcp.NewServer` + `RegisterTools(defs→*Tool)` + `RegisterResources` + `RegisterPrompts`，设 serverInfo 名 "gracedb"。为 `GraphRAGResources/GraphRAGPrompts` 增加 `db.GraphRAGResources()`/`db.GraphRAGPrompts()` 访问器。
- `WithCapabilities` option：`Open` 时注入 DB 字段 `mcpCaps`，`MCPServer()` 构建后据此开关三簇。

**验证**：`go test ./...` 全绿（全仓回归）。

### 4c. commit
`feat: wire MCPServer helper and simulated-client handshake test / 接线 MCPServer 助手并新增模拟客户端握手测试`

---

## 阶段 5：文档与示例

### 5a. 文档
- `README.md`：Features 增"完整 MCP 服务器（工具/资源/提示词/能力协商）"；新增片段展示 `db.MCPServer()` + 资源/提示词清单。
- `CLAUDE.md`：架构设计补 `pkg/mcp` 说明。
- `README_CN.md` 同步中文（若存在对应段落）。

### 5b. 示例
- `examples/main.go`：在现有 MCP 段落（若有 `NewMCPServer` 调用）增补 `MCPServer()` 用法（**注意：该文件已有未提交的高级记忆 demo 改动，只追加不覆盖**）。

**验证**：`go build ./...` + `go run examples/main.go`（应正常退出）。

### 5c. commit
`docs: document MCP standard integration and resources/prompts / 文档化 MCP 标准接入与资源/提示词用法`

---

## 验收清单（终态）

- [ ] `go test ./...` 全绿。
- [ ] 阶段 4 模拟客户端握手测试通过（协议层已达"通用客户端可标准接入"）。
- [ ] `FromToolbox`/`NewMCPServer` 向后兼容（`db_test.go:133` 绿）。
- [ ] 每个阶段独立双语 commit，且每步保持全绿再进下一步。

---

## 实施中需确认的公开 API（写实现前 grep 签名）

- `db.GetMemory(id)` 是否存在公开单条读取——若无，资源读取记忆改用 `db.SearchMemory` + 精确 id 过滤。
- `db.Graph().GetNode(id)`、`db.ListCollections()` 签名。
- `db.RDF()` 读单个 triple 的公开方法。
- `db.Search`（向量搜索）与 `CreateCollection` 的签名（供 `vector_search`/`list_collections` 复用）。

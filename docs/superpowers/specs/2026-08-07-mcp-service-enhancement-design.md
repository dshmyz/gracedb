# MCP 服务增强设计

> 状态：**已批准（4 节设计全部通过）**
> 日期：2026-08-07
> 范围：增强 `pkg/mcp` 自研 MCP 服务器，从"仅工具"升级为完整的 MCP 服务器（工具 + 资源 + 提示词 + 能力协商），并扩展 GraphRAG 业务工具集，使其能被通用 MCP 客户端（Claude Desktop / Coding Agents 等）标准化接入。

---

## 1. 背景与动机

当前 `pkg/mcp/server.go` 是一个**自研、仅覆盖工具子集**的 MCP 服务器：

- `Server.tools map[string]*Tool`，只注册**工具**。
- `HandleRequest` 只处理 `initialize` / `tools/list` / `tools/call` 三个方法。
- `initialize` 响应**不返回 capabilities**（MCP 规范的核心握手字段缺失）。
- `Tool.InputSchema` 是裸 `map[string]any`，**不是合法的 JSON Schema**，通用客户端无法正确渲染入参表单。

结论：现在的 MCP 服务器无法被 Claude Desktop / Coding Agent 等**通用 MCP 客户端**按标准接入——缺少资源（resources）、提示词（prompts）、能力协商（capabilities）这三块正规 MCP 必须的组成部分。即便连上，工具入参 schema 不合规也会让客户端无法正确调用。

本设计的核心目标：
1. 让 `pkg/mcp` 成为一个**协议完整、标准合规**的 MCP 服务器（工具 + 资源 + 提示词 + 能力协商 + JSON-RPC 错误码）。
2. 扩充 GraphRAG 业务侧的工具/资源/提示词，覆盖记忆、知识、图谱、RDF、检索等 gracedb 的核心能力。
3. 以"接入通用 MCP 客户端（尤其是 Claude Desktop 握手）"为**验收标准**。

### 非目标（明确排除）

- **不改网络传输层**：保持现有 stdio 传输不变（下一步可做 SSE/HTTP，本轮不做）。
- **不引入外部 MCP SDK 依赖**：坚持"自研 + 标准优先"，避免第三方依赖与锁定。
- **不重构已有 MCP 消费面**：`NewMCPServer(name, version)` 保持向后兼容，现有 `FromToolbox` 继续可用。
- **不做资源/提示词的持久化存储**：资源即查即读（live read），提示词是渲染模板，均不落库。

---

## 2. 竞争方案对比

### 方案 A：引入官方 `modelcontextprotocol/go-sdk`

- 直接用官方 SDK 的 server 端（stdio transport、Session、capabilities 全都有）。
- 优点：协议合规不费力，未来跟随规范演进。
- 缺点：引入外部依赖（与项目"零第三方依赖"哲学相悖）；`go mod` 引入一套大改动；现有 `pkg/mcp` 自研代码要么被替换、要么共存，破坏当前已工作的 stdio 服务器与 MCP 工具集。

### 方案 B：小幅补丁（仅加 capabilities + resources/prompts 硬编码）

- 在现有 `server.go` 上打补丁：initialize 返回 capabilities，硬编码塞几个资源/提示词。
- 优点：改动最小。
- 缺点：入参 schema 仍然不合规（裸 map）；资源/提示词无法由业务方按标准注册，扩展性差；"自研 + 标准优先"的长期可维护性没解决。

### 方案 C（推荐）：结构化为标准优先的自研模型 + 三层接线

- `pkg/mcp` 重构为**一等公民的注册模型**（`ToolDef` / `ResourceDef` / `PromptDef`），JSON-RPC 分派覆盖 8+ 方法，capabilities 握手 + 合规 JSON Schema。
- 业务侧 `pkg/gracedb` 新增 `GraphRAGResources`、`GraphRAGPrompts` 提供方，与现有 `GraphRAGToolbox` 并列，`db.MCPServer()` 统一接线。
- 优点：**完全标准合规、零外部依赖**、现有工具集零破坏（`FromToolbox` 自动规范化 JSON Schema），且以真实客户端握手为验收。
- 缺点：协议层重构量中等（需自实现 JSON Schema 规范化 + 资源/提示词分派）。

选 **方案 C**。

---

## 3. 协议层设计（pkg/mcp 重构）

### 3.1 一等公民注册模型

`pkg/mcp` 新增三类结构化定义（对齐 MCP 规范）：

```go
// ToolDef —— 工具的规范定义。InputSchema 必须是合法 JSON Schema（非裸 map）。
type ToolDef struct {
    Name        string                 // 工具名（snake_case）
    Description string                 // 人类可读描述
    InputSchema map[string]any         // JSON Schema（见 3.2 规范化）
    Handler     func(ctx context.Context, args map[string]any) (any, error)
}

// ResourceDef —— 可寻址资源的规范定义（URI）。
type ResourceDef struct {
    URI         string // 形如 "gracedb://memory/{id}"
    Name        string
    Description string
    MIMEType    string
    Read        func(ctx context.Context, uri string) (*ResourceContent, error)
}

// PromptDef —— 提示词模板的规范定义（渲染成消息序列）。
type PromptDef struct {
    Name        string
    Description string
    Arguments   []PromptArgument       // [{Name, Description, Required}]
    Render      func(ctx context.Context, args map[string]string) ([]PromptMessage, error)
}

type ResourceContent struct {
    URI     string
    MIMEType string
    Text    string
}

type PromptMessage struct {
    Role    string               // "system" | "user" | "assistant"
    Content PromptContent        // 见 MCP text content
    // 渲染后形如 [{role:"system", content:{type:"text", text:"..."}}, ...]
}
```

### 3.2 InputSchema 合规化（JSON Schema，非裸 map）

MCP 规范要求工具入参是**合法 JSON Schema**。当前 `ToolInputSchema` 是裸 `map[string]any`（只有 property 名 → 类型），不是合法 schema。规范化为：

```json
{
  "type": "object",
  "properties": { "query": { "type": "string", "description": "..." } },
  "required": ["query"]
}
```

实现：`pkg/mcp` 提供 `NormalizeSchema(map[string]any, required []string)`，把内部简洁写法转换为合法 JSON Schema；`FromToolbox` 在构建时对所有 `ToolDef` 自动调用，**保证现有 9 工具零手工改动即合规**。

### 3.3 能力协商（capabilities handshake）

`initialize` 响应携带标准 capabilities：

```json
{
  "protocolVersion": "2024-11-05",
  "capabilities": { "tools": {}, "resources": {}, "prompts": {} },
  "serverInfo": { "name": "gracedb", "version": "..." }
}
```

客户端随后发 `notifications/initialized` 完成握手。

### 3.4 分派方法（HandleRequest 扩展）

| 方法 | 动作 |
|------|------|
| `initialize` | 返回协议版本 + capabilities + serverInfo |
| `notifications/initialized` | 记录初始化完成（no-op 确认） |
| `tools/list` | 返回工具清单（合规 schema） |
| `tools/call` | 查 `tools` map，调用 Handler |
| `resources/list` | 返回资源清单（URI） |
| `resources/read` | 查 `resources` map，按 URI 读取 |
| `prompts/list` | 返回提示词清单 |
| `prompts/get` | 查 `prompts` map，按参数渲染消息序列 |

`tools/list` / `resources/list` / `prompts/list` 支持可选 `cursor` 分页参数（数据量小，可返回单页）。

### 3.5 错误码（JSON-RPC）

| 错误码 | 含义 |
|--------|------|
| `-32700` | 解析错误（服务端 JSON 解析失败） |
| `-32602` | 无效参数（缺字段 / 参数类型错） |
| `-32601` | 方法不存在（未知 method） |
| `-32603` | 内部错误（Handler / Read / Render panic 或 error） |
| `-32002` | 资源未找到（resources/read 的 URI 不存在） |

### 3.6 Server 结构与接线

```go
type Server struct {
    tools     map[string]*Tool
    resources map[string]*Resource
    prompts   map[string]*Prompt
    name      string
    version   string
    // For Toolbox 沿用：FromToolbox 构建工具集并规范化 schema
}
```

- `FromToolbox(name, version, []ToolDef, call)` **保持可用**（现状语义不变，内部补 schema 规范化）。
- `NewMCP(name, version)` 构建空服务器，提供 `RegisterTool/RegisterResource/RegisterPrompt`。
- stdio transport 保留。

---

## 4. 业务层设计（pkg/gracedb 扩充）

### 4.1 新工具（并入 GraphRAGToolbox.Definitions）

在现有 9 工具之上新增：

| 工具名 | 说明 |
|--------|------|
| `vector_search` | 按向量/query 检索集合，返回 top-k 结果 |
| `list_collections` | 列出全部集合 |
| `graph_query` | 对属性图执行查询（节点/边/邻接） |
| `sparql_query` | 对 RDF 执行 SPARQL SELECT/ASK |
| `list_memories` | 按用户/范围列出记忆 |
| `knowledge_summary` | 汇总某文档/集合的知识项 |

每个新工具复用现有业务层（`db.Search` / `db.ListCollections` / `db.Graph()` / `db.RDF()` / `db.SearchMemory` / `db.SearchKnowledge`），**不新建存储逻辑**。

### 4.2 资源（GraphRAGResources 提供方）

URI 约定 `gracedb://...`（自命名空间，非 MCP 保留 prefix）：

| URI | 名称 | 读取动作 |
|-----|------|----------|
| `gracedb://memory/{id}` | 单条记忆 | `db.GetMemory(id)` |
| `gracedb://knowledge/{id}` | 单条知识 | `db.SearchKnowledge` / 直接取 |
| `gracedb://graph/node/{id}` | 图节点 | `db.Graph().GetNode(id)` |
| `gracedb://rdf/triple/{id}` | RDF 三元组 | `db.RDF().GetTriple(id)` |
| `gracedb://collections` | 集合清单 | `db.ListCollections()` |

`GraphRAGResources` 提供 `List() ([]mcp.ResourceDef)` 与 `Read(ctx, uri)`（解析 URI → 分派到上述 data 面）。

### 4.3 提示词（GraphRAGPrompts 提供方）

| 提示词名 | 参数 | 渲染产物 |
|----------|------|----------|
| `memory_augmented_reply` | `query`, `top_k` | system 提示 + user 检索到的记忆上下文 |
| `knowledge_qa` | `query`, `top_k` | system 提示 + user 知识片段 |
| `consolidation` | `session`, `mark` | system 提示 + user 会话摘录，引导综合 |
| `graph_rag_expand` | `seed`, `depth` | system 提示 + user 图谱展开节点/边 |

每个 prompt 渲染为 `[{role:"system"|"user", content:{type:"text", text:...}}, ...]` 的标准消息序列，供 LLM 直接消费。

### 4.4 门面接线（gracedb.DB）

```go
// 新：组合三个提供方构建完整 MCP 服务器（推荐路径）。
func (db *DB) MCPServer() *mcp.Server

// 既有：保持向后兼容（仅工具）。
func (db *DB) NewMCPServer(name, version string) *mcp.Server
```

- `MCPServer()` 内部 = `GraphRAGToolbox.Definitions()`（工具）+ `GraphRAGResources`（资源）+ `GraphRAGPrompts`（提示词），统一实例化一个 Server。
- `NewMCPServer(name, version)` 保持现签名返回仅工具服务器（内部复用 FromToolbox），**不破坏现有调用方**。
- 可选：`WithCapabilities(tools, resources, prompts bool)` option 控制对外暴露哪些能力簇。

---

## 5. 错误处理 / 测试 / 接线

### 5.1 测试策略（分层 + 真实握手）

1. **协议层单测（pkg/mcp）**：
   - JSON Schema 规范化（简洁写法 → 合法 schema，含 required）。
   - capabilities 握手响应（protocolVersion / capabilities / serverInfo 结构正确）。
   - 8 个分派方法各自正确响应。
   - 错误码映射（坏 JSON → -32700，未知 method → -32601，缺参数 → -32602，Handler panic → -32603）。
2. **业务层单测（pkg/gracedb）**：
   - 新 6 工具各自 CRUD/查询正确。
   - 资源 URI → 读取正确（含 `-32002` 未找到路径）。
   - 提示词渲染为合法消息序列。
3. **模拟客户端握手测试（关键验收）**：模拟通用 MCP 客户端，按规范顺序 `initialize → notifications/initialized → resources/list → resources/read → prompts/list → prompts/get → tools/list → tools/call`，**逐个断言响应结构符合 MCP 规范**。

### 5.2 验收标准

- `go test ./...` 全绿（含新增握手测试）。
- 模拟客户端握手测试通过（即协议层面已达到"通用客户端可标准接入"）。
- （可选/人工）在真实 Claude Desktop 配置项中指向本服务器 stdio，验证端到端可连。

---

## 6. 分阶段实施（每步全绿再进下一步）

1. **协议层重构（pkg/mcp）**：一等公民模型（ToolDef/ResourceDef/PromptDef）+ JSON Schema 规范化 + capabilities 握手 + 8 方法分派 + 错误码。`FromToolbox` 保持兼容。TDD：先写协议层单测，再改实现。
2. **业务工具扩充（pkg/gracedb/toolbox.go）**：新增 6 工具，复用现有 store/graph/rdf/memory 数据面。TDD：每个新工具配单测。
3. **资源与提示词提供方（pkg/gracedb）**：`GraphRAGResources` + `GraphRAGPrompts`。TDD：URI 读取 + 渲染测试。
4. **门面接线 + 模拟客户端握手测试（pkg/gracedb + pkg/mcp）**：新增 `db.MCPServer()`，保留 `NewMCPServer`；写模拟客户端握手测试；全仓回归绿。
5. **文档与示例更新**：README / CLAUDE.md 标注 MCP 标准接入能力；examples 增补 MCP 服务器示例。

每步独立 commit，双语 message，TDD（先写坏测试再绿）。

---

## 7. 风险与缓解

| 风险 | 影响 | 缓解 |
|------|------|------|
| JSON Schema 规范化有偏差，通用客户端渲染失败 | 客户端无法调用工具 | 握手测试显式断言 schema 结构；对照 MCP 规范样例校正 |
| capabilities 未对齐客户端期望 | 客户端拒绝连接 | 以 `protocolVersion: 2024-11-05` + 四能力簇为基准，模拟客户端握手测试锁定 |
| 8 方法分派遗漏某方法 | 某请求 404 | 握手测试逐一覆盖 8 个方法 |
| 现有 `FromToolbox` 调用方被破坏 | 编译失败 | 分阶段保持 API 兼容；`FromToolbox` 内部补规范化而不是改签名 |
| 提示词/资源 URI 与客户端约定不符 | 无法寻址 | URI 自命名空间 `gracedb://` 稳定；文档明示 |

---

## 待确认问题（审阅时请拍板）

1. `protocolVersion` 锁定为 `2024-11-05`（当前广泛部署的 MCP 协议版本）——是否接受？
2. 新服务器默认暴露**全部三簇能力**（工具 + 资源 + 提示词）还是有 option 裁剪——默认全开？是否需要暴露 `WithCapabilities` 开关？
3. 资源读取的 MIME 类型默认 `text/plain`——是否需要结构化 JSON MIME？

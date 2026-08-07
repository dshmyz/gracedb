package mcp

// JSON-RPC 2.0 error codes and MCP-specific extensions.
// Negative codes in the -32768..-32000 range are reserved by JSON-RPC.
const (
	// CodeParseError: invalid JSON was received by the server.
	CodeParseError = -32700
	// CodeInvalidRequest: the JSON sent is not a valid request object.
	CodeInvalidRequest = -32600
	// CodeMethodNotFound: the method does not exist.
	CodeMethodNotFound = -32601
	// CodeInvalidParams: invalid method parameter(s).
	CodeInvalidParams = -32602
	// CodeInternalError: internal JSON-RPC error.
	CodeInternalError = -32603
	// CodeResourceNotFound: the requested MCP resource URI does not exist.
	// This is the -32000..-32099 server-error block reserved by MCP.
	CodeResourceNotFound = -32002
)

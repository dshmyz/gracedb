package mcp

// NormalizeSchema converts a bare-map shorthand schema into a legal JSON
// Schema object, as required by the MCP protocol for tool input schemas.
//
// The shorthand form used internally is a map of property name to a type
// hint string, e.g. {"query": "string", "top_k": "int"}. NormalizeSchema
// produces the canonical JSON Schema shape:
//
//	{
//	  "type": "object",
//	  "properties": {
//	    "query": {"type": "string"},
//	    "top_k": {"type": "integer"}
//	  },
//	  "required": ["query"]
//	}
//
// Callers that already hold a conforming JSON Schema (one that is itself a
// map with a "type" key) may pass it through unchanged; NormalizeSchema
// treats any property whose value is itself a map as already-structured and
// leaves it as-is.
func NormalizeSchema(shorthand map[string]any, required []string) map[string]any {
	if shorthand == nil {
		shorthand = map[string]any{}
	}

	props := make(map[string]any, len(shorthand))
	for name, hint := range shorthand {
		props[name] = propertySchema(hint)
	}

	schema := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

// propertySchema converts a single type-hint (a string or a nested map) into
// a JSON Schema property object.
func propertySchema(hint any) map[string]any {
	switch v := hint.(type) {
	case map[string]any:
		// Already a structured property definition; pass through as-is so
		// callers can supply richer schemas (descriptions, enums, ...).
		return v
	case string:
		return map[string]any{"type": typeHintToJSON(v)}
	default:
		return map[string]any{}
	}
}

// typeHintToJSON maps the internal shorthand type names to JSON Schema types.
func typeHintToJSON(hint string) string {
	switch hint {
	case "int", "integer":
		return "integer"
	case "bool", "boolean":
		return "boolean"
	case "float", "float64", "number":
		return "number"
	case "[]string", "array":
		return "array"
	default:
		return "string"
	}
}

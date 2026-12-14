package adminmcp

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// ReadOnlyTool is one tool served by ServeReadOnlyToolsHTTP. Read returns
// false when the arguments are invalid. Write marks a tool that forwards a
// write to a service that confirms it itself (the hub MCP's write_preview and
// write_confirm); tools/list then reports readOnlyHint false for it.
type ReadOnlyTool struct {
	Name        string
	Description string
	Schema      map[string]any
	Read        func(map[string]any) (any, bool)
	Write       bool
}

// ServeReadOnlyHTTP serves the admin MCP wire format with a single read-only
// tool. The caller authenticates first. It returns a bounded operation and
// outcome for auditing; arbitrary request strings never become audit fields.
func ServeReadOnlyHTTP(w http.ResponseWriter, r *http.Request, server, tool, description string, schema map[string]any, read func(map[string]any) (any, bool)) (string, string) {
	return ServeReadOnlyToolsHTTP(w, r, server, []ReadOnlyTool{{Name: tool, Description: description, Schema: schema, Read: read}})
}

// ServeReadOnlyToolsHTTP is ServeReadOnlyHTTP for a fixed set of read-only
// tools. The audit operation is a tool name only when it is in tools.
func ServeReadOnlyToolsHTTP(w http.ResponseWriter, r *http.Request, server string, tools []ReadOnlyTool) (string, string) {
	resp := rpcResponse{JSONRPC: "2.0"}
	defer func() { writeRPC(w, resp) }()
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxRequestBytes))
	dec.UseNumber()
	var req rpcRequest
	if err := dec.Decode(&req); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		resp.Error = &rpcError{Code: -32700, Message: "parse error"}
		return "", "parse_error"
	}
	switch id := req.ID.(type) {
	case string:
		resp.ID = scrubOutboundString(id)
	case json.Number:
		resp.ID = id
	case nil:
	default:
		resp.Error = &rpcError{Code: -32600, Message: "invalid request id"}
		return "", "invalid_request"
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		resp.Error = &rpcError{Code: -32600, Message: "invalid request"}
		return "", "invalid_request"
	}
	switch req.Method {
	case "initialize":
		resp.Result = map[string]any{"protocolVersion": ProtocolVersion, "serverInfo": map[string]string{"name": server, "version": ServerVersion}, "capabilities": map[string]any{"tools": map[string]any{}}}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		list := make([]map[string]any, 0, len(tools))
		for _, t := range tools {
			list = append(list, map[string]any{"name": t.Name, "description": t.Description, "inputSchema": t.Schema, "annotations": map[string]bool{"readOnlyHint": !t.Write}})
		}
		resp.Result = map[string]any{"tools": list}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		var tool *ReadOnlyTool
		if err := json.Unmarshal(req.Params, &p); err == nil {
			for i := range tools {
				if tools[i].Name == p.Name {
					tool = &tools[i]
					break
				}
			}
		}
		if tool == nil {
			resp.Error = &rpcError{Code: -32602, Message: "invalid tool params or unknown tool"}
			return "tools/call", "invalid_params"
		}
		data, ok := tool.Read(p.Arguments)
		if !ok {
			resp.Error = &rpcError{Code: -32602, Message: "invalid tool arguments"}
			return tool.Name, "invalid_params"
		}
		b, err := EncodeResult(data)
		if err != nil {
			resp.Error = &rpcError{Code: -32000, Message: "could not encode tool result"}
			return tool.Name, "error"
		}
		resp.Result = map[string]any{"content": []map[string]string{{"type": "text", "text": string(b)}}}
		return tool.Name, "ok"
	default:
		if strings.HasPrefix(req.Method, "notifications/") {
			resp.Result = map[string]any{}
			return "notification", "ok"
		}
		resp.Error = &rpcError{Code: -32601, Message: "method not found"}
		return "", "unknown_method"
	}
	return req.Method, "ok"
}

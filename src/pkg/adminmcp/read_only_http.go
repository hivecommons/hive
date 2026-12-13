package adminmcp

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// ServeReadOnlyHTTP serves the admin MCP wire format with a single read-only
// tool. The caller authenticates first. It returns a bounded operation and
// outcome for auditing; arbitrary request strings never become audit fields.
func ServeReadOnlyHTTP(w http.ResponseWriter, r *http.Request, server, tool, description string, schema map[string]any, read func(map[string]any) (any, bool)) (string, string) {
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
		resp.Result = map[string]any{"tools": []map[string]any{{"name": tool, "description": description, "inputSchema": schema, "annotations": map[string]bool{"readOnlyHint": true}}}}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || p.Name != tool {
			resp.Error = &rpcError{Code: -32602, Message: "invalid tool params or unknown tool"}
			return "tools/call", "invalid_params"
		}
		data, ok := read(p.Arguments)
		if !ok {
			resp.Error = &rpcError{Code: -32602, Message: "invalid tool arguments"}
			return tool, "invalid_params"
		}
		b, err := EncodeResult(data)
		if err != nil {
			resp.Error = &rpcError{Code: -32000, Message: "could not encode tool result"}
			return tool, "error"
		}
		resp.Result = map[string]any{"content": []map[string]string{{"type": "text", "text": string(b)}}}
		return tool, "ok"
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

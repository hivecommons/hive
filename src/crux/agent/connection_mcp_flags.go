package agent

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/hivecommons/hive/crux/config"
)

// connectionMCPFlags builds MCP-related launch flags from connection configs.
//
// Only the claude backend (which inference routes also launch through) loads
// them: one --mcp-config argument whose JSON holds every type: mcp connection,
// keyed by connection name. The Claude CLI has no --mcp-server flag; the
// former one-flag-per-URI form made the CLI ignore every connection.
func connectionMCPFlags(conns []config.ConnectionConfig, backend string) string {
	if backend != "claude" {
		return ""
	}
	servers := map[string]map[string]any{}
	for i, conn := range conns {
		if conn.Type != "mcp" || conn.URI == "" {
			continue
		}
		server := claudeMCPServer(conn)
		if server == nil {
			continue
		}
		name := conn.Name
		if name == "" {
			name = fmt.Sprintf("mcp-%d", i)
		}
		servers[name] = server
	}
	if len(servers) == 0 {
		return ""
	}
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]any{"mcpServers": servers}); err != nil {
		return ""
	}
	return " --mcp-config " + shellQuote(strings.TrimSpace(buf.String()))
}

// mcpEnvVarRe matches a POSIX env var name, the only form Claude's ${VAR}
// expansion and the tmux env export accept.
var mcpEnvVarRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// claudeMCPServer maps one connection to a Claude --mcp-config server entry:
// http(s)://… is a remote HTTP server, "stdio:///path/to/bin arg…" a local
// command. Other schemes return nil. auth.type env becomes an
// "Authorization: Bearer ${VAR}" header that Claude expands at connect time,
// so the secret never appears in the launch command.
func claudeMCPServer(conn config.ConnectionConfig) map[string]any {
	uri := strings.TrimSpace(conn.URI)
	switch {
	case strings.HasPrefix(uri, "http://"), strings.HasPrefix(uri, "https://"):
		server := map[string]any{"type": "http", "url": uri}
		if conn.Auth != nil && conn.Auth.Type == "env" && mcpEnvVarRe.MatchString(conn.Auth.EnvVar) {
			server["headers"] = map[string]string{"Authorization": "Bearer ${" + conn.Auth.EnvVar + "}"}
		}
		return server
	case strings.HasPrefix(uri, "stdio://"):
		fields := strings.Fields(strings.TrimPrefix(uri, "stdio://"))
		if len(fields) == 0 {
			return nil
		}
		server := map[string]any{"type": "stdio", "command": fields[0]}
		if len(fields) > 1 {
			server["args"] = fields[1:]
		}
		return server
	}
	return nil
}

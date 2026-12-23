package dashboard

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/adminmcp"
)

// writeAdminMCPMetrics renders the admin MCP tool-call counters
// (hivecommons/hive#26057) from pkg/adminmcp's process-wide CallCounters:
// tools/call requests the HTTP endpoint answered, per allowlisted tool name
// (or "unknown" for a name outside the catalogue) and outcome class. The
// endpoint answers JSON-RPC errors with HTTP 200, so these counters and the
// Warn-level log records are the only server-side signal that distinguishes
// a failing admin tool call from a working one. No series are written until
// a counter has moved.
func writeAdminMCPMetrics(b *strings.Builder, hiveID string, writeHeader func(name, help, typ string), c *adminmcp.CallCounters) {
	if c == nil {
		return
	}
	samples := c.Snapshot()
	if len(samples) == 0 {
		return
	}
	writeHeader("hive_admin_mcp_tool_calls_total",
		"Admin MCP tools/call requests answered by the HTTP endpoint, per tool and outcome class.", "counter")
	for _, s := range samples {
		fmt.Fprintf(b, "hive_admin_mcp_tool_calls_total{hive_id=%s,tool=%s,outcome=%s} %d\n",
			promQuote(hiveID), promQuote(s.Tool), promQuote(s.Outcome), s.Count)
	}
}

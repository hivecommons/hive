package dashboard

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/adminmcp"
)

// writeAdminMCPCallMetrics renders the admin MCP tool-call counters
// (hivecommons/hive#26057) from pkg/adminmcp's process-wide CallCounters:
// every tools/call outcome, by bounded tool label (a catalogue tool name, or
// "unknown" for a name the caller invented) and outcome. Both the HTTP
// endpoint and the stdio binary count into the set of the process they run
// in; /metrics exposes the set of the dashboard process serving it. No
// series are written until a call has been answered.
func writeAdminMCPCallMetrics(b *strings.Builder, hiveID string, writeHeader func(name, help, typ string), c *adminmcp.CallCounters) {
	if c == nil {
		return
	}
	samples := c.Snapshot()
	if len(samples) == 0 {
		return
	}
	writeHeader("hive_admin_mcp_calls_total",
		"Admin MCP tool calls by catalogue tool (or \"unknown\") and outcome; per-process, resets on restart.", "counter")
	for _, s := range samples {
		fmt.Fprintf(b, "hive_admin_mcp_calls_total{hive_id=%s,tool=%s,outcome=%s} %d\n",
			promQuote(hiveID), promQuote(s.Tool), promQuote(s.Outcome), s.Count)
	}
}

package dashboard

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/adminmcp"
)

// The admin MCP tool-call counters (#26057) are exposed per allowlisted tool
// name and outcome class, with a name outside the catalogue counted under
// "unknown"; an untouched counter set writes no series at all.
func TestWriteAdminMCPMetricsExposition(t *testing.T) {
	c := adminmcp.NewCallCounters()
	c.Record("hive_status", adminmcp.OutcomeSuccess)
	c.Record("hive_status", adminmcp.OutcomeSuccess)
	c.Record("hive_status", adminmcp.OutcomeError)
	c.Record("no-such-tool", adminmcp.OutcomeInvalidRequest)

	var b strings.Builder
	writeHeader := func(name, help, typ string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
	}
	writeAdminMCPMetrics(&b, "test-hive", writeHeader, c)
	for _, want := range []string{
		"# TYPE hive_admin_mcp_tool_calls_total counter",
		`hive_admin_mcp_tool_calls_total{hive_id="test-hive",tool="hive_status",outcome="error"} 1`,
		`hive_admin_mcp_tool_calls_total{hive_id="test-hive",tool="hive_status",outcome="success"} 2`,
		`hive_admin_mcp_tool_calls_total{hive_id="test-hive",tool="unknown",outcome="invalid_request"} 1`,
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("metrics missing %q\n---\n%s", want, b.String())
		}
	}
}

func TestWriteAdminMCPMetricsEmptyUntilCounted(t *testing.T) {
	var b strings.Builder
	writeHeader := func(name, help, typ string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
	}
	writeAdminMCPMetrics(&b, "test-hive", writeHeader, adminmcp.NewCallCounters())
	if b.Len() != 0 {
		t.Fatalf("expected no series before a counter moved, got:\n%s", b.String())
	}
	writeAdminMCPMetrics(&b, "test-hive", writeHeader, nil)
	if b.Len() != 0 {
		t.Fatalf("expected no series for a nil counter set, got:\n%s", b.String())
	}
}

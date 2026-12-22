package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/adminmcp"
)

// The admin MCP tool-call counters (#26057) are exposed per tool and
// outcome, with the tool label bounded to a catalogue name: a call naming a
// tool that does not exist counts under "unknown", never under the
// caller-invented string.
func TestHandleMetricsAdminMCPCallsExposition(t *testing.T) {
	// The process-wide counters are shared with every other test in the
	// package that answers an admin MCP call, so exact values are asserted
	// against a private set; the handler is only checked for wiring.
	c := adminmcp.NewCallCounters()
	c.Record(adminmcp.CallToolLabel(adminmcp.ToolHiveStatus), adminmcp.CallOutcomeSuccess)
	c.Record(adminmcp.CallToolLabel("caller-invented-tool"), adminmcp.CallOutcomeError)
	c.Record(adminmcp.CallToolLabel("caller-invented-tool"), adminmcp.CallOutcomeError)

	var b strings.Builder
	writeAdminMCPCallMetrics(&b, "test-hive", func(name, help, typ string) {
		b.WriteString("# TYPE " + name + " " + typ + "\n")
	}, c)
	body := b.String()
	for _, want := range []string{
		"# TYPE hive_admin_mcp_calls_total counter",
		`hive_admin_mcp_calls_total{hive_id="test-hive",tool="hive_status",outcome="success"} 1`,
		`hive_admin_mcp_calls_total{hive_id="test-hive",tool="unknown",outcome="error"} 2`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics missing %q\n---\n%s", want, body)
		}
	}
	if strings.Contains(body, "caller-invented-tool") {
		t.Errorf("metrics expose a caller-invented tool label\n---\n%s", body)
	}

	// Wiring: /metrics serves the process-wide set.
	adminmcp.DefaultCallCounters().Record(adminmcp.CallToolLabel(adminmcp.ToolHiveStatus), adminmcp.CallOutcomeSuccess)
	s := covApiServer(t)
	s.deps.Config.HiveID = "test-hive"
	t.Setenv("HIVE_METRICS_TOKEN", "sk-metrics")
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer sk-metrics")
	rec := httptest.NewRecorder()
	s.handleMetrics(rec, req)
	if !strings.Contains(rec.Body.String(), `hive_admin_mcp_calls_total{hive_id="test-hive",tool="hive_status",outcome="success"}`) {
		t.Errorf("/metrics does not expose the process-wide admin MCP counters\n---\n%s", rec.Body.String())
	}
}

// No series are written before the first admin MCP call is answered, like
// the stacked-PR counters.
func TestWriteAdminMCPCallMetricsEmptyWithoutSamples(t *testing.T) {
	var b strings.Builder
	writeAdminMCPCallMetrics(&b, "test-hive", func(name, help, typ string) {
		t.Errorf("header written for an empty counter set: %s", name)
	}, adminmcp.NewCallCounters())
	if b.String() != "" {
		t.Errorf("empty counter set wrote series\n---\n%s", b.String())
	}
}

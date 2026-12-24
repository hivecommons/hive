package main

import (
	"testing"

	"github.com/hivecommons/hive/crux/taskmcp"
	"github.com/hivecommons/hive/pkg/config"
)

// Agents run beside the dashboard, so the task MCP URL they are launched with
// must be the local port whatever public address the hive has. A self-hosted
// hive with the hub enabled was handing out "<hiveID>.<hub host>", which the
// hub answers with 503 because it cannot reach that hive.
func TestTaskMCPURLForAgentsIsAlwaysLocal(t *testing.T) {
	const want = "http://localhost:3002" + taskmcp.EndpointPath
	cases := []struct {
		name   string
		mutate func(*config.Config)
	}{
		{"hub enabled, no other address", func(*config.Config) {}},
		{"hub-owned dashboard_url", func(c *config.Config) { c.Hub.DashboardURL = "https://byo-example.hive.hivecommons.dev" }},
		{"dashboard.public_url", func(c *config.Config) { c.Dashboard.PublicURL = "https://hive.example.org" }},
	}
	for _, tc := range cases {
		cfg := &config.Config{}
		cfg.HiveID = "byo-example"
		cfg.Hub.Enabled = true
		cfg.Hub.URL = "https://hive.hivecommons.dev"
		cfg.Dashboard.Port = 3002
		tc.mutate(cfg)
		b := &boot{cfg: cfg}
		b.dashboardURLForFreshHeartbeat = func() string {
			return resolveSpokeDashboardURL(b.cfg, func() string { return "" })
		}
		if got := b.taskMCPURLForAgents(); got != want {
			t.Errorf("%s: agent task MCP URL = %q, want %q", tc.name, got, want)
		}
	}
}

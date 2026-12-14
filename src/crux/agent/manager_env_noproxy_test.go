package agent

import (
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

func TestAgentNoProxy(t *testing.T) {
	const loop = "127.0.0.1,localhost,::1"
	cases := []struct {
		name, url, want string
	}{
		{"unset", "", loop},
		{"ipv4 with port", "http://172.18.0.1:18765/v1/snapshot", loop + ",172.18.0.1"},
		{"hostname", "http://broker.internal:8080", loop + ",broker.internal"},
		{"ipv6 literal", "http://[fd00::1]:18765", loop + ",fd00::1"},
		{"ipv6 loopback with port", "http://[::1]:8080", loop},
		{"wildcard", "http://*", loop},
		{"wildcard subdomain", "http://*.example.com", loop},
		{"leading dot", "http://.example.com", loop},
		{"trailing dot", "http://example.com.", loop},
		{"invalid", "http://[::1", loop},
		{"link-local", "http://169.254.169.254/latest/meta-data", loop},
		{"metadata name", "http://metadata.google.internal/computeMetadata/v1", loop},
		{"no host", "/just/a/path", loop},
		{"opaque", "mailto:x@y", loop},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("OMP_AUTH_BROKER_URL", tc.url)
			if got := agentNoProxy(nil); got != tc.want {
				t.Errorf("agentNoProxy(nil) = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAgentNoProxyMCPConnections(t *testing.T) {
	const loop = "127.0.0.1,localhost,::1"
	t.Setenv("OMP_AUTH_BROKER_URL", "http://broker.internal:8080")
	conns := []config.ConnectionConfig{
		{Name: "atlassian", Type: "mcp", URI: "http://hive-mcp:8090/atlassian/mcp"},
		{Name: "slack", Type: "mcp", URI: "http://hive-mcp:8090/slack/mcp"},
		{Name: "gcp", Type: "mcp", URI: " https://10.0.0.7:8091/logging/mcp "},
		{Name: "no-port", Type: "mcp", URI: "http://mcp-lan/mcp"},
		{Name: "broker-dup", Type: "mcp", URI: "http://broker.internal:8080/mcp"},
		{Name: "local", Type: "mcp", URI: "stdio:///usr/local/bin/mcp-github"},
		{Name: "api", Type: "api", URI: "http://internal-api:8080"},
		{Name: "wild", Type: "mcp", URI: "http://*.svc:8080/mcp"},
		{Name: "ipv6-loopback", Type: "mcp", URI: "http://[::1]:9000/mcp"},
	}
	want := loop + ",broker.internal,hive-mcp:8090,10.0.0.7:8091,mcp-lan"
	if got := agentNoProxy(conns); got != want {
		t.Errorf("agentNoProxy(conns) = %q, want %q", got, want)
	}
}

func TestAgentNoProxyMCPConnectionsRefuseLinkLocalAndMetadata(t *testing.T) {
	const loop = "127.0.0.1,localhost,::1"
	t.Setenv("OMP_AUTH_BROKER_URL", "")
	conns := []config.ConnectionConfig{
		{Name: "private-ok", Type: "mcp", URI: "http://hive-mcp:8090/mcp"},
		{Name: "imds-v4", Type: "mcp", URI: "http://169.254.169.254/latest/meta-data"},
		{Name: "imds-v4-mapped", Type: "mcp", URI: "http://[::ffff:169.254.169.254]/latest/meta-data"},
		{Name: "link-local-v6", Type: "mcp", URI: "http://[fe80::1]:8090/mcp"},
		{Name: "alibaba", Type: "mcp", URI: "http://100.100.100.200/latest/meta-data"},
		{Name: "gcp-name", Type: "mcp", URI: "http://metadata.google.internal/computeMetadata/v1"},
		{Name: "gcp-subdomain", Type: "mcp", URI: "http://foo.metadata.google.internal/computeMetadata/v1"},
		{Name: "aws-name", Type: "mcp", URI: "http://instance-data.ec2.internal/latest"},
		{Name: "empty-port", Type: "mcp", URI: "http://hive-mcp:/mcp"},
	}
	want := loop + ",hive-mcp:8090"
	if got := agentNoProxy(conns); got != want {
		t.Errorf("agentNoProxy(conns) = %q, want %q", got, want)
	}
}

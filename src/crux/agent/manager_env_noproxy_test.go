package agent

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/config"
)

const loopNoProxy = "127.0.0.1,localhost,::1"

func TestAgentNoProxy(t *testing.T) {
	cases := []struct {
		name, url, want string
	}{
		{"unset", "", loopNoProxy},
		{"ipv4 with port", "http://172.18.0.1:18765/v1/snapshot", loopNoProxy + ",172.18.0.1"},
		{"hostname", "http://broker.internal:8080", loopNoProxy + ",broker.internal"},
		{"ipv6 literal", "http://[fd00::1]:18765", loopNoProxy + ",fd00::1"},
		{"ipv6 loopback with port", "http://[::1]:8080", loopNoProxy},
		{"metadata literal", "http://169.254.169.254", loopNoProxy},
		{"link-local ipv6", "http://[fe80::1]:80", loopNoProxy},
		{"wildcard", "http://*", loopNoProxy},
		{"wildcard subdomain", "http://*.example.com", loopNoProxy},
		{"leading dot", "http://.example.com", loopNoProxy},
		{"trailing dot", "http://example.com.", loopNoProxy},
		{"invalid", "http://[::1", loopNoProxy},
		{"no host", "/just/a/path", loopNoProxy},
		{"opaque", "mailto:x@y", loopNoProxy},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("OMP_AUTH_BROKER_URL", tc.url)
			if got := agentNoProxy(nil); got != tc.want {
				t.Errorf("agentNoProxy() = %q, want %q", got, tc.want)
			}
		})
	}
}

func stubNoProxyLookup(t *testing.T, answers map[string][]string) {
	t.Helper()
	orig := lookupNoProxyHost
	t.Cleanup(func() { lookupNoProxyHost = orig })
	lookupNoProxyHost = func(_ context.Context, host string) ([]netip.Addr, error) {
		ips, ok := answers[host]
		if !ok {
			return nil, errors.New("no such host")
		}
		addrs := make([]netip.Addr, len(ips))
		for i, ip := range ips {
			addrs[i] = netip.MustParseAddr(ip)
		}
		return addrs, nil
	}
}

func TestAgentNoProxyMCPConnections(t *testing.T) {
	t.Setenv("OMP_AUTH_BROKER_URL", "http://broker.internal:8080")
	stubNoProxyLookup(t, map[string][]string{
		"hive-mcp":     {"34.118.230.10"},
		"mcp.internal": {"10.1.2.3"},
		"metadata":     {"169.254.169.254"},
		"mixed":        {"10.0.0.9", "169.254.169.254"},
		"alibaba-meta": {"100.100.100.200"},
	})
	conns := []config.ConnectionConfig{
		{Name: "atlassian", Type: "mcp", URI: "http://hive-mcp:8090/atlassian/mcp"},
		{Name: "slack", Type: "mcp", URI: "http://hive-mcp:8090/slack/mcp"},
		{Name: "grafana", Type: "mcp", URI: "http://hive-mcp:8000/mcp"},
		{Name: "no-port", Type: "mcp", URI: "https://mcp.internal/mcp"},
		{Name: "gcp", Type: "mcp", URI: " https://10.0.0.7:8091/logging/mcp "},
		{Name: "ipv6", Type: "mcp", URI: "http://[fd00::7]:8091/mcp"},
		{Name: "local", Type: "mcp", URI: "stdio:///usr/local/bin/mcp-github"},
		{Name: "api", Type: "api", URI: "http://internal-api:8080"},
		{Name: "wild", Type: "mcp", URI: "http://*.svc:8080/mcp"},
		{Name: "meta-literal", Type: "mcp", URI: "http://169.254.169.254/computeMetadata"},
		{Name: "meta-name", Type: "mcp", URI: "http://metadata:80/mcp"},
		{Name: "meta-mixed", Type: "mcp", URI: "http://mixed:80/mcp"},
		{Name: "meta-alibaba", Type: "mcp", URI: "http://alibaba-meta/mcp"},
		{Name: "unresolvable", Type: "mcp", URI: "http://gone.internal:80/mcp"},
	}
	want := loopNoProxy + ",broker.internal,hive-mcp:8090,hive-mcp:8000,mcp.internal,10.0.0.7:8091,[fd00::7]:8091"
	if got := agentNoProxy(conns); got != want {
		t.Errorf("agentNoProxy() =\n %q\nwant\n %q", got, want)
	}
}

func TestAgentNoProxyBareHostCoversPorts(t *testing.T) {
	t.Setenv("OMP_AUTH_BROKER_URL", "")
	stubNoProxyLookup(t, map[string][]string{"mcp.internal": {"10.1.2.3"}})
	conns := []config.ConnectionConfig{
		{Name: "a", Type: "mcp", URI: "https://mcp.internal/mcp"},
		{Name: "b", Type: "mcp", URI: "http://mcp.internal:8080/mcp"},
	}
	if got, want := agentNoProxy(conns), loopNoProxy+",mcp.internal"; got != want {
		t.Errorf("agentNoProxy() = %q, want %q", got, want)
	}
}

func TestAgentNoProxyLookupsShareOneBudget(t *testing.T) {
	t.Setenv("OMP_AUTH_BROKER_URL", "")
	orig := lookupNoProxyHost
	t.Cleanup(func() { lookupNoProxyHost = orig })
	var deadlines []time.Time
	lookupNoProxyHost = func(ctx context.Context, host string) ([]netip.Addr, error) {
		d, ok := ctx.Deadline()
		if !ok {
			t.Fatalf("lookup for %s has no deadline", host)
		}
		deadlines = append(deadlines, d)
		return nil, errors.New("no such host")
	}
	conns := []config.ConnectionConfig{
		{Name: "a", Type: "mcp", URI: "http://a.internal:1/mcp"},
		{Name: "b", Type: "mcp", URI: "http://b.internal:1/mcp"},
	}
	if got := agentNoProxy(conns); got != loopNoProxy {
		t.Errorf("agentNoProxy() = %q, want %q", got, loopNoProxy)
	}
	if len(deadlines) != 2 || !deadlines[0].Equal(deadlines[1]) {
		t.Errorf("lookups got deadlines %v, want one shared deadline", deadlines)
	}
	if d := time.Until(deadlines[0]); d > noProxyLookupBudget {
		t.Errorf("deadline %v away, want at most %v", d, noProxyLookupBudget)
	}
}

package agent

import (
	"context"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/config"
)

// noProxyHostRe matches a plain DNS hostname.
var noProxyHostRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*$`)

// noProxyExtraMetadata lists instance-metadata addresses outside link-local:
// Alibaba Cloud (in the CGNAT range, which cluster services also use, so the
// range itself cannot be barred) and the AWS IPv6 endpoint.
var noProxyExtraMetadata = []netip.Addr{
	netip.MustParseAddr("100.100.100.200"),
	netip.MustParseAddr("fd00:ec2::254"),
}

// noProxyLookupBudget bounds all connection host lookups of one env build
// together, so many unresolvable names cannot stall an agent launch.
const noProxyLookupBudget = 2 * time.Second

// lookupNoProxyHost resolves a connection host. A var so tests need no DNS.
var lookupNoProxyHost = func(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// agentNoProxy returns the NO_PROXY value handed to agents: loopback, the
// host of OMP_AUTH_BROKER_URL, and one entry per http(s) MCP connection the
// operator configured for the agent. Nothing else is added, so every other
// private address stays behind the proxy's destination guard.
//
// A connection URI with an explicit port yields host:port, so the bypass does
// not cover other ports on that host (an API server on :6443, say).
//
// An entry is skipped when its host is not an IP literal or a plain DNS name
// (NO_PROXY reads wildcards and stray dots as "bypass everything" or a suffix
// match), or when it is a link-local, metadata, multicast or unspecified
// address. A connection host name is also skipped when it does not resolve or
// resolves to such an address; a skipped connection is logged. The lookups
// run when the agent env is built, share one time budget, and a name
// re-pointed later is caught only at the next agent start.
func agentNoProxy(conns []config.ConnectionConfig) string {
	entries := strings.Split(loopbackNoProxy, ",")
	add := func(e string) {
		if !slices.Contains(entries, e) {
			entries = append(entries, e)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), noProxyLookupBudget)
	defer cancel()
	if u, ok := noProxyURL(os.Getenv("OMP_AUTH_BROKER_URL")); ok {
		add(u.Hostname())
	}
	for _, c := range conns {
		if c.Type != "mcp" {
			continue
		}
		u, ok := noProxyURL(c.URI)
		if !ok || (u.Scheme != "http" && u.Scheme != "https") {
			continue
		}
		host := u.Hostname()
		if reason := noProxyHostUnsafe(ctx, host); reason != "" {
			slog.Warn("MCP connection host stays behind the proxy", "connection", c.Name, "host", host, "reason", reason)
			continue
		}
		// A bare host entry already covers every port on that host.
		if port := u.Port(); port != "" && !slices.Contains(entries, host) {
			add(net.JoinHostPort(host, port))
		} else {
			add(host)
		}
	}
	return strings.Join(entries, ",")
}

// noProxyURL parses rawURL and reports whether its host may be listed.
func noProxyURL(rawURL string) (*url.URL, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, false
	}
	host := u.Hostname()
	if addr, err := netip.ParseAddr(host); err == nil {
		return u, !noProxyForbiddenAddr(addr)
	}
	return u, noProxyHostRe.MatchString(host)
}

// noProxyHostUnsafe returns why host must stay behind the proxy, or "".
func noProxyHostUnsafe(ctx context.Context, host string) string {
	if _, err := netip.ParseAddr(host); err == nil {
		return "" // literal, already checked by noProxyURL
	}
	addrs, err := lookupNoProxyHost(ctx, host)
	switch {
	case err != nil:
		return "lookup failed: " + err.Error()
	case len(addrs) == 0:
		return "no address"
	case slices.ContainsFunc(addrs, noProxyForbiddenAddr):
		return "resolves to a link-local or metadata address"
	}
	return ""
}

func noProxyForbiddenAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	return addr.IsUnspecified() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() || slices.Contains(noProxyExtraMetadata, addr)
}

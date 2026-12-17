package proxy

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"
)

const sandboxReadResolveTimeout = 5 * time.Second

// guardChainedDestination closes the hostname bypass of the tunnel's private
// address guard (#24623). When the tunnel is chained through an upstream
// proxy, that proxy resolves the name, and the dialer's guard can only
// classify a literal IP, so a Job could name a private-DNS host and reach the
// private estate through the proxy. For sandbox Jobs, which are untrusted, the
// relay resolves the name itself and refuses when any address is private,
// loopback, link-local or CGNAT, or when it cannot resolve the name at all
// (fail closed). HIVE_PROXY_ALLOW_PRIVATE_FORWARD turns the guard off, as it
// does for the direct path. The check is not pinned to the proxy's own later
// lookup, so a DNS answer that changes between the two is a residual gap that
// the upstream proxy's egress policy must cover.
func (r *SandboxReadRelay) guardChainedDestination(host string) error {
	hostport := net.JoinHostPort(host, sandboxReadHTTPSPort)
	if r.p.allowPrivateForward || r.p.upstream.ProxyFor(hostport) == nil {
		return nil
	}
	if addr, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		if reason := plainForwardDenyReasonAddr(addr); reason != "" {
			return fmt.Errorf("%s address", reason)
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), sandboxReadResolveTimeout)
	defer cancel()
	resolve := r.resolve
	if resolve == nil {
		resolve = func(ctx context.Context, h string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", h)
		}
	}
	addrs, err := resolve(ctx, host)
	if err != nil || len(addrs) == 0 {
		return fmt.Errorf("%s cannot be resolved here to check it is not a private address", host)
	}
	for _, a := range addrs {
		if reason := plainForwardDenyReasonAddr(a); reason != "" {
			return fmt.Errorf("%s resolves to a %s address", host, reason)
		}
	}
	return nil
}

package proxy

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"time"
)

// The chained-leg destination guard (#28742).
//
// When an uninspected tunnel's upstream leg is chained through a corporate
// forward proxy (network.upstream_proxy, SetUpstreamProxy), that proxy resolves
// the destination name, so the direct leg's Control-hook guard never runs: the
// kernel connects to the upstream proxy's address and nobody classifies the
// destination the agent named. Until this guard existed, the chained branch of
// dialUpstreamRaw classified a destination only when the agent spelled it as a
// literal IP; a hostname was handed to the upstream proxy unresolved, so an
// agent could name a private-DNS host and the proxy whose job is to bar the
// private estate forwarded exactly the request that reaches it — the general
// form of the bypass fixed for sandbox Jobs in #24623.
//
// The rule is the one the sandbox read relay's guardChainedDestination already
// enforced, lifted here so every leg that can carry an agent-named chained
// destination — the CONNECT passthrough, the transparent-TLS SNI passthrough
// and the relay — shares it and the legs cannot drift: resolve the name locally
// before handing the target to the upstream proxy and refuse it when any answer
// is private, loopback, link-local, CGNAT or otherwise not globally routable,
// and fail closed when the name does not resolve here at all.
// HIVE_PROXY_ALLOW_PRIVATE_FORWARD=true (plain_forward_guard.go) lifts it
// exactly as it lifts the direct-leg guard.
//
// The check is not pinned to the upstream proxy's own later lookup of the same
// name, so a DNS answer that changes between the two is a residual gap the
// upstream proxy's egress policy must cover.

// chainedDestinationResolveTimeout bounds the guard's local name lookup. It
// matches the timeout the sandbox relay's guard has always used.
const chainedDestinationResolveTimeout = 5 * time.Second

// chainedReasonUnresolvable is the destination class of a name the proxy could
// not resolve locally. The guard fails closed: a name it cannot classify is
// refused rather than handed to the upstream proxy unresolved.
const chainedReasonUnresolvable = "unresolvable"

// chainedDestinationResolver resolves one host name for the chained-leg guard.
// Tests substitute one so the guard stays offline; nil means the process
// resolver.
type chainedDestinationResolver func(ctx context.Context, host string) ([]netip.Addr, error)

// resolveChainedDestination is the default resolver.
func resolveChainedDestination(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// chainedDestinationClass classifies a destination about to be handed to the
// chained upstream proxy. It returns the plainForward* reason that bars it — or
// chainedReasonUnresolvable when the name did not resolve here — and
// fromResolution reporting whether the verdict came from resolving the name
// rather than from a literal IP the agent named. reason "" means the
// destination may be forwarded.
func (p *GitHubProxy) chainedDestinationClass(hostport string, resolve chainedDestinationResolver) (reason string, fromResolution bool) {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	if addr, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return plainForwardDenyReasonAddr(addr), false
	}
	if resolve == nil {
		resolve = resolveChainedDestination
	}
	ctx, cancel := context.WithTimeout(context.Background(), chainedDestinationResolveTimeout)
	defer cancel()
	addrs, err := resolve(ctx, host)
	if err != nil || len(addrs) == 0 {
		return chainedReasonUnresolvable, true
	}
	for _, a := range addrs {
		if reason := plainForwardDenyReasonAddr(a); reason != "" {
			return reason, true
		}
	}
	return "", true
}

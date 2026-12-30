package proxy

import (
	"fmt"
	"net"
)

// guardChainedDestination closes the hostname bypass of the tunnel's private
// address guard (#24623). When the tunnel is chained through an upstream
// proxy, that proxy resolves the name, and the dialer's guard can only
// classify a literal IP, so a Job could name a private-DNS host and reach the
// private estate through the proxy. For sandbox Jobs, which are untrusted, the
// relay resolves the name itself and refuses when any address is private,
// loopback, link-local or CGNAT, or when it cannot resolve the name at all
// (fail closed). HIVE_PROXY_ALLOW_PRIVATE_FORWARD turns the guard off, as it
// does for the direct path. The classification is shared with the agent-facing
// tunnel legs (chained_destination_guard.go, #28742); this wrapper keeps the
// relay's own refusal message. The check is not pinned to the proxy's own
// later lookup, so a DNS answer that changes between the two is a residual gap
// that the upstream proxy's egress policy must cover.
func (r *SandboxReadRelay) guardChainedDestination(host string) error {
	hostport := net.JoinHostPort(host, sandboxReadHTTPSPort)
	if r.p.allowPrivateForward || r.p.upstream.ProxyFor(hostport) == nil {
		return nil
	}
	reason, fromResolution := r.p.chainedDestinationClass(hostport, r.resolve)
	switch {
	case reason == "":
		return nil
	case reason == chainedReasonUnresolvable:
		return fmt.Errorf("%s cannot be resolved here to check it is not a private address", host)
	case !fromResolution:
		return fmt.Errorf("%s address", reason)
	default:
		return fmt.Errorf("%s resolves to a %s address", host, reason)
	}
}

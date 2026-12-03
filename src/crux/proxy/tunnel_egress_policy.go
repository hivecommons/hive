package proxy

import (
	"fmt"
	"net"
	"net/http"
	"syscall"
	"time"

	"github.com/hivecommons/hive/crux/upstreamproxy"
)

// Operator destination policy for uninspected egress (hivecommons/hive#21081).
//
// OPT-IN. With no allow and no deny pattern installed, the policy pointer stays
// nil and every egress path below takes exactly the code path it took before
// this file existed: the same shared plain-forward transports, the same tunnel
// dialer, the same refusals. Only an operator who writes
// `network.tunnel_egress.allow` or `.deny` gets new refusals.
//
// The policy covers the three uninspected legs the destination guard in
// plain_forward_guard.go already covers: the CONNECT passthrough, the
// transparent-TLS passthrough and the plain-HTTP forward. Inspected traffic
// (the GitHub API, intercepted inference and Linear hosts) is not tunnelled and
// is not subject to it.
//
// A destination is described by two names: the host the caller asked for and
// the address the dialer actually connects to. Each list matches when EITHER
// name matches one of its patterns, so an operator can write a hostname, a
// suffix, an IP or a CIDR and have it hold whichever way the destination was
// spelled. Deny is checked first and always wins; a non-empty allow list then
// refuses everything it does not match. The check runs in the dialer's Control
// hook, after name resolution, so the address checked is the address the
// kernel is about to connect to (the same reasoning as the destination guard:
// a public name pointed somewhere else is judged by where it really goes).
//
// When the upstream leg is chained through a corporate forward proxy
// (network.upstream_proxy), the forward proxy resolves the name, so only the
// host the caller named (or a literal IP it named) can be matched.

// Values of TunnelEgressRecord.Policy: which operator list refused a
// destination. Empty on every row the operator policy did not refuse.
const (
	TunnelEgressPolicyDenylist       = "denylist"
	TunnelEgressPolicyNotAllowlisted = "not_allowlisted"
)

// tunnelEgressPolicy is one parsed, immutable operator policy. A nil pointer
// means "no policy": today's behaviour.
type tunnelEgressPolicy struct {
	allow upstreamproxy.HostPatterns
	deny  upstreamproxy.HostPatterns
	// transport is the plain-HTTP forward transport for this policy, built once
	// so keep-alive pooling works as it does for the shared transports.
	transport *http.Transport
}

// egressPolicyDenied is the dial-time refusal the policy returns from the
// Control hook (or before a chained dial). Handlers recover it with errors.As
// to answer 403 with the reason instead of 502.
type egressPolicyDenied struct {
	host     string // destination as the caller named it (host or host:port)
	resolved string // ip:port the dialer was about to reach; "" when unresolved
	list     string // TunnelEgressPolicyDenylist or TunnelEgressPolicyNotAllowlisted
	rule     string // the deny pattern that matched; "" for not_allowlisted
}

func (e *egressPolicyDenied) Error() string {
	target := e.host
	if e.resolved != "" {
		target = fmt.Sprintf("%s (%s)", e.host, e.resolved)
	}
	if e.list == TunnelEgressPolicyDenylist {
		return fmt.Sprintf("operator egress policy refuses %s: matches deny pattern %q (network.tunnel_egress.deny)", target, e.rule)
	}
	return fmt.Sprintf("operator egress policy refuses %s: not on the allowlist (network.tunnel_egress.allow)", target)
}

// SetTunnelEgressPolicy installs the operator's allow and deny patterns for
// uninspected egress (same grammar as network.upstream_proxy.hosts: exact
// host, "*.domain", ".domain", IP literal, CIDR or "*"). Both empty removes the
// policy and restores today's behaviour exactly. A malformed pattern is an
// error and leaves the installed policy unchanged. Call it after construction:
// the plain-forward transport it builds honours the proxy's
// HIVE_PROXY_ALLOW_PRIVATE_FORWARD choice.
func (p *GitHubProxy) SetTunnelEgressPolicy(allow, deny []string) error {
	allowPatterns, err := upstreamproxy.ParseHostPatterns(allow)
	if err != nil {
		return fmt.Errorf("network.tunnel_egress.allow: %w", err)
	}
	denyPatterns, err := upstreamproxy.ParseHostPatterns(deny)
	if err != nil {
		return fmt.Errorf("network.tunnel_egress.deny: %w", err)
	}
	if allowPatterns.Len() == 0 && denyPatterns.Len() == 0 {
		p.tunnelPolicy.Store(nil)
		return nil
	}
	pol := &tunnelEgressPolicy{allow: allowPatterns, deny: denyPatterns}
	pol.transport = newPlainForwardTransport(!p.allowPrivateForward, pol)
	p.tunnelPolicy.Store(pol)
	if p.logger != nil {
		p.logger.Info("proxy: operator tunnel egress policy enabled — uninspected tunnels and plain-HTTP forwards outside it are refused",
			"allow_patterns", allowPatterns.Len(), "deny_patterns", denyPatterns.Len())
	}
	return nil
}

// check judges one destination: host is what the caller named, address the
// "ip:port" the dialer is about to connect to ("" when the name is resolved
// elsewhere, as on a chained upstream leg). It returns nil when allowed.
func (pol *tunnelEgressPolicy) check(host, address string) *egressPolicyDenied {
	ip := resolvedIP(address)
	if rule, ok := pol.deny.Match(host); ok {
		return &egressPolicyDenied{host: host, resolved: address, list: TunnelEgressPolicyDenylist, rule: rule}
	}
	if rule, ok := pol.deny.Match(ip); ok {
		return &egressPolicyDenied{host: host, resolved: address, list: TunnelEgressPolicyDenylist, rule: rule}
	}
	if pol.allow.Len() == 0 {
		return nil
	}
	if _, ok := pol.allow.Match(host); ok {
		return nil
	}
	if _, ok := pol.allow.Match(ip); ok {
		return nil
	}
	return &egressPolicyDenied{host: host, resolved: address, list: TunnelEgressPolicyNotAllowlisted}
}

// wrapDialer layers the policy into d's Control hook for a dial to host. The
// existing hook (the destination guard and SO_MARK) runs first, so a
// non-routable address keeps the guard's own refusal and message; the policy
// then judges the same resolved address. The socket is not connected until
// Control returns nil, so a refusal sends nothing.
func (pol *tunnelEgressPolicy) wrapDialer(d *net.Dialer, host string) *net.Dialer {
	inner := d.Control
	d.Control = func(network, address string, c syscall.RawConn) error {
		if inner != nil {
			if err := inner(network, address, c); err != nil {
				return err
			}
		}
		if denied := pol.check(host, address); denied != nil {
			return denied
		}
		return nil
	}
	return d
}

// recordPolicyRefusal writes the audit row for a destination the operator
// policy refused (kind is one of the TunnelEgressKind values; defaultPort
// fills in a hostport that named none).
func (p *GitHubProxy) recordPolicyRefusal(kind, agent, hostport string, defaultPort int, denied *egressPolicyDenied, start time.Time) {
	host, port := splitHostPortDefault(hostport, defaultPort)
	p.auditTunnelEgress(TunnelEgressRecord{
		Agent:      agent,
		Kind:       kind,
		Host:       host,
		Port:       port,
		ResolvedIP: resolvedIP(denied.resolved),
		Start:      start,
		End:        time.Now(),
		Outcome:    TunnelEgressOutcomeRefused,
		Policy:     denied.list,
	})
}

// logPolicyRefusal logs and counts a policy refusal. Unlike a loopback
// destination-guard refusal, an operator policy refusal is always counted: the
// operator chose to bar the destination.
func (p *GitHubProxy) logPolicyRefusal(msg, agent string, denied *egressPolicyDenied) {
	p.logger.Warn(msg, "agent", agent, "host", denied.host, "resolved", denied.resolved,
		"policy", denied.list, "pattern", denied.rule)
	p.countViolation(agent)
}

package proxy

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"syscall"
	"time"
)

// The plain-HTTP (non-CONNECT) forward path and the uninspected tunnel paths
// (a CONNECT to a host the proxy neither inspects nor intercepts, and the
// transparent-TLS passthrough for such a host) are the egress paths through
// this proxy that carried NO destination policy at all: handleConn hands every
// non-CONNECT request to forwardPlainDirect, which RoundTripped it unchanged,
// and tunnelDirect dialled whatever host:port the CONNECT line named. An agent
// that sets a proxy URL by hand — or simply asks its CLI for
// `http://<anything>`, or sends `CONNECT 169.254.169.254:80` — therefore had
// the proxy open a connection on its behalf, from the PROXY's uid, to any
// address the agent named. The forced egress gate does not cover it: the
// iptables rule only redirects :443, so plain HTTP is reachable only through
// this path, and the proxy's own uid is exempted from the redirect precisely
// so its upstream dials work.
//
// The interesting targets are not on the public internet, where the agent's
// own egress would have reached anyway. They are the addresses only the pod
// can see: the hive's own loopback services beside the proxy (the inference
// translator on :18444, the decision endpoint of hivecommons/hive#8939, the
// dashboard/API), the cloud instance-metadata service on 169.254.169.254
// (node credentials on most clouds), and the cluster-internal RFC1918 estate
// (the Kubernetes API, other spokes, internal registries).
//
// So the plain forward and uninspected tunnel paths dial only globally
// routable addresses. The check
// runs in the dialer's Control hook rather than on the request's host string:
// Control is called AFTER name resolution with the concrete remote address, so
// a hostname that resolves to 127.0.0.1 or 169.254.169.254 — a public DNS
// record pointed inward, the classic SSRF/DNS-rebinding shape — is refused on
// exactly the same evidence as a literal IP, and the connection that is
// actually opened is the one that was checked.

// plainForwardAllowPrivateEnv lifts the destination guard for deployments that
// genuinely egress to a private network over plain HTTP (a LAN mirror or an
// internal registry on a native/laptop install, where no cluster estate sits
// behind the proxy to protect). Boot-time operator choice, read once at
// construction, same shape as HIVE_PROXY_ADVISORY_OK: only the exact string
// "true" turns it on.
const plainForwardAllowPrivateEnv = "HIVE_PROXY_ALLOW_PRIVATE_FORWARD"

func plainForwardAllowPrivate() bool {
	return strings.TrimSpace(os.Getenv(plainForwardAllowPrivateEnv)) == "true"
}

// Destination classes refused on the plain forward path. The reason strings are
// user-facing: they appear in the 403 body an agent's curl prints, so they name
// what was refused rather than a policy code.
const (
	plainForwardReasonLoopback      = "loopback"
	plainForwardReasonLinkLocal     = "link-local"
	plainForwardReasonMulticast     = "multicast"
	plainForwardReasonPrivate       = "private"
	plainForwardReasonCGNAT         = "carrier-grade NAT"
	plainForwardReasonUnspecified   = "unspecified"
	plainForwardReasonBenchmark     = "benchmark"
	plainForwardReasonBroadcast     = "broadcast"
	plainForwardReasonReserved      = "reserved"
	plainForwardReasonDocumentation = "documentation"
)

// cgnatPrefix is RFC 6598 100.64.0.0/10. It is neither RFC 1918 (so
// netip.Addr.IsPrivate does not report it) nor routable on the public
// internet; several managed Kubernetes platforms number pod and service
// networks out of it, which is exactly the estate this guard protects.
//
// nat64Prefix (RFC 6052) and sixToFour (RFC 3056) are the embedded-IPv4
// spellings of the same estate: a NAT64 address carries the IPv4 destination
// in its low 32 bits (bytes 12-15, after the 96-bit prefix) and a 6to4
// address carries it immediately after the prefix (bytes 2-5), so both are
// classified by the IPv4 address they carry, mirroring src/pkg/netguard.
var (
	cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")
	nat64Prefix = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour   = netip.MustParsePrefix("2002::/16")
)

// Additional non-globally-routable prefixes that netip.Addr predicates do not
// classify as private or unspecified: RFC 1122 "this network" (0.0.0.0/8),
// RFC 2544 benchmark space (198.18.0.0/15), limited broadcast
// (255.255.255.255/32), RFC 1112 reserved space (240.0.0.0/4), RFC 6890 IETF
// protocol assignments (192.0.0.0/24), and the documentation ranges (RFC 5737
// 192.0.2.0/24, 198.51.100.0/24, 203.0.113.0/24; RFC 3849 2001:db8::/32).
var (
	thisNetworkPrefix        = netip.MustParsePrefix("0.0.0.0/8")
	benchmarkPrefix          = netip.MustParsePrefix("198.18.0.0/15")
	broadcastPrefix          = netip.MustParsePrefix("255.255.255.255/32")
	reservedPrefix           = netip.MustParsePrefix("240.0.0.0/4")
	protocolAssignmentPrefix = netip.MustParsePrefix("192.0.0.0/24")
	docTestNet1Prefix        = netip.MustParsePrefix("192.0.2.0/24")
	docTestNet2Prefix        = netip.MustParsePrefix("198.51.100.0/24")
	docTestNet3Prefix        = netip.MustParsePrefix("203.0.113.0/24")
	docV6Prefix              = netip.MustParsePrefix("2001:db8::/32")
)

// plainForwardDenied is the dial-time refusal, returned from the Control hook
// so http.Transport aborts the dial. forwardPlainDirect recovers it with
// errors.As to answer 403 (a policy refusal the agent can act on) instead of
// 502 (an upstream that failed).
type plainForwardDenied struct {
	target string
	reason string
}

func (e *plainForwardDenied) Error() string {
	return fmt.Sprintf("plain HTTP forward to %s refused: %s address", e.target, e.reason)
}

// plainForwardDenyReasonAddr names the class that bars an address, or "" when
// the address is globally routable and may be dialled.
func plainForwardDenyReasonAddr(addr netip.Addr) string {
	// An IPv4-mapped IPv6 address (::ffff:127.0.0.1) is the same host as its
	// IPv4 form, and a zone does not change the class of an address: unmap
	// and strip both so one rule covers every spelling. netip.Prefix.Contains
	// reports false for a zoned address, so a [64:ff9b::7f00:1%eth0] would
	// otherwise match no rule at all and pass (netguard strips the zone for
	// the same reason).
	addr = addr.Unmap().WithZone("")
	if !addr.IsValid() {
		return plainForwardReasonUnspecified
	}
	if addr.Is6() {
		b := addr.As16()
		switch {
		case nat64Prefix.Contains(addr):
			if reason := plainForwardDenyReasonAddr(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})); reason != "" {
				return reason
			}
		case sixToFour.Contains(addr):
			if reason := plainForwardDenyReasonAddr(netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]})); reason != "" {
				return reason
			}
		}
	}
	switch {
	case addr.IsUnspecified(), thisNetworkPrefix.Contains(addr):
		return plainForwardReasonUnspecified
	case addr.IsLoopback():
		return plainForwardReasonLoopback
	case addr.IsLinkLocalUnicast(), addr.IsLinkLocalMulticast():
		// 169.254.0.0/16 and fe80::/10 — cloud instance metadata lives here.
		return plainForwardReasonLinkLocal
	case addr.IsMulticast(), addr.IsInterfaceLocalMulticast():
		return plainForwardReasonMulticast
	case addr.IsPrivate():
		// RFC 1918 for IPv4, fc00::/7 (unique local) for IPv6.
		return plainForwardReasonPrivate
	case cgnatPrefix.Contains(addr):
		return plainForwardReasonCGNAT
	case benchmarkPrefix.Contains(addr):
		return plainForwardReasonBenchmark
	case broadcastPrefix.Contains(addr):
		// Check limited broadcast before reservedPrefix (240.0.0.0/4 covers it).
		return plainForwardReasonBroadcast
	case reservedPrefix.Contains(addr), protocolAssignmentPrefix.Contains(addr):
		return plainForwardReasonReserved
	case docTestNet1Prefix.Contains(addr), docTestNet2Prefix.Contains(addr), docTestNet3Prefix.Contains(addr), docV6Prefix.Contains(addr):
		return plainForwardReasonDocumentation
	}
	return ""
}

// plainForwardDenyReason classifies the "ip:port" the dialer is about to
// connect to. An address that does not parse as a literal IP cannot be
// classified and is refused: Control is always handed a resolved address, so
// an unparseable one means the policy could not be applied, and the deny
// direction is the safe one.
func plainForwardDenyReason(address string) string {
	host := address
	if h, _, err := net.SplitHostPort(address); err == nil {
		host = h
	}
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return plainForwardReasonUnspecified
	}
	return plainForwardDenyReasonAddr(addr)
}

// guardedPlainForwardTransport and unguardedPlainForwardTransport are built
// once and shared: a per-request Transport would drop keep-alives and leak
// idle connections. Which one a forward uses is the proxy's
// allowPrivateForward choice, so the policy stays a property of the
// deployment, not of the request.
var (
	guardedPlainForwardTransport   = newPlainForwardTransport(true, nil)
	unguardedPlainForwardTransport = newPlainForwardTransport(false, nil)
)

// guardedMarkDialer is markDialer with the destination check layered into the
// Control hook, so the address refused is the resolved one the kernel is about
// to connect to. It is the single dialer both the plain forward transport and
// the uninspected tunnel paths build on; keep the policy here so the two
// paths cannot drift apart.
func guardedMarkDialer(timeout time.Duration) *net.Dialer {
	dialer := markDialer(timeout)
	mark := dialer.Control
	dialer.Control = func(network, address string, c syscall.RawConn) error {
		if reason := plainForwardDenyReason(address); reason != "" {
			return &plainForwardDenied{target: address, reason: reason}
		}
		return mark(network, address, c)
	}
	return dialer
}

// tunnelDialer returns the dialer an uninspected tunnel (CONNECT passthrough
// or transparent-TLS passthrough) opens its upstream leg with: guarded unless
// the deployment lifted the guard with HIVE_PROXY_ALLOW_PRIVATE_FORWARD, the
// same boot-time choice the plain forward path honours. The zero value of
// allowPrivateForward is guarded, so a struct-literal GitHubProxy is
// protected without opting in.
func (p *GitHubProxy) tunnelDialer(timeout time.Duration) *net.Dialer {
	if p.allowPrivateForward {
		return markDialer(timeout)
	}
	return guardedMarkDialer(timeout)
}

// newPlainForwardTransport clones the standard transport (keeping its
// connection pooling and timeouts), drops its ProxyFromEnvironment so an
// HTTP_PROXY/HTTPS_PROXY on the proxy process is deliberately ignored — with
// it the dial-time check would see the upstream proxy's address instead of the
// agent-named destination and evaluate the wrong peer — and replaces the dialer so every plain forward is SO_MARKed like the proxy's
// other upstream dials — without the mark, forwarding `http://host:443` dials
// :443 and the forced-egress redirect sends it straight back into this proxy —
// and, when guarded, destination-checked at resolution time. A non-nil pol
// (the opt-in operator policy, tunnel_egress_policy.go) is layered on the same
// Control hook; the shared transports pass nil.
func newPlainForwardTransport(guard bool, pol *tunnelEgressPolicy) *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		dialer := markDialer(upstreamDialTimeout)
		if guard {
			dialer = guardedMarkDialer(upstreamDialTimeout)
		}
		if pol != nil {
			dialer = pol.wrapDialer(dialer, address)
		}
		return dialer.DialContext(ctx, network, address)
	}
	return transport
}

// plainForwardTransport returns the transport this proxy forwards plain HTTP
// through. The zero value of allowPrivateForward is the guarded one, so a
// GitHubProxy built as a struct literal (tests, embedders) is protected
// without opting in.
func (p *GitHubProxy) plainForwardTransport() http.RoundTripper {
	if pol := p.tunnelPolicy.Load(); pol != nil {
		return pol.transport
	}
	if p.allowPrivateForward {
		return unguardedPlainForwardTransport
	}
	return guardedPlainForwardTransport
}

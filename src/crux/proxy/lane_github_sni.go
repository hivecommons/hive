package proxy

import (
	"bytes"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"
)

// GitHub reached by IP literal or an unregistered alias (#20837).
//
// The person's-PR guard (relayLanePushGuarded) only sees github.com traffic
// that the proxy recognises by name: a CONNECT target or a transparent SNI.
// A caller could name something else and still reach GitHub:
//
//   - CONNECT 140.82.x.x:443 (or CONNECT some-alias:443), then its own TLS
//     with SNI github.com. The proxy tunneled it unread.
//   - A transparent ClientHello whose SNI is an IP literal. The proxy dialed
//     that address and tunneled it unread.
//
// For a CONNECT to :443 that would be tunneled, the proxy now reads the
// client's ClientHello before anything reaches the far end
// (tunnelByInnerSNI). When its SNI names the CONNECT target, or a host that
// is not GitHub, the bytes are replayed and the tunnel proceeds as before.
// When it names a GitHub host the target did not, the connection is handled
// as a CONNECT to that host: github.com goes through the guard relay,
// api.github.com through the full gate chain, and a GitHub host neither
// covers (a registered GHE host, codeload and other *.github.com names) is
// refused. A ClientHello that cannot be read within innerClientHelloTimeout,
// that does not parse, that carries no SNI or an IP-literal SNI, is refused:
// it is never tunneled unread.
//
// A transparent ClientHello's SNI is already the host the proxy acts on;
// an IP literal there (which RFC 6066 forbids) is refused
// (transparentSNIRefusal).
//
// The hive's own control plane and the operator rollback
// HIVE_PROXY_LANE_GITHUB_TUNNEL=true keep the old behaviour. Registered GHE
// hosts reached by name keep the tunnel until the proxy can trust their CA
// (#20859). Not covered: a client that uses an alias as its SNI as well and
// then speaks to GitHub under that name; by hostname that is
// indistinguishable from any other TLS site.

// innerClientHelloTimeout bounds how long a tunneled CONNECT may take to send
// its ClientHello. A TLS client sends it immediately after the CONNECT 200.
const innerClientHelloTimeout = 5 * time.Second

// tlsPort is the only CONNECT port whose inner ClientHello is read.
const tlsPort = "443"

// sshOverHTTPSHost is GitHub's SSH endpoint on :443. SSH has the server speak
// first, so there is no ClientHello to read; it stays a plain tunnel by name.
const sshOverHTTPSHost = "ssh.github.com"

// gitHubDomainSuffix marks the GitHub-owned names (codeload, www, uploads, and
// so on) that are not in the registry but are GitHub all the same.
const gitHubDomainSuffix = ".github.com"

// errClientHelloRead ends the probe handshake once the ClientHello is read.
var errClientHelloRead = errors.New("client hello read")

// guardedCaller reports whether agentName's github.com traffic is held to
// the person's-PR guard: every caller but the hive's own control plane. An
// unidentified caller is included; the guard looks the PR up with the
// caller's own credential and needs no lane identity for it (#20837).
func guardedCaller(agentName string) bool {
	return agentName != internalCallerName
}

// isGitHubFamilySNI reports whether host is a GitHub host: anything the
// registry knows, github.com, or a *.github.com name.
func isGitHubFamilySNI(host string) bool {
	h := canonicalHost(host)
	return IsGitHubHost(h) || h == lanePushGuardHost || strings.HasSuffix(h, gitHubDomainSuffix)
}

// isIPLiteral reports whether host is an IPv4 or IPv6 address.
func isIPLiteral(host string) bool {
	return net.ParseIP(strings.Trim(host, "[]")) != nil
}

// connectIntercepts reports whether a CONNECT to host from agentName is
// terminated by the proxy rather than tunneled.
func (p *GitHubProxy) connectIntercepts(host, agentName string) bool {
	return NeedsInspection(host) || p.hostNeedsMITMFor(host, agentName) || p.lanePushGuardOnly(host, agentName)
}

// innerSNIPeekApplies reports whether a CONNECT to hostport that would be
// tunneled must first have its ClientHello read.
func (p *GitHubProxy) innerSNIPeekApplies(hostport, agentName string) bool {
	if p.laneGitHubTunnel || !guardedCaller(agentName) {
		return false
	}
	host, port, err := net.SplitHostPort(hostport)
	if err != nil || port != tlsPort {
		return false
	}
	h := canonicalHost(host)
	// A registered GitHub host reached by name keeps its existing decision
	// (GHE: #20859); SSH on :443 has no ClientHello.
	return !IsGitHubHost(h) && h != sshOverHTTPSHost
}

// innerSNIVerdict is what a tunneled CONNECT to target does once its
// ClientHello names sni.
type innerSNIVerdict int

const (
	innerSNITunnel innerSNIVerdict = iota
	innerSNIIntercept
	innerSNIRefuse
)

// innerSNIRoute decides a CONNECT to target whose ClientHello names sni, with
// a reason when it is refused.
func (p *GitHubProxy) innerSNIRoute(target, sni, agentName string) (innerSNIVerdict, string) {
	t, s := canonicalHost(target), canonicalHost(sni)
	switch {
	case s == "":
		return innerSNIRefuse, "the ClientHello names no server, so the proxy cannot tell it is not GitHub"
	case isIPLiteral(s):
		return innerSNIRefuse, "the ClientHello names an IP address, which TLS does not allow"
	case s == t || !isGitHubFamilySNI(s):
		return innerSNITunnel, ""
	case p.connectIntercepts(s, agentName):
		return innerSNIIntercept, ""
	default:
		return innerSNIRefuse, "the ClientHello names GitHub host " + s + " through " + t + "; connect to " + s + " by name"
	}
}

// clientHelloRecorder lets a throwaway tls.Server read the ClientHello off a
// connection while keeping every byte it read for replay. Nothing is ever
// written back to the client and the connection is not closed.
type clientHelloRecorder struct {
	net.Conn
	read bytes.Buffer
}

func (r *clientHelloRecorder) Read(b []byte) (int, error) {
	n, err := r.Conn.Read(b)
	r.read.Write(b[:n])
	return n, err
}

func (r *clientHelloRecorder) Write(b []byte) (int, error) { return len(b), nil }

func (r *clientHelloRecorder) Close() error { return nil }

// readClientHelloSNI reads the client's ClientHello off conn within timeout
// and returns its SNI and every byte read, for replay. ok is false when no
// ClientHello could be read or parsed in time.
func readClientHelloSNI(conn net.Conn, timeout time.Duration) (sni string, consumed []byte, ok bool) {
	rec := &clientHelloRecorder{Conn: conn}
	cfg := &tls.Config{GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		sni, ok = hello.ServerName, true
		return nil, errClientHelloRead
	}}
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	_ = tls.Server(rec, cfg).Handshake()
	_ = conn.SetReadDeadline(time.Time{})
	return sni, rec.read.Bytes(), ok
}

// tunnelByInnerSNI handles a CONNECT that innerSNIPeekApplies to: it opens
// the tunnel as tunnelDirect does, reads the ClientHello before relaying any
// of it, and then tunnels, intercepts or refuses as innerSNIRoute decides.
func (p *GitHubProxy) tunnelByInnerSNI(conn net.Conn, r *http.Request, agentName string) {
	upstream, ok := p.openTunnelUpstream(conn, r)
	if !ok {
		return
	}
	defer func() { _ = upstream.Close() }()
	if _, err := conn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n")); err != nil {
		return
	}

	target, _, _ := net.SplitHostPort(r.Host)
	sni, consumed, read := readClientHelloSNI(conn, innerClientHelloTimeout)
	verdict, reason := innerSNIRefuse, "no TLS ClientHello arrived within the deadline, or it could not be parsed"
	if read {
		verdict, reason = p.innerSNIRoute(target, sni, agentName)
	}
	switch verdict {
	case innerSNITunnel:
		if _, err := upstream.Write(consumed); err != nil {
			return
		}
		relayTunnel(conn, upstream)
	case innerSNIIntercept:
		_ = upstream.Close()
		host := canonicalHost(sni)
		p.interceptConnect(conn, &prefixConn{Conn: conn, prefix: consumed}, net.JoinHostPort(host, tlsPort), host, agentName)
	default:
		// The CONNECT 200 is already sent, so the refusal is the closed
		// connection; the log says why.
		p.logger.Warn("proxy: CONNECT tunnel refused after reading its ClientHello", "agent", agentName, "target", r.Host, "sni", sni, "reason", reason)
		p.countViolation(agentName)
	}
}

// transparentSNIRefusal returns why a transparent ClientHello naming host
// must be refused, or "". An IP-literal SNI is forbidden by RFC 6066, and the
// proxy would otherwise dial that address and tunnel it unread.
func (p *GitHubProxy) transparentSNIRefusal(host, agentName string) string {
	if p.laneGitHubTunnel || !guardedCaller(agentName) || !isIPLiteral(host) {
		return ""
	}
	return "the ClientHello names an IP address, which TLS does not allow"
}

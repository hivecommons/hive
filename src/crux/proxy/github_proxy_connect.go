package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hivecommons/hive/crux/internal/netutil"
)

// hostNeedsMITM decides whether a GitHub-family host must be TLS-intercepted
// rather than opaquely tunneled.
//
// Without injection this is exactly the historical NeedsMITM: only
// api.github.com, where request-level ACMM inspection happens; github.com and
// registered GHE hosts are tunneled without decryption (their traffic — git
// smart HTTP, OAuth device flow — is gated elsewhere).
//
// With injection (#1861) an opaque tunnel is a hole, not an optimization: the
// agent's git credential helper now serves the inert placeholder, so a
// git-over-HTTPS push through an un-MITM'd tunnel would reach GitHub carrying
// the placeholder and 401. Every GitHub-family host must therefore be
// intercepted so rewriteGitHubAuth can replace the placeholder with the real
// scoped token — which also means an agent-supplied credential can never
// sneak to ANY GitHub host through a tunnel the proxy declined to open.
func (p *GitHubProxy) hostNeedsMITM(host string) bool {
	if NeedsMITM(host) {
		return true
	}
	return p.injectGHAuth && IsGitHubHost(host)
}

// hostNeedsMITMFor is hostNeedsMITM for a known caller. A lane under
// write_surface.enforce has every GitHub-family host intercepted, not only
// api.github.com, because git push travels over github.com's smart HTTP and
// an opaque tunnel could not refuse it. Other lanes are unaffected.
func (p *GitHubProxy) hostNeedsMITMFor(host, agentName string) bool {
	if p.hostNeedsMITM(host) {
		return true
	}
	return IsGitHubHost(host) && p.laneWriteSurfaceEnforced(agentName)
}

// Start begins listening. Blocks until the listener is closed.
// Handles both explicit HTTP CONNECT proxy requests and transparent
// iptables-redirected TLS connections (detected by TLS ClientHello).
func (p *GitHubProxy) Start() error {
	return p.StartContext(context.Background())
}

// StartContext is Start with a lifetime: cancelling ctx closes the listener
// and stops the background GHE validation retries.
func (p *GitHubProxy) StartContext(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	p.checkGHEHosts()
	ln, err := net.Listen("tcp", p.listenAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", p.listenAddr, err)
	}
	defer func() { _ = ln.Close() }()
	p.watchGHETrust(ctx)
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	p.logger.Info("proxy listening", "addr", p.listenAddr)

	for {
		conn, err := ln.Accept()
		if err != nil {
			return fmt.Errorf("accept: %w", err)
		}
		go p.handleConn(conn)
	}
}

// handleConn peeks at the first byte to distinguish HTTP CONNECT requests
// (explicit proxy) from raw TLS ClientHello (iptables-redirected traffic).
func (p *GitHubProxy) handleConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()

	peeked := make([]byte, 1)
	_ = conn.SetReadDeadline(time.Now().Add(transparentProxyTimeout))
	n, err := conn.Read(peeked)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil || n == 0 {
		return
	}

	// TLS ClientHello starts with byte 0x16 (ContentType handshake).
	// HTTP methods start with ASCII letters (C for CONNECT, G for GET, etc.).
	const tlsHandshakeContentType = 0x16
	if peeked[0] == tlsHandshakeContentType {
		p.handleTransparentTLS(conn, peeked)
		return
	}

	// Parse the HTTP request directly instead of using http.Server.Serve,
	// which closes the connection on shutdown — racing with hijacked CONNECT
	// handlers.
	prefixed := &prefixConn{Conn: conn, prefix: peeked[:n]}
	_ = conn.SetReadDeadline(time.Now().Add(httpReadTimeout))
	req, err := http.ReadRequest(bufio.NewReader(prefixed))
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		return
	}

	if req.Method == http.MethodConnect {
		p.handleConnectDirect(conn, req)
	} else {
		p.forwardPlainDirect(conn, req)
	}
}

const (
	transparentProxyTimeout = 5 * time.Second
	httpReadTimeout         = 30 * time.Second
	httpWriteTimeout        = 60 * time.Second
	// upstreamDialTimeout bounds the proxy's OWN upstream dial + TLS handshake
	// to the real GitHub host. Before this, a stalled upstream (DNS, TCP, or
	// TLS) blocked forever — the agent's curl sat in poll() waiting for the
	// MITM response that never came, permanently wedging the request and
	// freezing the agent's session (the multi-hour "egress hang").
	// tls.DialWithDialer's dialer Timeout covers connect + handshake; the
	// deadline is lifted once established so long-lived relays (git smart
	// HTTP) are unaffected.
	upstreamDialTimeout = 15 * time.Second

	// clientTLSHandshakeTimeout bounds the proxy's TLS handshake with the
	// inbound client. It intentionally matches upstreamDialTimeout: both are
	// short setup phases, unlike long-lived request/response relays.
	clientTLSHandshakeTimeout = upstreamDialTimeout
)

// handleTransparentTLS handles iptables-redirected connections. The agent
// tried to connect to github.com:443 but iptables sent it here instead.
// We extract the SNI hostname from the TLS ClientHello, then MITM the connection.
func (p *GitHubProxy) handleTransparentTLS(conn net.Conn, peeked []byte) {
	// Read the whole ClientHello TLS record before extracting SNI and replaying
	// it. TCP guarantees nothing about record boundaries: a single Read can
	// return only PART of the ClientHello. A partial read makes extractSNI miss
	// the SNI (so the wrong host is chosen and the wrong cert is forged) and
	// mis-frames the record stream handed to tls.Server — the agent-side
	// handshake then fails deterministically (bad certificate / bad record MAC),
	// which is exactly why every Copilot agent could not authenticate. Loop until
	// the full record (per the record-layer length) is buffered.
	_ = conn.SetReadDeadline(time.Now().Add(transparentProxyTimeout))
	fullBuf, err := readClientHelloRecord(conn, peeked)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		return
	}

	host := extractSNI(fullBuf)
	if host == "" {
		host = "github.com"
	}

	agentName := p.attributeTransparentConn(conn)

	// Copilot completion host under iptables redirection: MITM to read live
	// token usage (same guard as the explicit-CONNECT path). The peeked
	// ClientHello is replayed via prefixConn so the TLS handshake sees the full
	// record.
	if IsCopilotAPIHost(host) && p.tokenSink != nil && agentName != "" {
		p.sniffCopilotOnTLS(&prefixConn{Conn: conn, prefix: fullBuf}, host, agentName)
		return
	}

	guardName := p.guardIdentity(conn, agentName)
	if reason := p.gheRefusal(host, guardName); reason != "" {
		p.logger.Debug("proxy: transparent TLS to unvalidated GHE host refused", "agent", agentName, "host", host)
		return
	}
	if reason := p.transparentSNIRefusal(host, guardName); reason != "" {
		// Loopback is a client that ignored NO_PROXY, as in refuseTunnel:
		// refused without counting a violation.
		if netutil.IsLoopbackHost(host) {
			p.logger.Debug("proxy: transparent TLS to loopback refused", "agent", agentName, "sni", host, "reason", reason)
			return
		}
		p.logger.Warn("proxy: transparent TLS refused", "agent", agentName, "sni", host, "reason", reason)
		p.countViolation(agentName)
		return
	}

	if !NeedsInspection(host) && !p.hostNeedsMITMFor(host, agentName) && !p.lanePushGuardOnly(host, guardName) {
		// Host we neither inspect nor (under #1861 injection) intercept:
		// tunnel directly. SO_MARK the socket
		// so the forced-egress redirect exempts this proxy-originated dial.
		dialStart := time.Now()
		upstream, err := p.dialTunnelUpstream(host)
		if err != nil {
			var denied *plainForwardDenied
			var policyDenied *egressPolicyDenied
			switch {
			case errors.As(err, &denied) && denied.reason != plainForwardReasonLoopback:
				p.logger.Warn("proxy: transparent tunnel refused — destination is not globally routable",
					"agent", agentName, "host", host, "target", denied.target, "class", denied.reason)
				p.countViolation(agentName)
			case errors.As(err, &policyDenied):
				// No HTTP exchange exists to answer on: the refusal is the
				// closed connection, and the log and audit row say why.
				p.logPolicyRefusal("proxy: transparent tunnel refused by the operator egress policy", agentName, policyDenied)
				p.recordPolicyRefusal(TunnelEgressKindTransparentTLS, agentName, host, 443, policyDenied, dialStart)
			}
			return
		}
		defer func() { _ = upstream.Close() }()
		if _, err := upstream.Write(fullBuf); err != nil {
			return
		}
		relayTunnel(conn, upstream)
		return
	}

	mode := readAgentMode(agentName)
	caps := readAgentCaps(agentName)

	// MITM: forge a cert, TLS-wrap the client, connect to real upstream.
	tlsCert, err := p.forgeCert(host)
	if err != nil {
		p.logger.Error("transparent proxy forge cert failed", "host", host, "error", err)
		return
	}

	tlsConfig := &tls.Config{Certificates: []tls.Certificate{tlsCert}}
	prefixed := &prefixConn{Conn: conn, prefix: fullBuf}
	tlsClientConn := tls.Server(prefixed, tlsConfig)
	// Bound the client TLS handshake: a client that connects and then stops
	// sending handshake bytes would otherwise wedge this connection forever
	// (empty queues on both sides — the observed egress-hang signature).
	_ = conn.SetDeadline(time.Now().Add(clientTLSHandshakeTimeout))
	handshakeErr := tlsClientConn.Handshake()
	_ = conn.SetDeadline(time.Time{})
	if handshakeErr != nil {
		if isClientHangup(handshakeErr) {
			p.logger.Debug("proxy client hung up before TLS handshake", "error", handshakeErr)
		} else {
			p.logger.Warn("transparent proxy TLS handshake failed", "agent", agentName, "host", host,
				"tls_failure", classifyClientTLSError(handshakeErr), "error", handshakeErr)
		}
		return
	}
	defer func() { _ = tlsClientConn.Close() }()

	dialTLS := p.dialUpstreamTLS
	if p.interceptDial != nil {
		dialTLS = p.interceptDial
	}
	upstreamConn, err := dialTLS(host+":443", host, upstreamDialTimeout)
	if err != nil {
		p.logger.Error("transparent proxy upstream dial failed", "host", host, "error_class", classifyDialError(err), "error", err)
		return
	}
	defer func() { _ = upstreamConn.Close() }()

	if p.lanePushGuardOnly(host, guardName) {
		p.relayLanePushGuarded(tlsClientConn, upstreamConn, host, agentName)
		return
	}
	p.proxyHTTPHostFor(tlsClientConn, upstreamConn, host, agentName, guardName, mode, caps)
}

// attributeTransparentConn names the agent behind an iptables-redirected
// connection (#7793). Under transparent redirection there is no
// Proxy-Authorization header and no CONNECT request, so the ONLY identity
// evidence is the kernel socket table: the peer's ephemeral port is looked up
// in /proc/net/tcp{,6} for the owning UID, and the UID in the agent map.
//
// It returns "" — "unidentified", which the mode gate downgrades to ADVISORY —
// when there is no UID map, when the peer address carries no port (a net.Pipe
// or unix socket), when the port is not in the socket table, or when the UID
// belongs to no agent. The one deliberate exception is the hive's own control
// plane: a UID the map reports as internal (root or the proxy user, and never
// an allocated agent UID) is named internalCallerName so a hive-originated
// write is attributed rather than mistaken for a UID-attribution failure.
func (p *GitHubProxy) attributeTransparentConn(conn net.Conn) string {
	if p.loadedUIDMap() == nil {
		return ""
	}
	_, portStr, splitErr := net.SplitHostPort(conn.RemoteAddr().String())
	if splitErr != nil {
		return ""
	}
	port := 0
	const maxPort = 65535
	for _, c := range portStr {
		port = port*10 + int(c-'0')
		if port > maxPort {
			port = 0
			break
		}
	}
	uid, lookupErr := LookupUIDByLocalPort(port)
	if lookupErr != nil {
		return ""
	}
	if name := p.lookupAgentByUID(uid); name != "" {
		return name
	}
	// The hive's own control plane is not an agent, so the lookup above
	// returns "". Under v4's forced-proxy egress that made every
	// hive-originated write — notably the App installation token mint — look
	// like an unattributable agent, which the mode gate blocks. Name it
	// explicitly so it is attributed rather than mistaken for a
	// UID-attribution failure.
	if p.loadedUIDMap().IsInternalUID(uid) {
		return internalCallerName
	}
	return ""
}

// dialTunnelUpstream opens the raw TCP leg of a non-inspected transparent
// tunnel. The socket is SO_MARKed so the forced-egress redirect exempts this
// proxy-originated dial, and the destination is guarded like every other
// uninspected egress leg (see plain_forward_guard.go): the host here comes
// from the client's SNI, which names whatever the client chose. tunnelDial,
// when set, overrides it (tests).
func (p *GitHubProxy) dialTunnelUpstream(host string) (net.Conn, error) {
	if p.tunnelDial != nil {
		return p.tunnelDial(host)
	}
	// JoinHostPort, not "host+\":443\"": a bare IPv6 SNI literal would otherwise
	// produce an unparseable dial address that fails inside net.Dial before the
	// destination guard's Control hook runs, so the client gets an opaque dial
	// error instead of the plainForwardDenied refusal the guard owes it.
	return p.dialUpstreamRaw(net.JoinHostPort(host, "443"), transparentProxyTimeout)
}

// handleConnectDirect handles CONNECT requests on a raw connection (no http.Server).
func (p *GitHubProxy) handleConnectDirect(conn net.Conn, r *http.Request) {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}

	// Identify from the connection, NOT from r.RemoteAddr: this request came
	// from http.ReadRequest, which leaves RemoteAddr empty.
	agentName := p.identifyAgentFromConn(conn, r)

	// Anthropic hosts with an inference route: reroute to self-hosted backend.
	if IsAnthropicHost(host) {
		if route := p.inference.Get(agentName); route != nil {
			p.handleAnthropicReroute(conn, r, host, agentName, route)
			return
		}
	}

	// Copilot completion host: MITM to read live token usage. Only when a token
	// sink is active and the agent is identified — otherwise fall through to an
	// opaque tunnel so Copilot traffic is never broken by usage capture.
	if IsCopilotAPIHost(host) && p.tokenSink != nil && agentName != "" {
		p.handleCopilotSniff(conn, host, agentName)
		return
	}

	// Hosts we do not inspect: tunnel without interception. github.com is in
	// this set — its OAuth device flow and git smart HTTP are handled by CLI
	// --deny-tool flags. api.github.com and api.linear.app are not: both need
	// request-level inspection for ACMM enforcement. Under #1861 injection,
	// however, every GitHub-family host is intercepted (see hostNeedsMITM),
	// because the agent's credential helper now serves an inert placeholder
	// that only the proxy can replace with the real scoped token. Without
	// injection, github.com traffic from any caller but the hive itself is
	// still terminated so its pushes can be checked (#20637, #20837,
	// lanePushGuardOnly).
	guardName := p.guardIdentity(conn, agentName)
	if reason := p.gheRefusal(host, guardName); reason != "" {
		p.logger.Debug("proxy: CONNECT to unvalidated GHE host refused", "agent", agentName, "host", host)
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 403 Forbidden\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s\n", reason)
		return
	}
	if !NeedsInspection(host) && !p.hostNeedsMITMFor(host, agentName) && !p.lanePushGuardOnly(host, guardName) {
		if p.innerSNIPeekApplies(r.Host, guardName) {
			// IP literal or unregistered alias: read the inner ClientHello
			// before anything reaches the far end (#20837).
			p.tunnelByInnerSNI(conn, r, agentName)
			return
		}
		p.tunnelDirect(conn, r)
		return
	}

	// Tell client the tunnel is established.
	if _, err := fmt.Fprintf(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		p.logger.Error("proxy CONNECT response write failed", "error", err)
		return
	}
	p.interceptConnect(conn, conn, r.Host, host, agentName, guardName)
}

// proxyHTTP reads HTTP requests from the client, checks them against
// mode rules, and either forwards or blocks them.
func isTimeoutError(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// logUpstreamEvent logs an upstream timeout event at the given level.
func (p *GitHubProxy) logUpstreamEvent(level slog.Level, msg string, err error, attrs ...any) {
	if !isTimeoutError(err) {
		return
	}
	attrs = append(attrs, "error", err)
	p.logger.Log(context.Background(), level, msg, attrs...)
}

// timeoutWarnWindow bounds how often the same timeout message logs at WARN.
const timeoutWarnWindow = 5 * time.Minute

// timeoutWarnMaxKeys bounds the throttle map. Every current key is a fixed
// string; the cap is a backstop so a future caller-derived key cannot grow
// the map without limit.
const timeoutWarnMaxKeys = 256

// logTimeout warns on the first occurrence of a timeout message per window;
// repeats within the window drop to Debug. Transient upstream timeouts are
// expected and must not flood WARN consumers such as the fleet self-reporter.
func (p *GitHubProxy) logTimeout(msg string, err error, attrs ...any) {
	// Non-timeout errors (EOF, reset) log nothing, so they must not consume
	// the WARN window ahead of the next real timeout.
	if !isTimeoutError(err) {
		return
	}
	level := slog.LevelDebug
	if p.allowTimeoutWarn(msg) {
		level = slog.LevelWarn
	}
	p.logUpstreamEvent(level, msg, err, attrs...)
}

// allowTimeoutWarn reports whether key may log at WARN now, and if so starts
// its timeoutWarnWindow. Inserting a new key first drops entries whose window
// has elapsed; if fresh entries still fill the map, the oldest is evicted, so
// the map stays bounded even if a future caller derives keys from request
// input (every current key is a fixed string; see timeoutWarnMaxKeys).
func (p *GitHubProxy) allowTimeoutWarn(key string) bool {
	now := time.Now()
	p.timeoutWarnMu.Lock()
	defer p.timeoutWarnMu.Unlock()
	if last, ok := p.timeoutWarnAt[key]; ok && now.Sub(last) < timeoutWarnWindow {
		return false
	}
	if p.timeoutWarnAt == nil {
		p.timeoutWarnAt = make(map[string]time.Time)
	}
	if _, known := p.timeoutWarnAt[key]; !known {
		for k, last := range p.timeoutWarnAt {
			if now.Sub(last) >= timeoutWarnWindow {
				delete(p.timeoutWarnAt, k)
			}
		}
		if len(p.timeoutWarnAt) >= timeoutWarnMaxKeys {
			var oldestKey string
			var oldest time.Time
			first := true
			for k, last := range p.timeoutWarnAt {
				if first || last.Before(oldest) {
					oldestKey, oldest, first = k, last, false
				}
			}
			delete(p.timeoutWarnAt, oldestKey)
		}
	}
	p.timeoutWarnAt[key] = now
	return true
}

// isClientHangup reports a client that went away (EOF, reset, broken pipe) or
// stalled past the deadline: routine on restarts and liveness probes, not a
// hive defect.
func isClientHangup(err error) bool {
	return isTimeoutError(err) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) || errors.Is(err, net.ErrClosed)
}

// logClientRead logs a client-side request read failure at Debug: an idle or
// departed client is expected, unlike an upstream stall.
func (p *GitHubProxy) logClientRead(msg string, err error, attrs ...any) {
	p.logUpstreamEvent(slog.LevelDebug, msg, err, attrs...)
}

// tunnelDirect creates a raw TCP tunnel for non-GitHub CONNECT requests.
func (p *GitHubProxy) tunnelDirect(conn net.Conn, r *http.Request) {
	start := time.Now()
	upstream, ok := p.openTunnelUpstream(conn, r)
	if !ok {
		return
	}
	defer func() { _ = upstream.Close() }()

	agentName := p.identifyAgentFromConn(conn, r)
	// Count as the bytes pass: the wrapper only observes Read/Write, so the
	// relay's streaming, deadlines and half-close behaviour are unchanged.
	counted := &countingConn{Conn: conn}
	_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 Connection established\r\n\r\n")

	relayTunnel(counted, upstream)
	p.recordConnectEgress(agentName, r.Host, upstream.RemoteAddr().String(),
		counted.up.Load(), counted.down.Load(), start, TunnelEgressOutcomeAllowed)
}

// openTunnelUpstream dials the raw leg of a CONNECT tunnel to r.Host, or
// answers the client with the refusal or failure and reports false.
func (p *GitHubProxy) openTunnelUpstream(conn net.Conn, r *http.Request) (net.Conn, bool) {
	const tunnelDialTimeout = 10 * time.Second
	start := time.Now()
	// SO_MARK the socket so the forced-egress redirect exempts this
	// proxy-originated tunnel dial (CONNECT targets include :443). The dialer
	// is destination-guarded like the plain forward path: a CONNECT names an
	// arbitrary host:port, and without the guard it was a raw TCP tunnel from
	// the proxy's uid to the cloud metadata service or the cluster estate.
	dial := func(hostport string) (net.Conn, error) { return p.dialUpstreamRaw(hostport, tunnelDialTimeout) }
	if p.connectTunnelDial != nil {
		dial = p.connectTunnelDial
	}
	upstream, err := dial(r.Host)
	if err != nil {
		var denied *plainForwardDenied
		if errors.As(err, &denied) {
			agentName := p.identifyAgentFromConn(conn, r)
			// The refusal is the guard's decision; record it as the only
			// trace of the destination the agent asked for.
			p.recordConnectEgress(agentName, r.Host, denied.target, 0, 0, start, TunnelEgressOutcomeRefused)
			p.refuseTunnel(conn, r, agentName, denied)
			return nil, false
		}
		var policyDenied *egressPolicyDenied
		if errors.As(err, &policyDenied) {
			agentName := p.identifyAgentFromConn(conn, r)
			p.logPolicyRefusal("proxy: CONNECT refused by the operator egress policy", agentName, policyDenied)
			p.recordPolicyRefusal(TunnelEgressKindConnect, agentName, r.Host, 0, policyDenied, start)
			_, _ = fmt.Fprintf(conn, "HTTP/1.1 403 Forbidden\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n"+
				"the hive proxy refused this tunnel: %s\n", policyDenied)
			return nil, false
		}
		p.logConnectDialFailed(r.Host, err)
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 502 Bad Gateway\r\n\r\nconnection failed\n")
		return nil, false
	}
	return upstream, true
}

// connectDialTimeoutWarnKey is the single throttle key shared by every CONNECT
// dial timeout. Keying by host let a spoke whose outbound path was down emit
// one WARN per host per window, so an agent CLI that dials several hosts
// reached the self-report threshold anyway (#26274).
const connectDialTimeoutWarnKey = "proxy: CONNECT dial failed (timeout)"

// logConnectDialFailed logs a failed CONNECT dial. A name that does not
// resolve is operator configuration (a placeholder or unreachable host), not a
// proxy defect, so it logs at Debug rather than tripping WARN consumers such as
// the fleet self-reporter on every attempt. Dial timeouts are throttled the
// same way: one WARN per timeoutWarnWindow across every CONNECT host, the rest
// at Debug. A timeout says the spoke's network path is down, not that the proxy
// is broken, and a burst against one unreachable upstream (#22772) or against
// the several hosts one agent CLI dials (#26274: chatgpt.com and its siblings)
// must not trip the self-reporter on its own.
func (p *GitHubProxy) logConnectDialFailed(host string, err error) {
	class := classifyDialError(err)
	level := slog.LevelWarn
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		level = slog.LevelDebug
	} else if class == dialErrTimeout && !p.allowTimeoutWarn(connectDialTimeoutWarnKey) {
		// A burst of dial timeouts is an unreachable network path, not a
		// proxy defect: one WARN per window for all hosts, the rest at Debug
		// (#22772, #26274).
		level = slog.LevelDebug
	}
	p.logger.Log(context.Background(), level, "proxy: CONNECT dial failed", "host", host, "error_class", class, "error", err)
}

// refuseTunnel answers a CONNECT whose destination the guard barred, with the
// same loopback-vs-estate split as refusePlainForward: loopback is a client
// that ignored NO_PROXY and is logged at Debug without a violation; every
// other class is counted against the caller.
func (p *GitHubProxy) refuseTunnel(conn net.Conn, r *http.Request, agentName string, denied *plainForwardDenied) {
	if denied.reason == plainForwardReasonLoopback {
		p.logger.Debug("proxy: CONNECT to loopback refused (clients must bypass the proxy for loopback; NO_PROXY)",
			"agent", agentName, "host", r.Host, "target", denied.target)
	} else {
		p.logger.Warn("proxy: CONNECT refused — destination is not globally routable",
			"agent", agentName, "host", r.Host, "target", denied.target, "class", denied.reason)
		p.countViolation(agentName)
	}
	_, _ = fmt.Fprintf(conn, "HTTP/1.1 403 Forbidden\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n"+
		"the hive proxy does not tunnel to %s addresses (%s); set %s=true to allow it\n",
		denied.reason, denied.target, plainForwardAllowPrivateEnv)
}

// forwardPlainDirect handles non-CONNECT (plain HTTP) requests on a raw
// connection.
//
// Two policies apply here that the CONNECT path has always applied and this
// one did not: the caller is identified from the connection, and the
// destination must be globally routable (see plain_forward_guard.go). Before
// that, any process that could reach the proxy port could have it open a
// connection, from the proxy's own uid, to any address it named — including
// the hive's loopback services, the cloud metadata endpoint and the
// cluster-internal estate — and nothing in the log said who asked.
func (p *GitHubProxy) forwardPlainDirect(conn net.Conn, r *http.Request) {
	start := time.Now()
	// Identify from the connection, NOT from r.RemoteAddr: this request came
	// from http.ReadRequest, which leaves RemoteAddr empty (see
	// identifyAgentFromConn). "" means the caller could not be attributed,
	// which is logged as such rather than guessed at.
	agentName := p.identifyAgentFromConn(conn, r)

	// Origin-form requests (for example a health probe sent to the proxy
	// listener) do not name a proxy destination. Do not infer one from Host:
	// this listener is a forward proxy, not an origin server.
	if !r.URL.IsAbs() || r.URL.Host == "" {
		_, _ = fmt.Fprint(conn, "HTTP/1.1 400 Bad Request\r\nConnection: close\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nproxy requests must use an absolute URL\n")
		return
	}

	stripRelayRequestHeaders(r)

	// Egress audit (#21080): count body bytes as they stream and learn the
	// address the transport actually reached. Both wrappers only observe, so
	// redirects, streaming and cancellation behave exactly as before.
	var bytesUp atomic.Int64
	if r.Body != nil && r.Body != http.NoBody {
		r.Body = &countingReadCloser{rc: r.Body, ctr: &bytesUp}
	}
	var resolved string
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		if info.Conn != nil {
			resolved = remoteIP(info.Conn.RemoteAddr())
		}
	}}
	req := r.WithContext(httptrace.WithClientTrace(r.Context(), trace))

	resp, err := p.plainForwardTransport().RoundTrip(req)
	if err != nil {
		var denied *plainForwardDenied
		if errors.As(err, &denied) {
			p.recordPlainEgress(agentName, r.URL.Host, denied.target, 0, 0, start, TunnelEgressOutcomeRefused)
			p.refusePlainForward(conn, r, agentName, denied)
			return
		}
		var policyDenied *egressPolicyDenied
		if errors.As(err, &policyDenied) {
			p.logPolicyRefusal("proxy: plain HTTP forward refused by the operator egress policy", agentName, policyDenied)
			p.recordPolicyRefusal(TunnelEgressKindPlainHTTP, agentName, r.URL.Host, 80, policyDenied, start)
			_, _ = fmt.Fprintf(conn, "HTTP/1.1 403 Forbidden\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n"+
				"the hive proxy refused this plain HTTP forward: %s\n", policyDenied)
			return
		}
		p.logPlainForwardFailed(agentName, r.URL, err)
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 502 Bad Gateway\r\n\r\nupstream request failed\n")
		return
	}
	defer func() { _ = resp.Body.Close() }()
	var bytesDown atomic.Int64
	resp.Body = &countingReadCloser{rc: resp.Body, ctr: &bytesDown}
	stripRelayResponseHeaders(resp)
	_ = resp.Write(conn)
	p.recordPlainEgress(agentName, r.URL.Host, resolved, bytesUp.Load(), bytesDown.Load(), start, TunnelEgressOutcomeAllowed)
}

// logPlainForwardFailed logs a failed plain HTTP forward. A loopback target
// is a client that ignored NO_PROXY, and a name that does not resolve
// (NXDOMAIN) is the agent probing a service absent from this environment, for
// example an in-cluster health URL on a cluster that does not run it. Neither
// is a proxy defect, so both log at Debug rather than tripping WARN consumers
// such as the fleet self-reporter on every attempt, matching
// logConnectDialFailed.
func (p *GitHubProxy) logPlainForwardFailed(agentName string, u *url.URL, err error) {
	if netutil.IsLoopbackHost(u.Host) {
		p.logger.Debug("proxy: plain HTTP forward to loopback failed", "agent", agentName, "url", u.String(), "error", err, "hint", "client should bypass the proxy for loopback; NO_PROXY")
		return
	}
	level := slog.LevelWarn
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		level = slog.LevelDebug
	}
	p.logger.Log(context.Background(), level, "proxy: plain HTTP forward failed", "agent", agentName, "url", u.String(), "error_class", classifyDialError(err), "error", err)
}

// refusePlainForward answers a destination the guard barred.
//
// Loopback is treated as the misconfiguration it almost always is rather than
// as an attack: agents are handed NO_PROXY=127.0.0.1,localhost,::1 (#14076),
// so a loopback request arriving here means a client ignored it. It is logged
// at Debug with the same hint as the failure path and does NOT count as a
// violation. Every other class — link-local (cloud metadata), private, CGNAT,
// multicast — is an attempt to reach the estate behind the proxy and is
// counted against the caller.
func (p *GitHubProxy) refusePlainForward(conn net.Conn, r *http.Request, agentName string, denied *plainForwardDenied) {
	if denied.reason == plainForwardReasonLoopback {
		p.logger.Debug("proxy: plain HTTP forward to loopback refused (clients must bypass the proxy for loopback; NO_PROXY)",
			"agent", agentName, "url", r.URL.String(), "target", denied.target)
	} else {
		p.logger.Warn("proxy: plain HTTP forward refused — destination is not globally routable",
			"agent", agentName, "method", r.Method, "url", r.URL.String(), "target", denied.target, "class", denied.reason)
		p.countViolation(agentName)
	}
	_, _ = fmt.Fprintf(conn, "HTTP/1.1 403 Forbidden\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n"+
		"the hive proxy does not forward plain HTTP to %s addresses (%s); set %s=true to allow it\n",
		denied.reason, denied.target, plainForwardAllowPrivateEnv)
}

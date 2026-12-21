package proxy

import (
	"crypto/tls"
	"net"
	"time"
)

// interceptConnect terminates the client's TLS for host (the CONNECT 200 has
// already been sent) and relays it to hostport. clientStream is what the TLS
// server reads: conn itself, or conn behind a ClientHello already read off it.
// guardName is the caller's guardIdentity, which the person's-PR push guard
// decides on; every other gate uses agentName.
func (p *GitHubProxy) interceptConnect(conn, clientStream net.Conn, hostport, host, agentName, guardName string) {
	// Generate a cert for the target host signed by our CA.
	tlsCert, err := p.forgeCert(host)
	if err != nil {
		p.logger.Error("proxy forge cert failed", "host", host, "error", err)
		return
	}

	// TLS handshake with client (presenting our forged cert).
	tlsClientConn := tls.Server(clientStream, &tls.Config{
		Certificates: []tls.Certificate{tlsCert},
	})
	// Bound the client TLS handshake (see handleTransparentTLS): a client that
	// stops mid-handshake must not wedge this connection forever.
	_ = conn.SetDeadline(time.Now().Add(clientTLSHandshakeTimeout))
	handshakeErr := tlsClientConn.Handshake()
	_ = conn.SetDeadline(time.Time{})
	if handshakeErr != nil {
		if isClientHangup(handshakeErr) {
			p.logger.Debug("proxy client hung up before TLS handshake", "error", handshakeErr)
		} else {
			p.logger.Warn("proxy client TLS handshake failed", "agent", agentName, "host", host,
				"tls_failure", classifyClientTLSError(handshakeErr), "error", handshakeErr)
		}
		return
	}
	defer func() { _ = tlsClientConn.Close() }()

	// Connect to the real GitHub server. SO_MARK the socket so the forced-egress
	// redirect exempts this proxy-originated dial (see proxyEgressMark).
	// A dialer Timeout bounds both the TCP connect and the TLS handshake:
	// without it a stalled upstream wedges this CONNECT forever (the agent's
	// curl sits in poll() waiting for "200 Connection established" that never
	// comes). The deadline is lifted once established so the relay is not
	// time-boxed.
	dialTLS := p.dialUpstreamTLS
	if p.interceptDial != nil {
		dialTLS = p.interceptDial
	}
	upstreamConn, err := dialTLS(hostport, host, upstreamDialTimeout)
	if err != nil {
		p.logger.Error("proxy upstream dial failed", "host", hostport, "error_class", classifyDialError(err), "error", err)
		return
	}
	defer func() { _ = upstreamConn.Close() }()

	if p.lanePushGuardOnly(host, guardName) {
		p.relayLanePushGuarded(tlsClientConn, upstreamConn, host, agentName)
		return
	}
	// Proxy HTTP requests, inspecting each one.
	p.proxyHTTPHostFor(tlsClientConn, upstreamConn, host, agentName, guardName, readAgentMode(agentName), readAgentCaps(agentName))
}

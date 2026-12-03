package proxy

import (
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// AuditActionProxyTunnelEgress is the audit action recorded for one egress
// connection the proxy opened without inspecting its payload: a CONNECT it
// tunnelled, or a plain-HTTP request it forwarded (hivecommons/hive#21080).
//
// OBSERVATION ONLY. Nothing in this file can refuse, delay or otherwise change
// a connection. The record is emitted AFTER the connection has finished (or
// after a destination refusal the guard already made on its own), from a
// goroutine, and a failing sink is logged locally and otherwise ignored. When
// no sink is installed the audit is a nil check. There is no configuration to
// turn it on: production installs the sink unconditionally at boot.
const AuditActionProxyTunnelEgress = "proxy_tunnel_egress"

// Egress paths and outcomes recorded in TunnelEgressRecord.Kind/Outcome.
const (
	TunnelEgressKindConnect   = "connect"
	TunnelEgressKindPlainHTTP = "plain_http"
	// TunnelEgressKindTransparentTLS is a redirected :443 connection the
	// proxy would have passed through untouched. Only an operator egress
	// policy refusal (#21081) records this kind today.
	TunnelEgressKindTransparentTLS = "transparent_tls"

	TunnelEgressOutcomeAllowed = "allowed"
	TunnelEgressOutcomeRefused = "refused"
)

// TunnelEgressRecord is the metadata-only description of one uninspected
// egress connection. It deliberately carries no URL path or query string, no
// headers, no bodies and no credentials: only who, where, how much and when.
type TunnelEgressRecord struct {
	Agent      string
	Kind       string
	Host       string
	Port       int
	ResolvedIP string
	BytesUp    int64 // client -> upstream payload bytes
	BytesDown  int64 // upstream -> client payload bytes
	Start      time.Time
	End        time.Time
	Outcome    string
	// Policy names the operator egress list that refused the destination
	// (TunnelEgressPolicyDenylist or TunnelEgressPolicyNotAllowlisted,
	// #21081); empty otherwise, and then absent from Detail.
	Policy string
}

// Detail renders the record as the flat "k=v, k=v" string the audit log uses,
// in the same key order agentaudit.FormatAuditDetail produces: outcome first,
// then the remaining keys sorted. policy appears only on a row the operator
// egress policy refused, so a hive without one writes the same rows as before.
func (r TunnelEgressRecord) Detail() string {
	fields := make([]string, 0, 10)
	fields = append(fields,
		"outcome="+sanitizeAuditToken(r.Outcome),
		fmt.Sprintf("bytes_down=%d", r.BytesDown),
		fmt.Sprintf("bytes_up=%d", r.BytesUp),
		"end="+r.End.UTC().Format(time.RFC3339Nano),
		"host="+sanitizeAuditToken(r.Host),
		"kind="+sanitizeAuditToken(r.Kind),
	)
	if r.Policy != "" {
		fields = append(fields, "policy="+sanitizeAuditToken(r.Policy))
	}
	fields = append(fields,
		fmt.Sprintf("port=%d", r.Port),
		"resolved_ip="+sanitizeAuditToken(r.ResolvedIP),
		"start="+r.Start.UTC().Format(time.RFC3339Nano),
	)
	return strings.Join(fields, ", ")
}

// sanitizeAuditToken keeps a value from breaking the ", "-joined detail
// grammar. The detail string is documented as unescaped, so a host or agent
// name containing a comma or '=' would otherwise make the row ambiguous.
func sanitizeAuditToken(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '.', r == '-', r == '_', r == ':', r == '[', r == ']', r == '/':
			return r
		default:
			return '_'
		}
	}, s)
}

// TunnelEgressAuditFunc is the sink the process installs to persist one
// record. It returns an error so a caller (and a test) can observe a failed
// write; the proxy logs it and never propagates it to the connection.
type TunnelEgressAuditFunc func(TunnelEgressRecord) error

// SetTunnelEgressAuditFunc installs the observation-only egress audit sink.
// Passing nil removes it; production installs one at boot and never removes
// it. There is no opt-in flag: this audit is always on where a sink exists.
func (p *GitHubProxy) SetTunnelEgressAuditFunc(fn TunnelEgressAuditFunc) {
	p.tunnelAuditMu.Lock()
	p.tunnelEgressAudit = fn
	p.tunnelAuditMu.Unlock()
}

// auditTunnelEgress hands one finished connection's record to the sink. It is
// called after the connection's data has already been relayed, and the sink
// runs on its own goroutine so neither a slow nor a failing write can block,
// delay or fail the handler. A panic inside the sink is contained for the same
// reason.
func (p *GitHubProxy) auditTunnelEgress(rec TunnelEgressRecord) {
	p.tunnelAuditMu.RLock()
	sink := p.tunnelEgressAudit
	p.tunnelAuditMu.RUnlock()
	if sink == nil {
		return
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				p.logger.Error("proxy: tunnel egress audit sink panicked (connection unaffected)", "panic", r)
			}
		}()
		if err := sink(rec); err != nil {
			p.logger.Error("proxy: tunnel egress audit write failed (connection unaffected)", "error", err, "host", rec.Host, "agent", rec.Agent)
		}
	}()
}

// recordConnectEgress emits the row for one CONNECT tunnel: allowed once the
// relay has finished, or refused when the destination guard barred it. host is
// the CONNECT target as the agent named it; resolved is the address the dialer
// actually reached (or would have), which may differ when a name resolved.
func (p *GitHubProxy) recordConnectEgress(agent, hostport, resolved string, up, down int64, start time.Time, outcome string) {
	host, port := splitHostPortDefault(hostport, 0)
	p.auditTunnelEgress(TunnelEgressRecord{
		Agent:      agent,
		Kind:       TunnelEgressKindConnect,
		Host:       host,
		Port:       port,
		ResolvedIP: resolvedIP(resolved),
		BytesUp:    up,
		BytesDown:  down,
		Start:      start,
		End:        time.Now(),
		Outcome:    outcome,
	})
}

// recordPlainEgress emits the row for one plain-HTTP forward.
func (p *GitHubProxy) recordPlainEgress(agent, hostport, resolved string, up, down int64, start time.Time, outcome string) {
	host, port := splitHostPortDefault(hostport, 80)
	p.auditTunnelEgress(TunnelEgressRecord{
		Agent:      agent,
		Kind:       TunnelEgressKindPlainHTTP,
		Host:       host,
		Port:       port,
		ResolvedIP: resolvedIP(resolved),
		BytesUp:    up,
		BytesDown:  down,
		Start:      start,
		End:        time.Now(),
		Outcome:    outcome,
	})
}

// splitHostPortDefault splits "host:port", falling back to defaultPort when
// the port is absent and to the whole string when it does not parse at all.
func splitHostPortDefault(hostport string, defaultPort int) (string, int) {
	if host, portStr, err := net.SplitHostPort(hostport); err == nil {
		if port, err := strconv.Atoi(portStr); err == nil {
			return strings.Trim(host, "[]"), port
		}
		return strings.Trim(host, "[]"), defaultPort
	}
	return strings.Trim(hostport, "[]"), defaultPort
}

// resolvedIP reduces a dial address ("ip:port") or a net.Addr to its IP
// string, or "" when it carries none.
func resolvedIP(address string) string {
	if address == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(address); err == nil {
		return strings.Trim(host, "[]")
	}
	return strings.Trim(address, "[]")
}

// remoteIP returns the IP of a live connection's remote address.
func remoteIP(addr net.Addr) string {
	if addr == nil {
		return ""
	}
	return resolvedIP(addr.String())
}

// countingConn counts payload bytes in both directions as they pass through
// an opaque tunnel. It embeds net.Conn, so deadlines, Close and any other
// behaviour pass through unchanged; only Read and Write are wrapped.
type countingConn struct {
	net.Conn
	up   atomic.Int64
	down atomic.Int64
}

func (c *countingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.up.Add(int64(n))
	return n, err
}

func (c *countingConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.down.Add(int64(n))
	return n, err
}

// countingReadCloser counts the bytes read from a request or response body
// without buffering it, so streaming and cancellation are preserved.
type countingReadCloser struct {
	rc  io.ReadCloser
	ctr *atomic.Int64
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.rc.Read(p)
	c.ctr.Add(int64(n))
	return n, err
}

func (c *countingReadCloser) Close() error { return c.rc.Close() }

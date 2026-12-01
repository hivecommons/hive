package proxy

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// Lane push guard on hives without credential injection (#20637).
//
// The person's-PR rule (#19545) reads a lane's git push, which travels over
// github.com smart HTTP. Without HIVE_PROXY_INJECT_GH_AUTH, github.com was an
// opaque tunnel for lanes not under write_surface.enforce, so the rule never
// saw their pushes. Making injection mandatory, or widening any credential,
// is ruled out; this closes the gap without either.
//
// For a caller whose github.com traffic would otherwise be
// tunneled, the proxy terminates TLS and relays each request with
// relayLanePushGuarded. That relay is deliberately NOT the full gate chain in
// proxyHTTPHost: it forwards every request byte-for-byte as the old tunnel
// did (same credential, no header rewriting, no mode table, budget, canary or
// prose filter), with two differences:
//
//  1. A git-receive-pack POST is held to personPRPushRefusal first, and
//     refused when it would land on a person's PR branch. The PR lookup uses
//     the lane's own credential from the request (reviewLookupToken), so no
//     injected token is needed.
//  2. Every request is forwarded with Connection: close, only the response is
//     relayed back, and the connection ends after it, so a push can never
//     ride unread behind an earlier request on a kept-alive connection. Git
//     and HTTP clients open a new connection for the next request, and each
//     is read again.
//
// The hive's own control plane keeps the tunnel, and so do registered GHE
// hosts without a CA bundle that passed its boot check (lane_github_ghe.go,
// #20859). An unidentified caller goes through this
// relay too (#20837): the PR lookup uses the caller's own credential, so the
// rule needs no lane identity, and only the exempt-PR identity check
// (exemptPushIdentityRefusal) does, which then fails closed for that push
// alone. A lane reaching GitHub by IP literal or an unregistered alias is
// routed here by its ClientHello (lane_github_sni.go). The operator rollback
// HIVE_PROXY_LANE_GITHUB_TUNNEL=true restores the tunnel for all of it, with
// a boot warning.

// laneGitHubTunnelEnv is the operator rollback for #20637. Only the exact
// string "true" turns it on.
const laneGitHubTunnelEnv = "HIVE_PROXY_LANE_GITHUB_TUNNEL"

// laneGitHubTunnelOnValue is the only value that turns the rollback on.
const laneGitHubTunnelOnValue = "true"

// lanePushGuardIdle bounds how long the relayed request body or response may
// go without a byte (a rolling bound, re-armed on every read and write, never
// a cap on total time). It is longer than the API relays' stall bound because
// GitHub can be silent while it applies a large push, but still finite so a
// dead peer releases the handler and its sockets (#3875).
const lanePushGuardIdle = 5 * time.Minute

func laneGitHubTunnelEnabled() bool {
	return strings.TrimSpace(os.Getenv(laneGitHubTunnelEnv)) == laneGitHubTunnelOnValue
}

// lanePushGuardHost is the host the guard relay always covers. A registered
// GHE host is covered only once it passes its CA bundle check
// (lanePushGuardCovers, lane_github_ghe.go): terminating TLS for it makes
// the proxy, not the lane, verify a GHE certificate that may come from a
// private authority the proxy does not otherwise trust (#20859).
const lanePushGuardHost = "github.com"

// lanePushGuardOnly reports whether host would be tunneled for agentName but
// must instead go through relayLanePushGuarded: any caller but the hive
// itself (guardedCaller), a GitHub-family host the full gate chain does not
// already intercept, and no operator rollback.
func (p *GitHubProxy) lanePushGuardOnly(host, agentName string) bool {
	return guardedCaller(agentName) && !p.laneGitHubTunnel &&
		p.lanePushGuardCovers(host) && !p.hostNeedsMITMFor(host, agentName)
}

// looksLikeReceivePack is a deliberately loose match: any path that names
// receive-pack in any letter case. A path that does but is not the exact
// endpoint isGitReceivePack reads is refused rather than forwarded unread.
func looksLikeReceivePack(path string) bool {
	return strings.Contains(strings.ToLower(path), "receive-pack")
}

// relayLanePushGuarded relays one request from a guarded caller to a
// GitHub-family host, refusing a push onto a person's PR branch. See the file
// comment for what it does and, on purpose, does not do.
func (p *GitHubProxy) relayLanePushGuarded(client, upstream net.Conn, host, agentName string) {
	_ = client.SetReadDeadline(time.Now().Add(httpReadTimeout))
	req, err := http.ReadRequest(bufio.NewReader(client))
	if err != nil {
		_ = client.SetReadDeadline(time.Time{})
		p.logClientRead("proxy client request read timed out", err, "agent", agentName)
		return
	}
	// The header deadline is lifted for the body: like the tunnel this
	// replaces, a large push may take as long as it needs while bytes keep
	// flowing, and a client that goes silent is cut after lanePushGuardIdle.
	_ = client.SetReadDeadline(time.Time{})
	if req.Body != nil {
		req.Body = &stallBoundedBody{body: req.Body, conn: client, idle: lanePushGuardIdle}
	}
	if reason, refused := relayRequestTargetRefusal(req, host); refused {
		_ = client.SetReadDeadline(time.Time{})
		p.recordViolation(agentName, req.Method, reason)
		_ = client.SetWriteDeadline(time.Now().Add(httpWriteTimeout))
		_ = writeRelayBadRequest(client, reason)
		return
	}
	if reason := p.lanePushGuardRefusal(req, agentName); reason != "" {
		_ = client.SetReadDeadline(time.Time{})
		p.recordViolation(agentName, req.Method, reason)
		p.writeLanePushRefusal(client, agentName, req.Method, reason)
		return
	}
	// One request per connection: nothing pipelined behind this request is
	// read by GitHub, and the client reconnects (through this relay) for the
	// next one.
	req.Close = true
	err = req.Write(&stallBoundedWriter{conn: upstream, idle: lanePushGuardIdle})
	_ = upstream.SetWriteDeadline(time.Time{})
	_ = client.SetReadDeadline(time.Time{})
	if err != nil {
		p.logTimeout("proxy lane push-guard relay timed out", err, "agent", agentName, "path", req.URL.Path)
		return
	}
	// Relay only the response. Nothing the client sends after this request is
	// read or forwarded, so a second request (a push behind a GET) can never
	// reach GitHub on this connection; the caller's deferred Closes end it.
	_, _ = io.Copy(client, &stallBoundedBody{body: io.NopCloser(upstream), conn: upstream, idle: lanePushGuardIdle})
}

// lanePushGuardRefusal returns the agent-facing reason to refuse req, or "".
func (p *GitHubProxy) lanePushGuardRefusal(req *http.Request, agentName string) string {
	if !looksLikeReceivePack(req.URL.Path) {
		return ""
	}
	if req.Method != http.MethodPost || !isGitReceivePack(req.URL.Path) {
		return "push refused: " + req.Method + " " + req.URL.Path + " is not a receive-pack request the hive can check for a person's PR branch"
	}
	return p.personPRPushRefusal(req, agentName)
}

// writeLanePushRefusal answers a refused lane push with the same 403 shape the
// full gate chain uses, and closes the connection: the push body may be
// partly unread.
func (p *GitHubProxy) writeLanePushRefusal(client net.Conn, agentName, method, reason string) {
	body := ProxyDenialBody(agentName, readAgentMode(agentName), method, reason, DenyReasonPushPersonPR)
	resp := &http.Response{
		StatusCode: http.StatusForbidden,
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
		Close:      true,
	}
	resp.Header.Set("Content-Type", "text/plain")
	resp.Header.Set("X-Hive-Proxy-Blocked", "true")
	resp.Header.Set(ProxyDenialHeader, DenyReasonPushPersonPR)
	_ = client.SetWriteDeadline(time.Now().Add(httpWriteTimeout))
	if err := resp.Write(client); err != nil {
		p.logTimeout("proxy blocked response write timed out", err, "agent", agentName)
	}
	_ = client.SetWriteDeadline(time.Time{})
}

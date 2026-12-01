package proxy

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/upstreamproxy"
)

// laneRelayTestTimeout bounds every wait in these tests.
const laneRelayTestTimeout = 5 * time.Second

// #20637: with injection OFF (the default), github.com traffic that would
// have been tunneled goes through the push guard relay instead, for lanes and
// (#20837) unidentified callers alike. Hosts the full gate chain already
// intercepts, the control plane and the operator rollback do not.
func TestLanePushGuardOnly(t *testing.T) {
	const gheHost = "ghe.lane-guard-test.example.com"
	RegisterGitHubHost(gheHost)
	defer unregisterGitHubHost(gheHost)

	p := newTestProxy()
	if p.injectGHAuth {
		t.Fatal("precondition: injection must be off")
	}
	cases := []struct {
		host, agent string
		want        bool
	}{
		{"github.com", "scanner", true},
		{"GitHub.com.", "reviewer", true},
		{gheHost, "reviewer", false},         // GHE keeps the tunnel
		{"api.github.com", "scanner", false}, // full gate chain
		{"github.com", "", true},             // unidentified callers are guarded too (#20837)
		{"github.com", internalCallerName, false},
		{"example.com", "scanner", false},
	}
	for _, tc := range cases {
		if got := p.lanePushGuardOnly(tc.host, tc.agent); got != tc.want {
			t.Errorf("lanePushGuardOnly(%q, %q) = %v, want %v", tc.host, tc.agent, got, tc.want)
		}
	}

	p.SetWriteSurfaceEnforceFunc(enforceOnly("scanner"))
	if p.lanePushGuardOnly("github.com", "scanner") {
		t.Error("an enforced lane already gets the full gate chain on github.com")
	}
	if !p.lanePushGuardOnly("github.com", "reviewer") {
		t.Error("a non-enforced lane must still be guarded")
	}

	inject := newTestProxy()
	inject.injectGHAuth = true
	if inject.lanePushGuardOnly("github.com", "scanner") {
		t.Error("with injection on, github.com is already fully intercepted")
	}

	rollback := newTestProxy()
	rollback.laneGitHubTunnel = true
	if rollback.lanePushGuardOnly("github.com", "scanner") {
		t.Error("the operator rollback must restore the tunnel")
	}
	if rollback.lanePushGuardOnly("github.com", "") {
		t.Error("the operator rollback must restore the tunnel for unidentified callers too")
	}
}

func TestLaneGitHubTunnelEnv(t *testing.T) {
	for value, want := range map[string]bool{
		"":       false,
		"false":  false,
		"1":      false,
		"TRUE":   false,
		"true":   true,
		" true ": true,
		"yes":    false,
	} {
		t.Setenv(laneGitHubTunnelEnv, value)
		if got := laneGitHubTunnelEnabled(); got != want {
			t.Errorf("%s=%q: enabled = %v, want %v", laneGitHubTunnelEnv, value, got, want)
		}
	}
}

// refusedUpstream returns a selector that chains every upstream dial through
// a closed local port, so a test never dials the real GitHub.
func refusedUpstream(t *testing.T) *upstreamproxy.Selector {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	sel, err := upstreamproxy.New("http://"+addr, nil, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	return sel
}

// End to end on the CONNECT path: with injection off, a CONNECT to
// github.com from an identified lane is answered by the proxy's own TLS (a
// certificate for github.com signed by the proxy CA), which is what lets the
// guard read the push. An opaque tunnel would hand the client GitHub's real
// certificate, which the proxy CA does not sign.
func TestConnectGitHubIdentifiedLaneIsDecryptedWithoutInjection(t *testing.T) {
	p := newTestProxy()
	p.proxyAdvisoryOK = true // no UID map in tests; accept the header identity
	p.upstream = refusedUpstream(t)

	req, err := http.NewRequest(http.MethodConnect, "http://github.com:443", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "github.com:443"
	req.Header.Set("Proxy-Authorization", "hive scanner")

	clientConn, proxyClient := net.Pipe()
	done := make(chan struct{})
	t.Cleanup(func() {
		_ = clientConn.Close()
		<-done
	})
	go func() {
		defer close(done)
		p.handleConnectDirect(proxyClient, req)
		_ = proxyClient.Close()
	}()

	_ = clientConn.SetDeadline(time.Now().Add(laneRelayTestTimeout))
	br := bufio.NewReader(clientConn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		t.Fatalf("read CONNECT response: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT status = %d, want 200", resp.StatusCode)
	}

	roots := x509.NewCertPool()
	roots.AddCert(p.caX509)
	tlsConn := tls.Client(clientConn, &tls.Config{ServerName: "github.com", RootCAs: roots, MinVersion: tls.VersionTLS12})
	if err := tlsConn.Handshake(); err != nil {
		t.Fatalf("TLS handshake against the proxy CA failed, so github.com was tunneled unread: %v", err)
	}
}

// laneRelayHarness runs relayLanePushGuarded for the scanner lane over pipes.
type laneRelayHarness struct {
	client   net.Conn
	upstream net.Conn
	upReader *bufio.Reader
	done     chan struct{}
}

func newLaneRelayHarness(t *testing.T, p *GitHubProxy) *laneRelayHarness {
	t.Helper()
	clientConn, proxyClient := net.Pipe()
	upstreamConn, proxyUpstream := net.Pipe()
	h := &laneRelayHarness{client: clientConn, upstream: upstreamConn, upReader: bufio.NewReader(upstreamConn), done: make(chan struct{})}
	go func() {
		defer close(h.done)
		p.relayLanePushGuarded(proxyClient, proxyUpstream, "github.com", "scanner")
		_ = proxyClient.Close()
		_ = proxyUpstream.Close()
	}()
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = upstreamConn.Close()
		<-h.done
	})
	return h
}

func (h *laneRelayHarness) send(raw string) {
	go func() { _, _ = io.WriteString(h.client, raw) }()
}

// forwarded reads the next request the relay sent upstream, or nil.
func (h *laneRelayHarness) forwarded(wait time.Duration) *http.Request {
	_ = h.upstream.SetReadDeadline(time.Now().Add(wait))
	req, err := http.ReadRequest(h.upReader)
	if err != nil {
		return nil
	}
	return req
}

func (h *laneRelayHarness) clientResponse(t *testing.T) *http.Response {
	t.Helper()
	_ = h.client.SetReadDeadline(time.Now().Add(laneRelayTestTimeout))
	resp, err := http.ReadResponse(bufio.NewReader(h.client), nil)
	if err != nil {
		t.Fatalf("no response on the client side: %v", err)
	}
	return resp
}

func rawPush(path string, body []byte) string {
	return fmt.Sprintf("POST %s HTTP/1.1\r\nHost: github.com\r\nAuthorization: Basic eC1hY2Nlc3MtdG9rZW46bGFuZS1vd24tdG9rZW4=\r\nContent-Type: application/x-git-receive-pack-request\r\nContent-Length: %d\r\n\r\n%s", path, len(body), body)
}

// A lane push onto a person's PR branch is refused with the push_person_pr
// reason and never reaches GitHub, with injection off. The PR lookup carried
// the lane's own credential (the Basic password, "lane-own-token").
func TestRelayLanePushGuardedRefusesPersonPR(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	p, calls, _ := personPRProxy(personPRJSON, nil)
	var tokens []string
	inner := p.referenceLookup
	p.referenceLookup = func(url, token string) ([]byte, error) {
		tokens = append(tokens, token)
		return inner(url, token)
	}
	h := newLaneRelayHarness(t, p)
	h.send(rawPush("/o/r.git/git-receive-pack", laneCommitPush(t)))

	resp := h.clientResponse(t)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
	if got := resp.Header.Get(ProxyDenialHeader); got != DenyReasonPushPersonPR {
		t.Fatalf("%s = %q, want %q", ProxyDenialHeader, got, DenyReasonPushPersonPR)
	}
	if req := h.forwarded(200 * time.Millisecond); req != nil {
		t.Fatalf("refused push reached upstream: %s %s", req.Method, req.URL.Path)
	}
	if atomic.LoadInt32(calls) == 0 || len(tokens) == 0 {
		t.Fatal("the PR lookup never ran")
	}
	for _, tok := range tokens {
		if tok != "lane-own-token" {
			t.Fatalf("lookup token = %q, want the lane's own credential", tok)
		}
	}
}

// A push to a branch with no person's PR is forwarded unchanged, with the
// lane's own Authorization and Connection: close.
func TestRelayLanePushGuardedForwardsOwnBranch(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	p, _, _ := personPRProxy(`[]`, nil)
	h := newLaneRelayHarness(t, p)
	body := laneCommitPush(t)
	h.send(rawPush("/o/r.git/git-receive-pack", body))

	req := h.forwarded(laneRelayTestTimeout)
	if req == nil {
		t.Fatal("an allowed push was not forwarded")
	}
	if !req.Close {
		t.Error("forwarded push must carry Connection: close")
	}
	if user, pass, ok := req.BasicAuth(); !ok || user != "x-access-token" || pass != "lane-own-token" {
		t.Errorf("forwarded credential = %q/%q (%v), want the lane's own, untouched", user, pass, ok)
	}
	got, _ := io.ReadAll(req.Body)
	if !bytes.Equal(got, body) {
		t.Error("forwarded push body differs from what the lane sent")
	}
}

// Behind an allowed request, nothing else the client sends on the same
// connection reaches GitHub: a push pipelined after a GET is never forwarded
// unread. The response to the GET still reaches the client.
func TestRelayLanePushGuardedOneRequestPerConnection(t *testing.T) {
	p, calls, _ := personPRProxy(personPRJSON, nil)
	h := newLaneRelayHarness(t, p)
	push := rawPush("/o/r.git/git-receive-pack", []byte("0000"))
	h.send("GET /o/r.git/info/refs?service=git-receive-pack HTTP/1.1\r\nHost: github.com\r\n\r\n" + push)

	first := h.forwarded(laneRelayTestTimeout)
	if first == nil {
		t.Fatal("the GET was not forwarded")
	}
	if first.Method != http.MethodGet || !first.Close {
		t.Fatalf("first forwarded = %s close=%v, want GET with Connection: close", first.Method, first.Close)
	}
	if next := h.forwarded(200 * time.Millisecond); next != nil {
		t.Fatalf("a second request reached upstream on the same connection: %s %s", next.Method, next.URL.Path)
	}
	go func() {
		_ = h.upstream.SetWriteDeadline(time.Now().Add(laneRelayTestTimeout))
		_, _ = io.WriteString(h.upstream, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
		_ = h.upstream.Close()
	}()
	resp := h.clientResponse(t)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("client status = %d, want the upstream's 200", resp.StatusCode)
	}
	if atomic.LoadInt32(calls) != 0 {
		t.Error("the pipelined push was parsed; it must never be read at all")
	}
}

// A non-git request is forwarded as the tunnel would have carried it: same
// credential, no gate, Connection: close.
func TestRelayLanePushGuardedForwardsOtherTraffic(t *testing.T) {
	p := newTestProxy()
	h := newLaneRelayHarness(t, p)
	h.send("GET /o/r/archive/refs/heads/main.tar.gz HTTP/1.1\r\nHost: github.com\r\nAuthorization: token lane-own-token\r\n\r\n")
	req := h.forwarded(laneRelayTestTimeout)
	if req == nil {
		t.Fatal("a plain GET was not forwarded")
	}
	if got := req.Header.Get("Authorization"); got != "token lane-own-token" {
		t.Errorf("Authorization = %q, want the lane's own, untouched", got)
	}
	if !req.Close {
		t.Error("forwarded request must carry Connection: close")
	}
}

// A path that names receive-pack but is not the endpoint the guard reads is
// refused rather than forwarded unread.
func TestRelayLanePushGuardedRefusesUncheckableReceivePack(t *testing.T) {
	p := newTestProxy()
	h := newLaneRelayHarness(t, p)
	h.send(rawPush("/o/r.git/GIT-RECEIVE-PACK", []byte("0000")))
	assertLaneRelayRefused(t, h)

	get := newLaneRelayHarness(t, newTestProxy())
	get.send("GET /o/r.git/git-receive-pack HTTP/1.1\r\nHost: github.com\r\n\r\n")
	assertLaneRelayRefused(t, get)
}

func assertLaneRelayRefused(t *testing.T, h *laneRelayHarness) {
	t.Helper()
	resp := h.clientResponse(t)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "not a receive-pack request") {
		t.Errorf("body %q should say why", body)
	}
	if req := h.forwarded(200 * time.Millisecond); req != nil {
		t.Fatal("an uncheckable receive-pack reached upstream")
	}
}

// The full gate chain no longer hands a kept-alive connection to a raw relay
// after a git request: the forwarded request closes the connection, with
// injection off too, so a later push on it cannot pass unread.
func TestProxyHTTPHostGitPathClosesConnectionWithoutInjection(t *testing.T) {
	p := newTestProxy()
	clientConn, proxyClient := net.Pipe()
	upstreamConn, proxyUpstream := net.Pipe()
	done := make(chan struct{})
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = upstreamConn.Close()
		<-done
	})
	go func() {
		defer close(done)
		p.proxyHTTPHost(proxyClient, proxyUpstream, "github.com", "scanner", readAgentMode("scanner"), readAgentCaps("scanner"))
		_ = proxyClient.Close()
		_ = proxyUpstream.Close()
	}()
	go func() {
		_, _ = io.WriteString(clientConn, "GET /o/r.git/info/refs?service=git-upload-pack HTTP/1.1\r\nHost: github.com\r\n\r\n")
	}()
	_ = upstreamConn.SetReadDeadline(time.Now().Add(laneRelayTestTimeout))
	req, err := http.ReadRequest(bufio.NewReader(upstreamConn))
	if err != nil {
		t.Fatalf("git discovery GET not forwarded: %v", err)
	}
	if !req.Close {
		t.Error("a git request relayed raw must carry Connection: close")
	}
}

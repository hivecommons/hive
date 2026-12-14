package proxy

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/upstreamproxy"
)

// rawConnectResponse drives one CONNECT through handleConnectDirect and
// returns every byte the agent-side client received until the handler closed
// the connection. Only for refusals: an accepted tunnel would wait for data.
func rawConnectResponse(t *testing.T, p *GitHubProxy, target string) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodConnect, "http://"+target, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Host = target
	req.Header.Set("Proxy-Authorization", "hive scanner")

	clientConn, proxyClient := net.Pipe()
	t.Cleanup(func() { _ = clientConn.Close() })
	go func() {
		p.handleConnectDirect(proxyClient, req)
		_ = proxyClient.Close()
	}()
	_ = clientConn.SetReadDeadline(time.Now().Add(10 * time.Second))
	out, err := io.ReadAll(clientConn)
	if err != nil {
		t.Fatalf("read CONNECT response: %v", err)
	}
	return string(out)
}

// auditSink installs a buffered egress audit sink and returns its channel.
func auditSink(p *GitHubProxy) chan TunnelEgressRecord {
	ch := make(chan TunnelEgressRecord, 8)
	p.SetTunnelEgressAuditFunc(func(rec TunnelEgressRecord) error {
		ch <- rec
		return nil
	})
	return ch
}

// TestTunnelEgressPolicyUnsetIsToday is the operator's hard constraint: an
// unset policy (nil lists, empty lists, or lists of blank entries, which is
// what an absent or emptied network.tunnel_egress block produces) changes
// nothing. The proxy keeps the shared transports, a permitted CONNECT
// tunnels the same bytes, a guard refusal answers the same bytes, and audit
// rows carry no policy key.
func TestTunnelEgressPolicyUnsetIsToday(t *testing.T) {
	unset := map[string]func(*GitHubProxy) error{
		"never set":      func(*GitHubProxy) error { return nil },
		"nil lists":      func(p *GitHubProxy) error { return p.SetTunnelEgressPolicy(nil, nil) },
		"empty lists":    func(p *GitHubProxy) error { return p.SetTunnelEgressPolicy([]string{}, []string{}) },
		"blank patterns": func(p *GitHubProxy) error { return p.SetTunnelEgressPolicy([]string{" "}, []string{""}) },
		"set then cleared": func(p *GitHubProxy) error {
			if err := p.SetTunnelEgressPolicy([]string{"example.com"}, []string{"127.0.0.1"}); err != nil {
				return err
			}
			return p.SetTunnelEgressPolicy(nil, nil)
		},
	}

	// Baseline: a proxy that never heard of the policy.
	baseline := newTestProxy()
	baseline.proxyAdvisoryOK = true
	wantRefusal := rawConnectResponse(t, baseline, "169.254.169.254:80")

	for name, setup := range unset {
		t.Run(name, func(t *testing.T) {
			// Guarded proxy: the destination guard's refusal is byte-identical.
			guarded := newTestProxy()
			guarded.proxyAdvisoryOK = true
			if err := setup(guarded); err != nil {
				t.Fatalf("setup: %v", err)
			}
			if guarded.tunnelPolicy.Load() != nil {
				t.Fatal("an unset policy installed a policy")
			}
			if guarded.plainForwardTransport() != guardedPlainForwardTransport {
				t.Error("an unset policy replaced the shared guarded plain-forward transport")
			}
			if got := rawConnectResponse(t, guarded, "169.254.169.254:80"); got != wantRefusal {
				t.Errorf("guard refusal changed:\n got %q\nwant %q", got, wantRefusal)
			}

			// Unguarded proxy: a permitted tunnel carries the same bytes and
			// its audit row has no policy key.
			open := newTestProxy()
			open.allowPrivateForward = true
			ch := auditSink(open)
			if err := setup(open); err != nil {
				t.Fatalf("setup: %v", err)
			}
			if open.plainForwardTransport() != unguardedPlainForwardTransport {
				t.Error("an unset policy replaced the shared unguarded plain-forward transport")
			}
			const payload = "unchanged bytes"
			status, echoed := echoTunnel(t, open, payload)
			if status != "HTTP/1.1 200 Connection established\r\n" || echoed != payload {
				t.Fatalf("tunnel = %q / %q, want the 200 line and %q", status, echoed, payload)
			}
			rec := receiveEgress(t, ch)
			if rec.Policy != "" || strings.Contains(rec.Detail(), "policy=") {
				t.Errorf("audit row carries a policy without one configured: %q", rec.Detail())
			}
		})
	}
}

// TestTunnelEgressPolicyCheckMatchesHostAndResolvedIP pins the matching
// contract: each list matches the host the caller named OR the address it
// resolved to, deny wins over allow, and a non-empty allow list refuses
// whatever it does not match.
func TestTunnelEgressPolicyCheckMatchesHostAndResolvedIP(t *testing.T) {
	cases := []struct {
		name          string
		allow, deny   []string
		host, address string
		wantList      string // "" = allowed
		wantRule      string
	}{
		{"deny by host", nil, []string{"*.example.com"}, "api.example.com:443", "203.0.113.7:443", TunnelEgressPolicyDenylist, "*.example.com"},
		{"deny by resolved IP", nil, []string{"203.0.113.0/24"}, "innocent.example:443", "203.0.113.7:443", TunnelEgressPolicyDenylist, "203.0.113.0/24"},
		{"deny by literal IP host", nil, []string{"198.51.100.9"}, "198.51.100.9:443", "", TunnelEgressPolicyDenylist, "198.51.100.9"},
		{"deny list miss", nil, []string{"bad.example"}, "good.example:443", "203.0.113.7:443", "", ""},
		{"allow by host", []string{".example.com"}, nil, "example.com:443", "203.0.113.7:443", "", ""},
		{"allow by resolved IP", []string{"203.0.113.0/24"}, nil, "cdn.example:443", "203.0.113.7:443", "", ""},
		{"not allowlisted", []string{"example.com"}, nil, "other.example:443", "198.51.100.1:443", TunnelEgressPolicyNotAllowlisted, ""},
		{"not allowlisted when unresolved", []string{"203.0.113.0/24"}, nil, "cdn.example:443", "", TunnelEgressPolicyNotAllowlisted, ""},
		{"deny wins over allow", []string{"*"}, []string{"evil.example"}, "evil.example:443", "203.0.113.7:443", TunnelEgressPolicyDenylist, "evil.example"},
		{"host match is case-insensitive", nil, []string{"Evil.Example"}, "EVIL.example.:443", "", TunnelEgressPolicyDenylist, "Evil.Example"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newTestProxy()
			if err := p.SetTunnelEgressPolicy(tc.allow, tc.deny); err != nil {
				t.Fatalf("SetTunnelEgressPolicy: %v", err)
			}
			denied := p.tunnelPolicy.Load().check(tc.host, tc.address)
			if tc.wantList == "" {
				if denied != nil {
					t.Fatalf("refused (%v), want allowed", denied)
				}
				return
			}
			if denied == nil {
				t.Fatalf("allowed, want refused by %s", tc.wantList)
			}
			if denied.list != tc.wantList || denied.rule != tc.wantRule {
				t.Errorf("refused by %s/%q, want %s/%q", denied.list, denied.rule, tc.wantList, tc.wantRule)
			}
		})
	}
}

// TestTunnelEgressPolicyJudgesTheResolvedAddressAtDialTime pins that the
// policy runs in the dialer's Control hook, on the address the kernel is
// about to connect to: a name that resolves into a denied range is refused
// even though the name itself matches nothing.
func TestTunnelEgressPolicyJudgesTheResolvedAddressAtDialTime(t *testing.T) {
	p := newTestProxy()
	if err := p.SetTunnelEgressPolicy(nil, []string{"203.0.113.0/24"}); err != nil {
		t.Fatal(err)
	}
	dialer := p.tunnelPolicy.Load().wrapDialer(&net.Dialer{}, "innocent.example:443")
	err := dialer.Control("tcp4", "203.0.113.7:443", nil)
	var denied *egressPolicyDenied
	if !errors.As(err, &denied) {
		t.Fatalf("Control = %v, want *egressPolicyDenied", err)
	}
	if err := dialer.Control("tcp4", "198.51.100.1:443", nil); err != nil {
		t.Errorf("Control for an address outside the deny range = %v, want nil", err)
	}
}

// TestTunnelEgressPolicyRefusesConnect covers the CONNECT passthrough: a
// refused destination gets a 403 that names the policy and the pattern, is
// counted against the caller, and writes one refused audit row naming the
// list. Nothing reaches the listener.
func TestTunnelEgressPolicyRefusesConnect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	var accepted atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			_ = conn.Close()
		}
	}()
	target := ln.Addr().String()

	for _, tc := range []struct {
		name        string
		allow, deny []string
		wantList    string
		wantBody    string
	}{
		{"denylist", nil, []string{"127.0.0.0/8"}, TunnelEgressPolicyDenylist, `matches deny pattern "127.0.0.0/8" (network.tunnel_egress.deny)`},
		{"not allowlisted", []string{"example.com"}, nil, TunnelEgressPolicyNotAllowlisted, "not on the allowlist (network.tunnel_egress.allow)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newTestProxy()
			p.proxyAdvisoryOK = true     // no UID map in tests; accept the header identity
			p.allowPrivateForward = true // so only the operator policy can refuse loopback
			ch := auditSink(p)
			if err := p.SetTunnelEgressPolicy(tc.allow, tc.deny); err != nil {
				t.Fatal(err)
			}

			got := rawConnectResponse(t, p, target)
			if !strings.HasPrefix(got, "HTTP/1.1 403 Forbidden\r\n") {
				t.Fatalf("response = %q, want 403", got)
			}
			if !strings.Contains(got, tc.wantBody) || !strings.Contains(got, target) {
				t.Errorf("body %q should name the destination and %q", got, tc.wantBody)
			}
			if n := p.violations["scanner"]; n != 1 {
				t.Errorf("violations[scanner] = %d, want 1", n)
			}

			rec := receiveEgress(t, ch)
			if rec.Kind != TunnelEgressKindConnect || rec.Outcome != TunnelEgressOutcomeRefused || rec.Policy != tc.wantList {
				t.Errorf("row kind/outcome/policy = %s/%s/%s, want connect/refused/%s", rec.Kind, rec.Outcome, rec.Policy, tc.wantList)
			}
			if rec.Agent != "scanner" || rec.Host != "127.0.0.1" || rec.ResolvedIP != "127.0.0.1" {
				t.Errorf("row agent/host/resolved = %s/%s/%s", rec.Agent, rec.Host, rec.ResolvedIP)
			}
			if !strings.Contains(rec.Detail(), "policy="+tc.wantList) {
				t.Errorf("detail %q lacks policy=%s", rec.Detail(), tc.wantList)
			}
		})
	}
	if n := accepted.Load(); n != 0 {
		t.Errorf("listener accepted %d connections, want 0: a refused destination must not be dialled", n)
	}
}

// TestTunnelEgressPolicyAllowsListedConnect: a destination the allowlist
// names still tunnels exactly as before.
func TestTunnelEgressPolicyAllowsListedConnect(t *testing.T) {
	p := newTestProxy()
	p.allowPrivateForward = true
	ch := auditSink(p)
	if err := p.SetTunnelEgressPolicy([]string{"127.0.0.1"}, []string{"evil.example"}); err != nil {
		t.Fatal(err)
	}
	const payload = "listed"
	status, echoed := echoTunnel(t, p, payload)
	if status != "HTTP/1.1 200 Connection established\r\n" || echoed != payload {
		t.Fatalf("tunnel = %q / %q, want 200 and %q", status, echoed, payload)
	}
	if rec := receiveEgress(t, ch); rec.Outcome != TunnelEgressOutcomeAllowed || rec.Policy != "" {
		t.Errorf("row outcome/policy = %s/%q, want allowed/\"\"", rec.Outcome, rec.Policy)
	}
}

// TestTunnelEgressPolicyRefusesPlainForward covers the plain-HTTP forward:
// refused with a 403 naming the policy and never sent upstream; an allowed
// destination is forwarded.
func TestTunnelEgressPolicyRefusesPlainForward(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()

	p := newTestProxy()
	p.allowPrivateForward = true
	ch := auditSink(p)
	if err := p.SetTunnelEgressPolicy(nil, []string{"127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/x", nil)
	resp := plainForwardRoundTrip(t, p, req)
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "network.tunnel_egress.deny") {
		t.Fatalf("forward = %d %q, want 403 naming network.tunnel_egress.deny", resp.StatusCode, body)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("upstream saw %d requests, want 0", n)
	}
	rec := receiveEgress(t, ch)
	if rec.Kind != TunnelEgressKindPlainHTTP || rec.Outcome != TunnelEgressOutcomeRefused || rec.Policy != TunnelEgressPolicyDenylist {
		t.Errorf("row kind/outcome/policy = %s/%s/%s, want plain_http/refused/denylist", rec.Kind, rec.Outcome, rec.Policy)
	}

	allowed := newTestProxy()
	allowed.allowPrivateForward = true
	if err := allowed.SetTunnelEgressPolicy([]string{"127.0.0.1"}, nil); err != nil {
		t.Fatal(err)
	}
	req, _ = http.NewRequest(http.MethodGet, srv.URL+"/x", nil)
	resp = plainForwardRoundTrip(t, allowed, req)
	body, _ = io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("allowlisted forward = %d %q, want 200 ok", resp.StatusCode, body)
	}
}

// TestTunnelEgressPolicyRefusesTransparentPassthrough covers the redirected
// :443 passthrough, the path most agent traffic takes: a denied SNI is never
// dialled, the caller is counted, and the refusal is audited.
func TestTunnelEgressPolicyRefusesTransparentPassthrough(t *testing.T) {
	p := newTestProxy()
	p.allowPrivateForward = true
	ch := auditSink(p)
	if err := p.SetTunnelEgressPolicy(nil, []string{"localhost"}); err != nil {
		t.Fatal(err)
	}

	clientHello := buildClientHello("localhost")
	clientConn, proxyConn := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.handleTransparentTLS(proxyConn, clientHello[:1])
		_ = proxyConn.Close()
	}()
	_, _ = clientConn.Write(clientHello[1:])
	<-done
	_ = clientConn.Close()

	p.mu.Lock()
	got := p.violations[""]
	p.mu.Unlock()
	if got != 1 {
		t.Errorf("violations[\"\"] = %d, want 1", got)
	}
	rec := receiveEgress(t, ch)
	if rec.Kind != TunnelEgressKindTransparentTLS || rec.Outcome != TunnelEgressOutcomeRefused || rec.Policy != TunnelEgressPolicyDenylist {
		t.Errorf("row kind/outcome/policy = %s/%s/%s, want transparent_tls/refused/denylist", rec.Kind, rec.Outcome, rec.Policy)
	}
	if rec.Host != "localhost" || rec.Port != 443 {
		t.Errorf("row host:port = %s:%d, want localhost:443", rec.Host, rec.Port)
	}
}

// TestTunnelEgressPolicyChainedLegJudgesNamedHost: when the upstream leg is
// chained through a corporate proxy, the name is resolved there, so the named
// host is what the policy judges, before anything is sent to the proxy.
func TestTunnelEgressPolicyChainedLegJudgesNamedHost(t *testing.T) {
	sel, err := upstreamproxy.New("http://127.0.0.1:1", nil, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	p := newTestProxy()
	p.SetUpstreamProxy(sel)
	if err := p.SetTunnelEgressPolicy([]string{"allowed.example"}, nil); err != nil {
		t.Fatal(err)
	}
	_, err = p.dialUpstreamRaw("elsewhere.example:443", time.Second)
	var denied *egressPolicyDenied
	if !errors.As(err, &denied) || denied.list != TunnelEgressPolicyNotAllowlisted {
		t.Fatalf("err = %v, want a not_allowlisted refusal", err)
	}
}

// TestSetTunnelEgressPolicyRejectsMalformedPattern: a pattern the grammar
// cannot parse is an error naming the config key, and the installed policy
// is left as it was rather than silently dropped.
func TestSetTunnelEgressPolicyRejectsMalformedPattern(t *testing.T) {
	p := newTestProxy()
	if err := p.SetTunnelEgressPolicy(nil, []string{"evil.example"}); err != nil {
		t.Fatal(err)
	}
	before := p.tunnelPolicy.Load()
	err := p.SetTunnelEgressPolicy([]string{"10.0.0.0/99"}, nil)
	if err == nil || !strings.Contains(err.Error(), "network.tunnel_egress.allow") {
		t.Fatalf("err = %v, want an error naming network.tunnel_egress.allow", err)
	}
	if p.tunnelPolicy.Load() != before {
		t.Error("a malformed pattern replaced the installed policy")
	}
}

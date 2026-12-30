package proxy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/upstreamproxy"
)

// newChainedGuardedProxy chains every non-loopback destination through cp with
// the chained-leg destination guard armed (no HIVE_PROXY_ALLOW_PRIVATE_FORWARD
// opt-out), resolving names from answers so the tests stay offline: the guard
// must judge a name without the network ever being asked for it.
func newChainedGuardedProxy(t *testing.T, cp *testConnectProxy, answers map[string][]netip.Addr) *GitHubProxy {
	t.Helper()
	sel, err := upstreamproxy.New("http://"+cp.ln.Addr().String(), nil, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	p := newTestProxy()
	p.SetUpstreamProxy(sel)
	p.allowPrivateForward = false
	p.chainedResolve = func(_ context.Context, host string) ([]netip.Addr, error) {
		if a, ok := answers[host]; ok {
			return a, nil
		}
		return nil, errors.New("no such host")
	}
	return p
}

// TestChainedConnectRefusesPrivateHostname pins the attack of #28742 on the
// CONNECT path: an agent CONNECT target naming a host that resolves to a
// non-routable address is refused before the chained upstream proxy is ever
// asked, answered 403 naming the override env var and counted against the
// caller — not tunnelled from the proxy's uid.
func TestChainedConnectRefusesPrivateHostname(t *testing.T) {
	cp := startTestConnectProxy(t)
	p := newChainedGuardedProxy(t, cp, map[string][]netip.Addr{
		"internal.corp.test": {netip.MustParseAddr("10.1.2.3")},
		"mixed.example.test": {netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("169.254.169.254")},
	})
	p.proxyAdvisoryOK = true

	for _, target := range []string{"internal.corp.test:443", "mixed.example.test:443"} {
		resp := connectRoundTrip(t, p, target)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("CONNECT %s: status = %d, want 403 — a private-DNS name must not reach the chained leg", target, resp.StatusCode)
		}
		body, _ := io.ReadAll(resp.Body)
		if !strings.Contains(string(body), plainForwardAllowPrivateEnv) {
			t.Errorf("CONNECT %s: body %q should name the override env var", target, body)
		}
	}
	if got := p.violations["scanner"]; got != 2 {
		t.Errorf("violations[scanner] = %d, want 2 — each estate-bound chained CONNECT is counted", got)
	}
	if cp.targets.Load() != 0 {
		t.Fatalf("upstream proxy saw %d CONNECTs, want 0 — a refused name must not reach it", cp.targets.Load())
	}
}

// TestChainedTransparentTLSRefusesPrivateHostnameSNI pins the same attack on
// the transparent-TLS passthrough: the host there comes from the client's
// ClientHello SNI, so an SNI naming a private-DNS host is refused on the
// chained leg and counted against the caller.
func TestChainedTransparentTLSRefusesPrivateHostnameSNI(t *testing.T) {
	cp := startTestConnectProxy(t)
	p := newChainedGuardedProxy(t, cp, map[string][]netip.Addr{
		"internal.corp.test": {netip.MustParseAddr("10.1.2.3")},
	})

	clientHello := buildClientHello("internal.corp.test")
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
		t.Errorf("violations[\"\"] = %d, want 1 — an estate-bound chained SNI is counted against the caller", got)
	}
	if cp.targets.Load() != 0 {
		t.Fatalf("upstream proxy saw %d CONNECTs, want 0 — a refused SNI must not reach it", cp.targets.Load())
	}
}

// TestChainedTunnelFailsClosedOnUnresolvableName pins the fail-closed rule: a
// chained name that does not resolve here cannot be classified, so it is
// refused rather than handed to the upstream proxy unresolved.
func TestChainedTunnelFailsClosedOnUnresolvableName(t *testing.T) {
	cp := startTestConnectProxy(t)
	p := newChainedGuardedProxy(t, cp, nil)

	_, err := p.dialUpstreamRaw("unknown.test:443", 2*time.Second)
	var denied *plainForwardDenied
	if !errors.As(err, &denied) {
		t.Fatalf("err = %v, want *plainForwardDenied — an unresolvable name must fail closed", err)
	}
	if denied.reason != chainedReasonUnresolvable {
		t.Errorf("reason = %q, want %q", denied.reason, chainedReasonUnresolvable)
	}
	if cp.targets.Load() != 0 {
		t.Fatalf("upstream proxy saw %d CONNECTs, want 0", cp.targets.Load())
	}
}

// TestChainedTunnelForwardsPublicHostname is the benign counterpart: a chained
// public hostname still tunnels. The chained proxy accepts the CONNECT (and
// then cannot reach the offline origin); the guard must not be the refusal.
func TestChainedTunnelForwardsPublicHostname(t *testing.T) {
	cp := startTestConnectProxy(t)
	p := newChainedGuardedProxy(t, cp, map[string][]netip.Addr{
		"pypi.example.test": {netip.MustParseAddr("93.184.216.34")},
	})

	conn, err := p.dialUpstreamRaw("pypi.example.test:443", 10*time.Second)
	if conn != nil {
		_ = conn.Close()
	}
	var denied *plainForwardDenied
	if errors.As(err, &denied) {
		t.Fatalf("a public chained name was refused by the destination guard: %v", err)
	}
	if cp.targets.Load() != 1 {
		t.Fatalf("upstream proxy saw %d CONNECTs, want 1 — a public chained name must still tunnel", cp.targets.Load())
	}
}

// TestChainedTunnelLiteralAndOptOut keeps today's two anchors: a chained
// literal-IP target keeps the classification it always had, and
// HIVE_PROXY_ALLOW_PRIVATE_FORWARD=true lifts the hostname guard with it.
func TestChainedTunnelLiteralAndOptOut(t *testing.T) {
	cp := startTestConnectProxy(t)
	p := newChainedGuardedProxy(t, cp, map[string][]netip.Addr{
		"internal.corp.test": {netip.MustParseAddr("10.1.2.3")},
	})

	_, err := p.dialUpstreamRaw("10.9.9.9:443", 2*time.Second)
	var denied *plainForwardDenied
	if !errors.As(err, &denied) || denied.reason != plainForwardReasonPrivate {
		t.Fatalf("literal IP: err = %v, want a private plainForwardDenied", err)
	}
	if cp.targets.Load() != 0 {
		t.Fatalf("upstream proxy saw %d CONNECTs, want 0 — a refused literal must not reach it", cp.targets.Load())
	}

	p.allowPrivateForward = true
	conn, err := p.dialUpstreamRaw("internal.corp.test:443", 10*time.Second)
	if conn != nil {
		_ = conn.Close()
	}
	var lifted *plainForwardDenied
	if errors.As(err, &lifted) {
		t.Fatalf("the opt-out must lift the chained hostname guard: %v", err)
	}
	if cp.targets.Load() != 1 {
		t.Fatalf("upstream proxy saw %d CONNECTs, want 1 with the guard lifted", cp.targets.Load())
	}
}

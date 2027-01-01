package proxy

import (
	"bufio"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// plainForwardRoundTrip drives forwardPlainDirect over a pipe and returns the
// response the agent-side client would see. The handler side of the pipe is
// closed after the handler returns so the body read sees EOF (forwardPlainDirect
// leaves the conn open; handleConn owns its lifecycle in production).
func plainForwardRoundTrip(t *testing.T, p *GitHubProxy, req *http.Request) *http.Response {
	t.Helper()
	clientConn, proxyClient := net.Pipe()
	t.Cleanup(func() { _ = clientConn.Close() })

	go func() {
		p.forwardPlainDirect(proxyClient, req)
		_ = proxyClient.Close()
	}()

	_ = clientConn.SetReadDeadline(time.Now().Add(10 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(clientConn), req)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func TestPlainForwardDenyReasonClassifiesDestinations(t *testing.T) {
	cases := map[string]string{
		// Refused: everything only the pod/node can reach.
		"127.0.0.1:80":          plainForwardReasonLoopback,
		"127.0.0.53:8080":       plainForwardReasonLoopback,
		"[::1]:80":              plainForwardReasonLoopback,
		"[::ffff:127.0.0.1]:80": plainForwardReasonLoopback,
		"169.254.169.254:80":    plainForwardReasonLinkLocal,
		"[fe80::1]:80":          plainForwardReasonLinkLocal,
		"10.0.0.5:80":           plainForwardReasonPrivate,
		"172.16.4.1:8080":       plainForwardReasonPrivate,
		"192.168.1.1:80":        plainForwardReasonPrivate,
		"[fd00::1]:80":          plainForwardReasonPrivate,
		"100.64.0.1:80":         plainForwardReasonCGNAT,
		// 224.0.0.0/24 (mDNS) is link-local multicast; 239.0.0.0/8 is not.
		"224.0.0.251:5353":     plainForwardReasonLinkLocal,
		"239.255.255.250:1900": plainForwardReasonMulticast,
		"[ff02::1]:80":         plainForwardReasonLinkLocal,
		"0.0.0.0:80":           plainForwardReasonUnspecified,
		"[::]:80":              plainForwardReasonUnspecified,
		"not-an-ip:80":         plainForwardReasonUnspecified,
		"192.168.1.1":          plainForwardReasonPrivate,
		// Non-routable benchmark, reserved, broadcast, and documentation ranges (#29160).
		"0.1.2.3:80":             plainForwardReasonUnspecified,
		"198.18.0.1:80":          plainForwardReasonBenchmark,
		"198.19.255.254:443":     plainForwardReasonBenchmark,
		"[::ffff:198.18.0.1]:80": plainForwardReasonBenchmark,
		"240.0.0.1:80":           plainForwardReasonReserved,
		"255.255.255.255:80":     plainForwardReasonBroadcast,
		"192.0.0.1:80":           plainForwardReasonReserved,
		"192.0.2.1:80":           plainForwardReasonDocumentation,
		"198.51.100.1:80":        plainForwardReasonDocumentation,
		"203.0.113.1:80":         plainForwardReasonDocumentation,
		"[2001:db8::1]:443":      plainForwardReasonDocumentation,
		// NAT64 (64:ff9b::/96) and 6to4 (2002::/16) carry an IPv4 destination
		// in their own address bits; each row's comment names the embedded
		// IPv4 it decodes to, as netguard_test.go does for the same shapes.
		// The mirror is deliberately a subset of netguard's rows: netguard
		// also refuses the 6to4 relay anycast 192.88.99.0/24 (RFC 7526) as
		// special-purpose, a class this guard has never refused for native
		// IPv4 either, so embeddings of it stay outside #29464's scope.
		"[64:ff9b::7f00:1]:80":    plainForwardReasonLoopback,      // NAT64 of 127.0.0.1
		"[64:ff9b::a9fe:a9fe]:80": plainForwardReasonLinkLocal,     // NAT64 of 169.254.169.254
		"[64:ff9b::a00:1]:80":     plainForwardReasonPrivate,       // NAT64 of 10.0.0.1
		"[64:ff9b::6440:1]:80":    plainForwardReasonCGNAT,         // NAT64 of 100.64.0.1
		"[64:ff9b::e000:1]:80":    plainForwardReasonLinkLocal,     // NAT64 of 224.0.0.1
		"[64:ff9b::efff:fffa]:80": plainForwardReasonMulticast,     // NAT64 of 239.255.255.250
		"[64:ff9b::]:80":          plainForwardReasonUnspecified,   // NAT64 of 0.0.0.0
		"[64:ff9b::1:203]:80":     plainForwardReasonUnspecified,   // NAT64 of 0.1.2.3
		"[64:ff9b::c612:1]:80":    plainForwardReasonBenchmark,     // NAT64 of 198.18.0.1
		"[64:ff9b::f000:1]:80":    plainForwardReasonReserved,      // NAT64 of 240.0.0.1
		"[64:ff9b::ffff:ffff]:80": plainForwardReasonBroadcast,     // NAT64 of 255.255.255.255
		"[64:ff9b::c000:201]:80":  plainForwardReasonDocumentation, // NAT64 of 192.0.2.1
		"[2002:7f00:1::]:80":      plainForwardReasonLoopback,      // 6to4 of 127.0.0.1
		"[2002:a9fe:a9fe::]:80":   plainForwardReasonLinkLocal,     // 6to4 of 169.254.169.254
		"[2002:a00:1::]:80":       plainForwardReasonPrivate,       // 6to4 of 10.0.0.1
		"[2002:6440:1::]:80":      plainForwardReasonCGNAT,         // 6to4 of 100.64.0.1
		"[2002:e000:1::]:80":      plainForwardReasonLinkLocal,     // 6to4 of 224.0.0.1
		"[2002:efff:fffa::]:80":   plainForwardReasonMulticast,     // 6to4 of 239.255.255.250
		"[2002::]:80":             plainForwardReasonUnspecified,   // 6to4 of 0.0.0.0
		"[2002:1:203::]:80":       plainForwardReasonUnspecified,   // 6to4 of 0.1.2.3
		"[2002:c612:1::]:80":      plainForwardReasonBenchmark,     // 6to4 of 198.18.0.1
		"[2002:f000:1::]:80":      plainForwardReasonReserved,      // 6to4 of 240.0.0.1
		"[2002:ffff:ffff::]:80":   plainForwardReasonBroadcast,     // 6to4 of 255.255.255.255
		"[2002:c000:201::]:80":    plainForwardReasonDocumentation, // 6to4 of 192.0.2.1
		// A zone does not lift the guard: netip.Prefix.Contains reports
		// false for a zoned address, so the classifier strips it first.
		"[64:ff9b::7f00:1%eth0]:80":  plainForwardReasonLoopback,  // zoned NAT64 of 127.0.0.1
		"[2002:a9fe:a9fe::%eth0]:80": plainForwardReasonLinkLocal, // zoned 6to4 of 169.254.169.254
		// Allowed: globally routable.
		"93.184.216.34:80":        "",
		"[2606:2800:220:1::1]:80": "",
		"140.82.121.4:443":        "",
		"198.17.255.254:80":       "",
		"198.20.0.1:80":           "",
		"1.1.1.1:443":             "",
		"8.8.8.8:53":              "",
		"[64:ff9b::808:808]:80":   "", // NAT64 of 8.8.8.8
		"[2002:808:808::]:80":     "", // 6to4 of 8.8.8.8
	}
	for address, want := range cases {
		if got := plainForwardDenyReason(address); got != want {
			t.Errorf("plainForwardDenyReason(%q) = %q, want %q", address, got, want)
		}
	}
}

// TestPlainForwardDenyReasonAddrUnmapsV4 pins the IPv4-mapped IPv6 case
// separately: ::ffff:10.0.0.1 is the private host 10.0.0.1 written the other
// way round, and netip's IsPrivate reports false until the address is unmapped.
func TestPlainForwardDenyReasonAddrUnmapsV4(t *testing.T) {
	mapped := netip.MustParseAddr("::ffff:10.0.0.1")
	if got := plainForwardDenyReasonAddr(mapped); got != plainForwardReasonPrivate {
		t.Errorf("plainForwardDenyReasonAddr(%v) = %q, want %q", mapped, got, plainForwardReasonPrivate)
	}
}

// TestForwardPlainDirectRefusesLoopbackDestination is the SSRF regression: a
// plain-HTTP request naming a service beside the proxy must be refused with 403
// and must never reach that service.
func TestForwardPlainDirectRefusesLoopbackDestination(t *testing.T) {
	reached := make(chan struct{}, 1)
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	defer internal.Close()

	p := newTestProxy()
	req, err := http.NewRequest(http.MethodGet, internal.URL+"/secret", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	resp := plainForwardRoundTrip(t, p, req)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for a loopback destination", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), plainForwardReasonLoopback) {
		t.Errorf("body = %q, want the refused address class named", string(body))
	}
	select {
	case <-reached:
		t.Fatal("the loopback service was reached — the proxy forwarded a request it must refuse")
	default:
	}
}

// TestForwardPlainDirectRefusesHostnameResolvingInward covers the SSRF shape a
// host-string check misses: the request names a HOSTNAME, and only the resolved
// address is non-routable. "localhost" stands in for any public DNS record
// pointed at the loopback or metadata address.
func TestForwardPlainDirectRefusesHostnameResolvingInward(t *testing.T) {
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer internal.Close()

	_, port, err := net.SplitHostPort(strings.TrimPrefix(internal.URL, "http://"))
	if err != nil {
		t.Fatalf("split upstream addr: %v", err)
	}

	p := newTestProxy()
	req, err := http.NewRequest(http.MethodGet, "http://localhost:"+port+"/secret", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	resp := plainForwardRoundTrip(t, p, req)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for a hostname that resolves to loopback", resp.StatusCode)
	}
}

// TestForwardPlainDirectCountsNonLoopbackRefusalAsViolation separates the two
// refusal flavours: loopback is a client that ignored NO_PROXY (#14076) and is
// not held against the caller, while reaching for the private estate is.
func TestForwardPlainDirectCountsNonLoopbackRefusalAsViolation(t *testing.T) {
	p := newTestProxy()
	p.proxyAdvisoryOK = true // no UID map in tests; accept the header identity

	metadata, err := http.NewRequest(http.MethodGet, "http://169.254.169.254/latest/meta-data/", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	metadata.Header.Set("Proxy-Authorization", "hive scanner")

	if resp := plainForwardRoundTrip(t, p, metadata); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for the cloud metadata address", resp.StatusCode)
	}
	if got := p.violations["scanner"]; got != 1 {
		t.Errorf("violations[scanner] = %d, want 1 — a metadata-service attempt must be attributed and counted", got)
	}

	loopback, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:9/", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	loopback.Header.Set("Proxy-Authorization", "hive scanner")

	if resp := plainForwardRoundTrip(t, p, loopback); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for a loopback destination", resp.StatusCode)
	}
	if got := p.violations["scanner"]; got != 1 {
		t.Errorf("violations[scanner] = %d, want it unchanged at 1 — a loopback request is a client misconfiguration, not a violation", got)
	}
}

// TestForwardPlainDirectStripsProxyHopHeaders pins that the hop-by-hop headers
// addressed to THIS proxy do not travel upstream: Proxy-Authorization carries
// the caller's asserted identity (and, in the Basic form, a password field).
func TestForwardPlainDirectStripsProxyHopHeaders(t *testing.T) {
	seen := make(chan http.Header, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	p := newTestProxy()
	p.allowPrivateForward = true // the upstream under test is a loopback httptest server

	req, err := http.NewRequest(http.MethodGet, upstream.URL+"/ok", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Proxy-Authorization", "hive scanner")
	req.Header.Set("Proxy-Connection", "keep-alive")
	req.Header.Set("X-Keep", "me")

	if resp := plainForwardRoundTrip(t, p, req); resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	headers := <-seen
	if got := headers.Get("Proxy-Authorization"); got != "" {
		t.Errorf("upstream saw Proxy-Authorization = %q, want it stripped", got)
	}
	if got := headers.Get("Proxy-Connection"); got != "" {
		t.Errorf("upstream saw Proxy-Connection = %q, want it stripped", got)
	}
	if got := headers.Get("X-Keep"); got != "me" {
		t.Errorf("upstream saw X-Keep = %q, want the request's own headers forwarded untouched", got)
	}
}

// TestNewGitHubProxyWiresPlainForwardEscapeHatch pins the operator opt-in: a
// deployment that genuinely egresses to a private network over plain HTTP can
// turn the guard off, and nothing else can.
func TestNewGitHubProxyWiresPlainForwardEscapeHatch(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Setenv(plainForwardAllowPrivateEnv, "")
	guarded, err := NewGitHubProxyEphemeral(logger, "hivecommons", []string{"hive"})
	if err != nil {
		t.Fatalf("NewGitHubProxyEphemeral: %v", err)
	}
	if guarded.allowPrivateForward {
		t.Error("the plain-HTTP destination guard must be on when the opt-in is unset")
	}
	if guarded.plainForwardTransport() != http.RoundTripper(guardedPlainForwardTransport) {
		t.Error("a guarded proxy must forward through the guarded transport")
	}

	t.Setenv(plainForwardAllowPrivateEnv, "true")
	lifted, err := NewGitHubProxyEphemeral(logger, "hivecommons", []string{"hive"})
	if err != nil {
		t.Fatalf("NewGitHubProxyEphemeral: %v", err)
	}
	if !lifted.allowPrivateForward {
		t.Errorf("%s=true must lift the guard", plainForwardAllowPrivateEnv)
	}
	if lifted.plainForwardTransport() != http.RoundTripper(unguardedPlainForwardTransport) {
		t.Error("a proxy with the guard lifted must forward through the unguarded transport")
	}

	t.Setenv(plainForwardAllowPrivateEnv, "yes")
	fuzzy, err := NewGitHubProxyEphemeral(logger, "hivecommons", []string{"hive"})
	if err != nil {
		t.Fatalf("NewGitHubProxyEphemeral: %v", err)
	}
	if fuzzy.allowPrivateForward {
		t.Errorf("only the exact string \"true\" may lift the guard, not %q", "yes")
	}
}

// TestPlainForwardTransportIgnoresProxyEnvironment pins that the plain-forward
// transports dial the named destination directly, so the dial-time check never
// evaluates an upstream proxy's address.
func TestPlainForwardTransportIgnoresProxyEnvironment(t *testing.T) {
	for _, guard := range []bool{true, false} {
		if newPlainForwardTransport(guard, nil).Proxy != nil {
			t.Errorf("newPlainForwardTransport(%v, nil).Proxy is set, want nil", guard)
		}
	}

	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer internal.Close()

	req, err := http.NewRequest(http.MethodGet, internal.URL+"/secret", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp := plainForwardRoundTrip(t, newTestProxy(), req)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for a loopback destination", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), plainForwardReasonLoopback) {
		t.Errorf("body = %q, want the refused address class named", string(body))
	}
}

// TestNonRoutableRangesRefusedAcrossAllEgressPaths pins #29160: benchmark,
// reserved, broadcast, and documentation addresses are refused across plain
// forward, direct CONNECT, transparent-TLS SNI, and chained-leg literal IP and
// resolved hostname lookups, while globally routable counterparts stay allowed.
func TestNonRoutableRangesRefusedAcrossAllEgressPaths(t *testing.T) {
	cases := []struct {
		host   string
		reason string
	}{
		{"198.18.0.1", plainForwardReasonBenchmark},
		{"240.0.0.1", plainForwardReasonReserved},
		{"255.255.255.255", plainForwardReasonBroadcast},
		{"192.0.2.1", plainForwardReasonDocumentation},
		{"2001:db8::1", plainForwardReasonDocumentation},
	}

	p := newTestProxy()
	p.proxyAdvisoryOK = true

	for _, tc := range cases {
		target := net.JoinHostPort(tc.host, "80")

		// Plain-forward path.
		req, err := http.NewRequest(http.MethodGet, "http://"+target+"/probe", nil)
		if err != nil {
			t.Fatalf("new plain request for %s: %v", target, err)
		}
		resp := plainForwardRoundTrip(t, p, req)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("plain forward %s: status = %d, want 403", target, resp.StatusCode)
		}
		body, _ := io.ReadAll(resp.Body)
		if !strings.Contains(string(body), tc.reason) {
			t.Errorf("plain forward %s: body = %q, want reason %q", target, body, tc.reason)
		}

		// Direct CONNECT path.
		cResp := connectRoundTrip(t, p, target)
		if cResp.StatusCode != http.StatusForbidden {
			t.Fatalf("CONNECT %s: status = %d, want 403", target, cResp.StatusCode)
		}
		cBody, _ := io.ReadAll(cResp.Body)
		if !strings.Contains(string(cBody), tc.reason) {
			t.Errorf("CONNECT %s: body = %q, want reason %q", target, cBody, tc.reason)
		}

		// Transparent-TLS SNI passthrough path.
		_, err = p.dialTunnelUpstream(tc.host)
		var denied *plainForwardDenied
		if !errors.As(err, &denied) {
			t.Fatalf("dialTunnelUpstream(%s): err = %v, want *plainForwardDenied", tc.host, err)
		}
		if denied.reason != tc.reason {
			t.Errorf("dialTunnelUpstream(%s): reason = %q, want %q", tc.host, denied.reason, tc.reason)
		}
	}

	// Chained-leg literal IPs and resolved hostname answers.
	cp := startTestConnectProxy(t)
	chained := newChainedGuardedProxy(t, cp, map[string][]netip.Addr{
		"bench.example.test":     {netip.MustParseAddr("198.18.0.1")},
		"reserved.example.test":  {netip.MustParseAddr("240.0.0.1")},
		"broadcast.example.test": {netip.MustParseAddr("255.255.255.255")},
		"doc.example.test":       {netip.MustParseAddr("2001:db8::1")},
		"public.example.test":    {netip.MustParseAddr("198.20.0.1")},
	})
	chained.proxyAdvisoryOK = true

	for _, tc := range cases {
		target := net.JoinHostPort(tc.host, "443")
		resp := connectRoundTrip(t, chained, target)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("chained literal CONNECT %s: status = %d, want 403", target, resp.StatusCode)
		}
	}
	for _, host := range []string{"bench.example.test", "reserved.example.test", "broadcast.example.test", "doc.example.test"} {
		resp := connectRoundTrip(t, chained, host+":443")
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("chained resolved CONNECT %s: status = %d, want 403", host, resp.StatusCode)
		}
	}
	if cp.targets.Load() != 0 {
		t.Fatalf("upstream proxy saw %d CONNECTs, want 0", cp.targets.Load())
	}

	// Benign globally-routable hostname resolves cleanly on the chained guard.
	if reason, fromRes := chained.chainedDestinationClass("public.example.test:443", chained.chainedResolve); reason != "" || !fromRes {
		t.Errorf("chainedDestinationClass(public.example.test) = (%q, %v), want (\"\", true)", reason, fromRes)
	}
}

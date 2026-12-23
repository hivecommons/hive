package proxy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestUpstreamDialTimeoutConstant(t *testing.T) {
	if upstreamDialTimeout != 15*time.Second {
		t.Fatalf("upstreamDialTimeout = %v, want 15s", upstreamDialTimeout)
	}
	if got := markDialer(upstreamDialTimeout).Timeout; got != upstreamDialTimeout {
		t.Fatalf("markDialer(upstreamDialTimeout).Timeout = %v, want %v", got, upstreamDialTimeout)
	}
}

// readGitHubProxySource returns the concatenated source of the non-test
// github_proxy*.go files, so source-level invariants hold across the files
// GitHubProxy is split into.
func readGitHubProxySource(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	paths, err := filepath.Glob(filepath.Join(filepath.Dir(file), "github_proxy*.go"))
	if err != nil {
		t.Fatalf("glob github_proxy*.go: %v", err)
	}
	chain, err := filepath.Glob(filepath.Join(filepath.Dir(file), "upstream_chain.go"))
	if err != nil {
		t.Fatalf("glob upstream_chain.go: %v", err)
	}
	paths = append(paths, chain...)
	var sb strings.Builder
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", filepath.Base(path), err)
		}
		sb.Write(body)
		sb.WriteString("\n")
	}
	if sb.Len() == 0 {
		t.Fatal("no github_proxy*.go source files found")
	}
	return sb.String()
}

func TestAllTLSUpstreamDialsAreBound(t *testing.T) {
	text := readGitHubProxySource(t)
	if got := strings.Count(text, "copilot sniff: client hung up before TLS handshake"); got != 1 {
		t.Fatalf("copilot sniff handshake hangup demotion sites = %d, want 1", got)
	}
	// Both direct and chained dials and the TLS handshake share the timeout.
	for _, want := range []string{
		"context.WithTimeout(parent, timeout)",
		"markDialer(timeout).DialContext",
		`dial(ctx, "tcp", hostport)`,
		"upstreamproxy.Dial(ctx, dial, proxyURL, hostport)",
		"tlsConn.HandshakeContext(ctx)",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("upstream TLS dial must be bounded; missing %s", want)
		}
	}
	const wantBoundTLSUpstreamDials = 3
	if got := strings.Count(text, "upstreamDialTimeout)"); got < wantBoundTLSUpstreamDials {
		t.Fatalf("dialUpstreamTLS callers passing upstreamDialTimeout = %d, want >= %d", got, wantBoundTLSUpstreamDials)
	}
	for _, want := range []string{
		`p.logger.Error("transparent proxy upstream dial failed"`,
		`p.logger.Error("proxy upstream dial failed"`,
		`p.logger.Error("copilot sniff: upstream dial failed"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("timeout/dial failures must be observable; missing log site %s", want)
		}
	}
}

func TestAllClientTLSHandshakesAreBound(t *testing.T) {
	text := readGitHubProxySource(t)
	if clientTLSHandshakeTimeout != upstreamDialTimeout {
		t.Fatalf("clientTLSHandshakeTimeout = %v, want upstreamDialTimeout %v", clientTLSHandshakeTimeout, upstreamDialTimeout)
	}
	const wantClientTLSHandshakes = 4
	if got := strings.Count(text, ".Handshake()"); got != wantClientTLSHandshakes {
		t.Fatalf("client TLS handshakes = %d, want %d", got, wantClientTLSHandshakes)
	}
	if got := strings.Count(text, "SetDeadline(time.Now().Add(clientTLSHandshakeTimeout))"); got != wantClientTLSHandshakes {
		t.Fatalf("bounded client TLS handshakes = %d, want %d", got, wantClientTLSHandshakes)
	}
	if got := strings.Count(text, "isClientHangup(handshakeErr)"); got < 2 {
		t.Fatalf("transparent and direct handshakes must demote client hangups; isClientHangup sites = %d", got)
	}
	for _, want := range []string{
		`p.logger.Warn("transparent proxy TLS handshake failed"`,
		`p.logger.Warn("proxy client TLS handshake failed"`,
		`p.logger.Warn("inference reroute: TLS handshake failed"`,
		`p.logger.Warn("copilot sniff: client TLS handshake failed"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("client TLS handshake failures must be observable; missing log site %s", want)
		}
	}
}

func TestHTTPRelayDeadlinesAreBoundAndObservable(t *testing.T) {
	text := readGitHubProxySource(t)
	if !strings.Contains(text, "upstream.SetWriteDeadline(time.Now().Add(httpWriteTimeout))") {
		t.Fatal("request relays must bound upstream writes with httpWriteTimeout")
	}
	if !strings.Contains(text, "client.SetWriteDeadline(time.Now().Add(httpWriteTimeout))") {
		t.Fatal("response relays must bound client writes with httpWriteTimeout")
	}
	if !strings.Contains(text, "upstream.SetReadDeadline(time.Now().Add(httpReadTimeout))") {
		t.Fatal("response-header reads must be bounded with httpReadTimeout")
	}
	if !strings.Contains(text, "client.SetReadDeadline(time.Now().Add(httpReadTimeout))") {
		t.Fatal("client request reads must be bounded with httpReadTimeout")
	}
	for _, want := range []string{
		`p.logTimeout("proxy request relay timed out"`,
		`p.logTimeout("proxy upstream response read timed out"`,
		`p.logTimeout("proxy response relay timed out"`,
		`p.logTimeout("copilot sniff: request relay timed out"`,
		`p.logTimeout("copilot sniff: upstream response read timed out"`,
		`p.logTimeout("copilot sniff: response relay timed out"`,
		`p.logTimeout("inference reroute: client request read timed out"`,
		`p.logClientRead("copilot sniff: client request read timed out"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("deadline failures must be observable; missing log site %s", want)
		}
	}
}

func TestIsClientHangup(t *testing.T) {
	for _, err := range []error{io.EOF, io.ErrUnexpectedEOF, syscall.ECONNRESET, os.ErrDeadlineExceeded, net.ErrClosed} {
		if !isClientHangup(err) {
			t.Fatalf("isClientHangup(%v) = false, want true", err)
		}
	}
	if !isClientHangup(&net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}) {
		t.Fatal("net.Error timeouts must count as client hangups")
	}
	if isClientHangup(errors.New("tls: failed to verify certificate")) {
		t.Fatal("certificate errors must stay WARN")
	}
}

func TestLogTimeoutBoundsWarnBursts(t *testing.T) {
	var buf bytes.Buffer
	p := &GitHubProxy{logger: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	const msg = "copilot sniff: upstream response read timed out"
	err := &net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}
	for i := 0; i < 24; i++ {
		p.logTimeout(msg, err, "agent", "a")
	}
	if got := strings.Count(buf.String(), "level=WARN"); got != 1 {
		t.Fatalf("WARN lines = %d, want 1", got)
	}
	if got := strings.Count(buf.String(), msg); got != 24 {
		t.Fatalf("timeouts must stay observable; lines = %d, want 24", got)
	}
}

func TestLogTimeoutNonTimeoutDoesNotConsumeWarnWindow(t *testing.T) {
	var buf bytes.Buffer
	p := &GitHubProxy{logger: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	const msg = "copilot sniff: upstream response read timed out"
	p.logTimeout(msg, io.EOF, "agent", "a")
	if buf.Len() != 0 {
		t.Fatalf("non-timeout error must log nothing, got %q", buf.String())
	}
	p.logTimeout(msg, &net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}, "agent", "a")
	if got := strings.Count(buf.String(), "level=WARN"); got != 1 {
		t.Fatalf("first real timeout after a hangup must WARN; WARN lines = %d, want 1", got)
	}
}

func TestLogTimeoutWarnWindowReArmsPerMessage(t *testing.T) {
	var buf bytes.Buffer
	p := &GitHubProxy{logger: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	const (
		readMsg  = "copilot sniff: upstream response read timed out"
		relayMsg = "copilot sniff: response relay timed out"
	)
	err := &net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}

	// Inside the window the second message is independent: a WARN for one
	// timeout site must not swallow the first WARN of another.
	p.logTimeout(readMsg, err, "agent", "a")
	p.logTimeout(relayMsg, err, "agent", "a")
	if got := strings.Count(buf.String(), "level=WARN"); got != 2 {
		t.Fatalf("distinct messages inside the window WARN lines = %d, want 2", got)
	}

	// Age only readMsg past the window: it WARNs again while relayMsg,
	// still inside its window, stays at DEBUG.
	buf.Reset()
	p.timeoutWarnMu.Lock()
	p.timeoutWarnAt[readMsg] = time.Now().Add(-timeoutWarnWindow - time.Second)
	p.timeoutWarnMu.Unlock()
	p.logTimeout(readMsg, err, "agent", "a")
	p.logTimeout(relayMsg, err, "agent", "a")
	out := buf.String()
	if got := strings.Count(out, "level=WARN"); got != 1 {
		t.Fatalf("after the window elapsed WARN lines = %d, want 1:\n%s", got, out)
	}
	if !strings.Contains(out, "level=WARN msg=\""+readMsg+"\"") {
		t.Fatalf("the re-armed WARN must be the aged message:\n%s", out)
	}
	if !strings.Contains(out, "level=DEBUG msg=\""+relayMsg+"\"") {
		t.Fatalf("the message still inside its window must stay DEBUG:\n%s", out)
	}

	// Re-arming stamps a fresh window start, so the next repeat is DEBUG again.
	buf.Reset()
	p.logTimeout(readMsg, err, "agent", "a")
	if strings.Contains(buf.String(), "level=WARN") {
		t.Fatalf("repeat right after re-arm must be DEBUG:\n%s", buf.String())
	}
}

// TestLogPlainForwardFailedLevels pins #22296: an agent probing an in-cluster
// URL that does not resolve on this cluster must not WARN (and so feed the
// proxy_plain_forward_failed self-report) on every attempt.
func TestLogPlainForwardFailedLevels(t *testing.T) {
	u := &url.URL{Scheme: "http", Host: "kagenti-controller.kagenti-system.svc.cluster.local:8083", Path: "/api/health"}
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"no such host", &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: u.Hostname(), Server: "172.30.0.10:53", IsNotFound: true}}, "level=DEBUG"},
		{"dns timeout", &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "i/o timeout", Name: u.Hostname(), IsTimeout: true}}, "level=WARN"},
		{"refused", errors.New("connection refused"), "level=WARN"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			p := &GitHubProxy{logger: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))}
			p.logPlainForwardFailed("architect", u, tc.err)
			if !strings.Contains(buf.String(), tc.want) || !strings.Contains(buf.String(), "proxy: plain HTTP forward failed") {
				t.Errorf("want %s, got %q", tc.want, buf.String())
			}
		})
	}
}

func TestLogConnectDialFailedLevels(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"no such host", &net.OpError{Op: "dial", Err: &net.DNSError{Err: "no such host", Name: "prom.example.com", IsNotFound: true}}, "level=DEBUG"},
		{"refused", errors.New("connection refused"), "level=WARN"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			p := &GitHubProxy{logger: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))}
			p.logConnectDialFailed("prom.example.com:9090", tc.err)
			if !strings.Contains(buf.String(), tc.want) {
				t.Errorf("want %s, got %q", tc.want, buf.String())
			}
		})
	}
}

// TestLogConnectDialFailedTimeoutThrottled pins #22772: repeated dial timeouts
// to one host log one WARN per window.
func TestLogConnectDialFailedTimeoutThrottled(t *testing.T) {
	var buf bytes.Buffer
	p := &GitHubProxy{logger: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	err := &net.OpError{Op: "dial", Err: errors.New("i/o timeout")}
	for i := 0; i < 5; i++ {
		p.logConnectDialFailed("api.anthropic.com:443", err)
	}
	if n := strings.Count(buf.String(), "level=WARN"); n != 1 {
		t.Errorf("want 1 WARN, got %d: %q", n, buf.String())
	}
}

// TestLogConnectDialFailedTimeoutThrottledAcrossHosts pins #26274: a spoke
// whose outbound path is down times out on every host an agent CLI dials, so
// the throttle spans hosts; a per-host key let five WARNs through in one
// window and filed a fleet self-report for a network outage.
func TestLogConnectDialFailedTimeoutThrottledAcrossHosts(t *testing.T) {
	var buf bytes.Buffer
	p := &GitHubProxy{logger: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	err := &net.OpError{Op: "dial", Err: errors.New("i/o timeout")}
	hosts := []string{"chatgpt.com:443", "ab.chatgpt.com:443", "api.openai.com:443", "auth.openai.com:443", "api.anthropic.com:443"}
	for _, h := range hosts {
		p.logConnectDialFailed(h, err)
	}
	if n := strings.Count(buf.String(), "level=WARN"); n != 1 {
		t.Errorf("want 1 WARN across %d hosts, got %d: %q", len(hosts), n, buf.String())
	}
	if n := strings.Count(buf.String(), "level=DEBUG"); n != len(hosts)-1 {
		t.Errorf("want %d DEBUG lines, got %d: %q", len(hosts)-1, n, buf.String())
	}
	// A non-timeout failure is not throttled: a refused dial still warns.
	buf.Reset()
	p.logConnectDialFailed("chatgpt.com:443", errors.New("connection refused"))
	if !strings.Contains(buf.String(), "level=WARN") {
		t.Errorf("refused dial must still WARN inside the timeout window, got %q", buf.String())
	}
}

// TestAllowTimeoutWarnPrunesExpiredKeys pins #22774: inserting a fresh key drops
// entries whose window has elapsed, so the map keeps only live keys.
func TestAllowTimeoutWarnPrunesExpiredKeys(t *testing.T) {
	p := &GitHubProxy{}
	if !p.allowTimeoutWarn("fresh") {
		t.Fatal("first use of a key must WARN")
	}
	stale := "stale-key"
	p.timeoutWarnAt[stale] = time.Now().Add(-timeoutWarnWindow - time.Second)
	live := "live-key"
	p.timeoutWarnAt[live] = time.Now().Add(-timeoutWarnWindow + time.Minute)

	if !p.allowTimeoutWarn("another") {
		t.Fatal("first use of a key must WARN")
	}
	if _, ok := p.timeoutWarnAt[stale]; ok {
		t.Fatalf("expired key %q survived insertion: %v", stale, p.timeoutWarnAt)
	}
	if _, ok := p.timeoutWarnAt[live]; !ok {
		t.Fatalf("key still inside its window was pruned: %v", p.timeoutWarnAt)
	}
	if len(p.timeoutWarnAt) != 3 {
		t.Fatalf("map has %d entries, want 3 (fresh, live, another): %v", len(p.timeoutWarnAt), p.timeoutWarnAt)
	}
}

// TestAllowTimeoutWarnCapsClientSuppliedKeys pins #22774: CONNECT hosts are
// agent-chosen, so a flood of distinct hosts must not grow the map past
// timeoutWarnMaxKeys; the oldest entry is evicted.
func TestAllowTimeoutWarnCapsClientSuppliedKeys(t *testing.T) {
	p := &GitHubProxy{timeoutWarnAt: make(map[string]time.Time)}
	base := time.Now().Add(-time.Minute)
	for i := 0; i < timeoutWarnMaxKeys; i++ {
		p.timeoutWarnAt[fmt.Sprintf("host-%d.example:443", i)] = base.Add(time.Duration(i) * time.Second)
	}
	oldest := "host-0.example:443"

	if !p.allowTimeoutWarn("new.example:443") {
		t.Fatal("a fresh key at capacity must still WARN")
	}
	if len(p.timeoutWarnAt) != timeoutWarnMaxKeys {
		t.Fatalf("map has %d entries, want %d", len(p.timeoutWarnAt), timeoutWarnMaxKeys)
	}
	if _, ok := p.timeoutWarnAt[oldest]; ok {
		t.Fatalf("oldest entry %q was not evicted at capacity", oldest)
	}
	if _, ok := p.timeoutWarnAt["new.example:443"]; !ok {
		t.Fatal("new key missing after eviction")
	}
}

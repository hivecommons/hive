package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/upstreamproxy"
)

func relayKeyFrom(t *testing.T, user string) string {
	t.Helper()
	_, key, ok := strings.Cut(user, ":")
	if !ok {
		t.Fatalf("no key in %q", user)
	}
	return key
}

func authReq(user string) *http.Request {
	req, _ := http.NewRequest(http.MethodConnect, "https://api.github.com:443", nil)
	req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user)))
	return req
}

func TestSandboxReadKeysSurviveRestart(t *testing.T) {
	h := newRelayHarness(t, func() (string, error) { return testReadToken, nil })
	path := filepath.Join(t.TempDir(), "state", "keys.json")
	opts := SandboxReadRelayOptions{Endpoint: "https://" + relayTestHost + ":18445", KeyStorePath: path}
	before, err := NewSandboxReadRelay(h.relay.p, opts)
	if err != nil {
		t.Fatal(err)
	}
	user, release := enrollScopedKey(t, before, "priv/a")
	proxyURL, _, relB, err := before.EnrollScoped("other", []string{"priv/b"})
	if err != nil {
		t.Fatal(err)
	}
	userB, _, _ := strings.Cut(strings.TrimPrefix(proxyURL, "https://"), "@")

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), relayKeyFrom(t, user)) {
		t.Fatal("the persisted file holds a raw relay key, not only its digest")
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != sandboxReadKeyFileMode {
		t.Fatalf("key file mode = %v, want 0600", fi.Mode().Perm())
	}

	after, err := NewSandboxReadRelay(h.relay.p, opts) // the restarted hive
	if err != nil {
		t.Fatal(err)
	}
	kick, ok := after.authenticate(authReq(user))
	if !ok || kick.agent != "deps" || !kick.scoped || !kick.scope["priv/a"] || kick.scope["priv/b"] {
		t.Fatalf("restored kick = %+v ok=%v, want agent deps scoped to priv/a", kick, ok)
	}
	if _, ok := after.authenticate(authReq(userB)); !ok {
		t.Fatal("second kick was not restored")
	}

	release() // a released key stays revoked across the next restart
	relB()
	again, err := NewSandboxReadRelay(h.relay.p, opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := again.authenticate(authReq(user)); ok {
		t.Fatal("a released key was restored")
	}
}

func TestSandboxReadKeysExpireAndCorruptFileIsIgnored(t *testing.T) {
	h := newRelayHarness(t, func() (string, error) { return testReadToken, nil })
	path := filepath.Join(t.TempDir(), "keys.json")
	opts := SandboxReadRelayOptions{Endpoint: "https://" + relayTestHost + ":18445", KeyStorePath: path}
	old, err := NewSandboxReadRelay(h.relay.p, opts)
	if err != nil {
		t.Fatal(err)
	}
	old.now = func() time.Time { return time.Now().Add(-2 * sandboxReadKeyMaxAge) }
	user, _ := enrollScopedKey(t, old, "priv/a")
	fresh, err := NewSandboxReadRelay(h.relay.p, opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := fresh.authenticate(authReq(user)); ok {
		t.Fatal("an expired record was restored")
	}

	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSandboxReadRelay(h.relay.p, opts); err != nil {
		t.Fatalf("a corrupt key file must not stop the relay: %v", err)
	}
}

// revocableETagUpstream answers with an ETag and 304 to a matching If-None-Match, and
// reports each path's request count and whether a validator was sent.
func revocableETagUpstream(h *relayHarness, revoked *atomic.Bool) {
	h.relay.dial = func(host string) (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			defer func() { _ = server.Close() }()
			br := bufio.NewReader(server)
			for {
				req, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				h.mu.Lock()
				h.upstream = append(h.upstream, req)
				h.mu.Unlock()
				status, body := http.StatusOK, `{"ok":true}`
				hdr := make(http.Header)
				switch p := req.URL.Path; {
				case p == "/repos/pub/r":
					body = `{"private":false,"full_name":"pub/r"}`
				case p == "/repos/priv/a":
					body = `{"private":true,"full_name":"priv/a"}`
				default:
					hdr.Set("ETag", `"v1"`)
					if req.Header.Get("If-None-Match") == `"v1"` {
						status, body = http.StatusNotModified, ""
					}
					if revoked.Load() && strings.HasPrefix(p, "/repos/priv/a/") {
						status, body = http.StatusNotFound, `{"message":"Not Found"}`
					}
				}
				resp := &http.Response{StatusCode: status, ProtoMajor: 1, ProtoMinor: 1, Header: hdr, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: req}
				if err := resp.Write(server); err != nil {
					return
				}
			}
		}()
		return client, nil
	}
}

func countPath(h *relayHarness, path string) int {
	n := 0
	for _, r := range h.seen() {
		if r.URL.Path == path {
			n++
		}
	}
	return n
}

func countConditional(h *relayHarness, path string) int {
	n := 0
	for _, r := range h.seen() {
		if r.URL.Path == path && r.Header.Get("If-None-Match") != "" {
			n++
		}
	}
	return n
}

func TestSandboxReadPrivateCacheIsRevalidatedPublicIsNot(t *testing.T) {
	h := newRelayHarness(t, func() (string, error) { return testReadToken, nil })
	var revoked atomic.Bool
	revocableETagUpstream(h, &revoked)
	user, release := enrollScopedKey(t, h.relay, "priv/a")
	defer release()
	tc, _ := h.connect(t, user, "api.github.com:443")

	for i := 0; i < 3; i++ {
		if resp := roundTrip(t, tc, "GET", "api.github.com", "/repos/pub/r/issues/1", nil); resp.StatusCode != 200 {
			t.Fatalf("public read = %d", resp.StatusCode)
		}
	}
	if n := countPath(h, "/repos/pub/r/issues/1"); n != 1 {
		t.Fatalf("public repo reached GitHub %d times, want 1 (fresh cache hits)", n)
	}

	if resp := roundTrip(t, tc, "GET", "api.github.com", "/repos/priv/a/issues/1", nil); resp.StatusCode != 200 {
		t.Fatalf("private in-scope read = %d", resp.StatusCode)
	}
	const privItem = "/repos/priv/a/issues/1"
	if n := countPath(h, privItem); n != 1 {
		t.Fatalf("first private read reached GitHub %d times, want 1", n)
	}
	resp := roundTrip(t, tc, "GET", "api.github.com", privItem, nil)
	if resp.StatusCode != 200 || resp.Header.Get(sandboxReadCacheHeader) != "revalidated" {
		t.Fatalf("private repeat = %d cache=%q, want 200 served from a 304 (revalidated)", resp.StatusCode, resp.Header.Get(sandboxReadCacheHeader))
	}
	if n := countPath(h, privItem); n != 2 {
		t.Fatalf("private item reached GitHub %d times, want 2 (every read revalidates)", n)
	}
	if n := countConditional(h, privItem); n != 1 {
		t.Fatalf("%d of the private reads carried If-None-Match, want exactly the second", n)
	}

	// A Job scoped to another repository is refused both times and never
	// causes a request for the item.
	otherUser, otherRelease := enrollScopedKey(t, h.relay, "priv/b")
	defer otherRelease()
	for i := 0; i < 2; i++ {
		// A refusal closes the tunnel, so each read opens its own.
		otherConn, _ := h.connect(t, otherUser, "api.github.com:443")
		if r := roundTrip(t, otherConn, "GET", "api.github.com", privItem, nil); r.StatusCode != http.StatusForbidden {
			t.Fatalf("other-scope read %d = %d, want 403", i+1, r.StatusCode)
		}
	}
	if n := countPath(h, privItem); n != 2 {
		t.Fatalf("other-scope Job caused upstream hits on the item: %d, want still 2", n)
	}

	revoked.Store(true) // access removed upstream inside the 30s freshness window
	resp = roundTrip(t, tc, "GET", "api.github.com", "/repos/priv/a/issues/1", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("after revocation got %d, want 404 from GitHub, not a cached copy", resp.StatusCode)
	}
}

func TestSandboxReadSearchRefusalPointsAtFallback(t *testing.T) {
	h := newRelayHarness(t, func() (string, error) { return testReadToken, nil })
	scopeUpstream(h)
	user, release := enrollScopedKey(t, h.relay, "priv/a")
	defer release()
	tc, _ := h.connect(t, user, "api.github.com:443")
	resp := roundTrip(t, tc, "GET", "api.github.com", "/search/issues?q=token", nil)
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "gh api repos/OWNER/REPO/issues") || strings.Contains(string(body), "gh issue list") {
		t.Fatalf("search = %d %q, want 403 naming the REST issue list fallback", resp.StatusCode, body)
	}
}

func TestSandboxReadChainedTunnelResolvesAndRefusesPrivateNames(t *testing.T) {
	h := newRelayHarness(t, func() (string, error) { return testReadToken, nil })
	cp := startTestConnectProxy(t)
	sel, err := upstreamproxy.New("http://"+cp.ln.Addr().String(), nil, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	p := h.relay.p
	p.SetUpstreamProxy(sel)
	p.allowPrivateForward = false

	answers := map[string][]netip.Addr{
		"internal.corp.test": {netip.MustParseAddr("10.1.2.3")},
		"mixed.example.test": {netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("169.254.169.254")},
		"pypi.example.test":  {netip.MustParseAddr("93.184.216.34")},
	}
	h.relay.resolve = func(_ context.Context, host string) ([]netip.Addr, error) {
		if a, ok := answers[host]; ok {
			return a, nil
		}
		return nil, errors.New("no such host")
	}
	for host, wantErr := range map[string]bool{
		"internal.corp.test": true,  // private DNS name the proxy would resolve
		"mixed.example.test": true,  // any private answer refuses
		"unknown.test":       true,  // unresolvable here: fail closed
		"10.9.9.9":           true,  // literal
		"pypi.example.test":  false, // public
	} {
		if err := h.relay.guardChainedDestination(host); (err != nil) != wantErr {
			t.Errorf("guard(%s) err = %v, want error=%v", host, err, wantErr)
		}
	}
	p.allowPrivateForward = true
	if err := h.relay.guardChainedDestination("internal.corp.test"); err != nil {
		t.Errorf("guard with private forwarding allowed = %v, want nil", err)
	}
}

// Python urllib and http.client cannot do TLS to a proxy: they send a plain
// "CONNECT host:443 HTTP/1.0" (with Proxy-Authorization) and then run TLS to
// the origin inside the tunnel, with "Connection: close" on the request.
func TestSandboxReadRelayServesPythonStylePlainConnect(t *testing.T) {
	h := newRelayHarness(t, func() (string, error) { return testReadToken, nil })
	user, release := enrollKey(t, h.relay, "deps")
	defer release()

	raw, err := net.DialTimeout("tcp", h.addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	_ = raw.SetDeadline(time.Now().Add(10 * time.Second))
	auth := base64.StdEncoding.EncodeToString([]byte(user))
	if _, err := io.WriteString(raw, "CONNECT api.github.com:443 HTTP/1.0\r\nProxy-Authorization: Basic "+auth+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(raw)
	cresp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil || cresp.StatusCode != http.StatusOK {
		t.Fatalf("plain CONNECT = %v, %v", cresp, err)
	}
	tc := tls.Client(&bufferedClientConn{Conn: raw, br: br}, &tls.Config{RootCAs: h.pool, ServerName: "api.github.com"})
	if err := tc.Handshake(); err != nil {
		t.Fatalf("TLS to the origin through a plain CONNECT: %v", err)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://api.github.com/repos/o/r/tags", nil)
	req.Header.Set("User-Agent", "Python-urllib/3.12")
	req.Header.Set("Connection", "close")
	if err := req.Write(tc); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(tc), req)
	if err != nil {
		t.Fatalf("no response to the urllib-style GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET status = %d, want 200", resp.StatusCode)
	}
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatal(err)
	}
	if got := h.seen(); len(got) != 1 || got[0].Header.Get("Authorization") == "" {
		t.Fatalf("upstream requests = %d, want 1 with the relay's read credential", len(got))
	}

	// A plain CONNECT without a live key is refused like a TLS one.
	raw2, err := net.DialTimeout("tcp", h.addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer raw2.Close()
	_ = raw2.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = io.WriteString(raw2, "CONNECT api.github.com:443 HTTP/1.0\r\n\r\n")
	r2, err := http.ReadResponse(bufio.NewReader(raw2), &http.Request{Method: http.MethodConnect})
	if err != nil || r2.StatusCode != http.StatusProxyAuthRequired {
		t.Fatalf("unauthenticated plain CONNECT = %v, %v; want 407", r2, err)
	}
}

type bufferedClientConn struct {
	net.Conn
	br *bufio.Reader
}

func (b *bufferedClientConn) Read(p []byte) (int, error) { return b.br.Read(p) }

package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/upstreamproxy"
)

// gheRetryHarness is a GHE server behind a CONNECT chain that can be made
// unreachable, with a retry timer the test fires by hand.
type gheRetryHarness struct {
	p         *GitHubProxy
	reachable atomic.Bool
	ca        []byte
	caPath    string
	delays    chan time.Duration
	tick      chan time.Time
}

func newGHERetryHarness(t *testing.T) *gheRetryHarness {
	t.Helper()
	t.Setenv("HIVE_PROXY_GHE_HOSTS", "")
	t.Setenv("HIVE_PROXY_LANE_GITHUB_TUNNEL", "")
	RegisterGitHubHost(gheGuardTestHost)
	t.Cleanup(func() { unregisterGitHubHost(gheGuardTestHost) })
	cert, ca := gheTestCertificate(t, gheGuardTestHost)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	t.Cleanup(server.Close)
	h := &gheRetryHarness{ca: ca, delays: make(chan time.Duration, 16), tick: make(chan time.Time)}
	chain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h.reachable.Load() {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		up, err := net.Dial("tcp", server.Listener.Addr().String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		client, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			_ = up.Close()
			return
		}
		_, _ = io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() { _, _ = io.Copy(up, client); _ = up.Close() }()
		_, _ = io.Copy(client, up)
		_ = client.Close()
	}))
	t.Cleanup(chain.Close)
	sel, err := upstreamproxy.New(chain.URL, nil, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	h.caPath = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(h.caPath, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	h.p = newTestProxy()
	h.p.SetUpstreamProxy(sel)
	h.p.gheAfter = func(d time.Duration) <-chan time.Time {
		h.delays <- d
		return h.tick
	}
	return h
}

func (h *gheRetryHarness) setBundle(t *testing.T, path string) {
	t.Helper()
	data, err := json.Marshal(map[string]string{gheGuardTestHost: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HIVE_PROXY_GHE_CA_BUNDLES", string(data))
}

func (h *gheRetryHarness) status(t *testing.T) GHEHostStatus {
	t.Helper()
	st := h.p.GHEHostStatuses()
	if len(st) != 1 {
		t.Fatalf("statuses = %v, want one", st)
	}
	return st[0]
}

func TestGHEUnreachableAtBootDeniesThenGuardsWithoutRestart(t *testing.T) {
	t.Setenv(gheRetryInitialEnv, "1s")
	t.Setenv(gheRetryMaxEnv, "4s")
	h := newGHERetryHarness(t)
	h.setBundle(t, h.caPath)
	h.p.checkGHEHosts()

	if st := h.status(t); st.State != GHETrustFailed || st.LastError == "" {
		t.Fatalf("status = %+v, want failed with error", st)
	}
	reason := h.p.gheRefusal(gheGuardTestHost, "scanner")
	if !strings.Contains(reason, "not yet validated") || !strings.Contains(reason, gheCABundlesEnv) {
		t.Fatalf("refusal = %q", reason)
	}
	if h.p.gheRefusal(gheGuardTestHost, internalCallerName) != "" {
		t.Fatal("hive control plane lost its tunnel")
	}
	if h.p.lanePushGuardOnly(gheGuardTestHost, "scanner") {
		t.Fatal("guard enabled before validation")
	}
	if health := h.p.GatewayHealth(); len(health) != 1 || health[0].ErrorClass != "ghe_trust_failed" {
		t.Fatalf("health = %+v", health)
	}

	ctx, cancel := contextWithCancel(t)
	defer cancel()
	h.p.watchGHETrust(ctx)
	wantDelays := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 4 * time.Second}
	for i, want := range wantDelays {
		if got := <-h.delays; got != want {
			t.Fatalf("retry %d delay = %v, want %v", i, got, want)
		}
		if i == len(wantDelays)-1 {
			h.reachable.Store(true)
		}
		h.tick <- time.Now()
	}
	h.p.gheWG.Wait()

	if st := h.status(t); st.State != GHETrustValidated || st.LastError != "" {
		t.Fatalf("status = %+v, want validated", st)
	}
	if reason := h.p.gheRefusal(gheGuardTestHost, "scanner"); reason != "" {
		t.Fatalf("still refused: %s", reason)
	}
	if !h.p.lanePushGuardOnly(gheGuardTestHost, "scanner") {
		t.Fatal("guard not enabled after validation")
	}
	if len(h.p.GatewayHealth()) != 0 {
		t.Fatal("validated host still reported unhealthy")
	}
}

func TestGHEBadCAStaysDeniedWithError(t *testing.T) {
	h := newGHERetryHarness(t)
	h.reachable.Store(true)
	_, other := gheTestCertificate(t, gheGuardTestHost)
	bad := filepath.Join(t.TempDir(), "bad.pem")
	if err := os.WriteFile(bad, other, 0o600); err != nil {
		t.Fatal(err)
	}
	h.setBundle(t, bad)
	h.p.checkGHEHosts()
	ctx, cancel := contextWithCancel(t)
	defer cancel()
	h.p.watchGHETrust(ctx)
	<-h.delays
	h.tick <- time.Now()
	<-h.delays
	st := h.status(t)
	if st.State != GHETrustFailed || st.Attempts < 2 || !strings.Contains(st.LastError, "TLS validation failed") {
		t.Fatalf("status = %+v", st)
	}
	if h.p.gheRefusal(gheGuardTestHost, "scanner") == "" {
		t.Fatal("bad CA host not denied")
	}
}

func TestGHEUnaffectedHosts(t *testing.T) {
	h := newGHERetryHarness(t)
	t.Setenv("HIVE_PROXY_GHE_CA_BUNDLES", "")
	h.p.checkGHEHosts()
	if h.p.gheRefusal(gheGuardTestHost, "scanner") != "" || h.p.gheRefusal("github.com", "scanner") != "" {
		t.Fatal("host without a bundle, or github.com, was denied")
	}
	if len(h.p.GHEHostStatuses()) != 0 {
		t.Fatal("untracked host reported")
	}
}

func TestGHEConnectToUnvalidatedHostIsRefused(t *testing.T) {
	h := newGHERetryHarness(t)
	h.setBundle(t, h.caPath)
	h.p.checkGHEHosts()
	server, client := net.Pipe()
	defer func() { _ = client.Close() }()
	req, err := http.NewRequest(http.MethodConnect, "http://"+gheGuardTestHost+":443", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = gheGuardTestHost + ":443"
	go func() {
		h.p.handleConnectDirect(server, req)
		_ = server.Close()
	}()
	resp, err := http.ReadResponse(bufio.NewReader(client), req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "not yet validated") {
		t.Fatalf("got %d %q", resp.StatusCode, body)
	}
}

func TestGHERetryStopsOnContextCancel(t *testing.T) {
	h := newGHERetryHarness(t)
	h.setBundle(t, h.caPath)
	h.p.checkGHEHosts()
	ctx, cancel := contextWithCancel(t)
	h.p.watchGHETrust(ctx)
	<-h.delays
	cancel()
	h.p.gheWG.Wait()
}

func contextWithCancel(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithCancel(context.Background())
}

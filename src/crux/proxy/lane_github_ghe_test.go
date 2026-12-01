package proxy

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// gheUpstream is a fake GHE host: an httptest TLS server whose certificate
// for host comes from its own private CA, with that CA written as a PEM
// bundle.
type gheUpstream struct {
	srv    *httptest.Server
	bundle string
	roots  *x509.CertPool

	mu   sync.Mutex
	seen []*http.Request
}

func newGHEUpstream(t *testing.T, host string) *gheUpstream {
	t.Helper()
	ca := newTestProxy()
	leaf, err := ca.forgeCert(host)
	if err != nil {
		t.Fatal(err)
	}
	u := &gheUpstream{roots: x509.NewCertPool()}
	u.roots.AddCert(ca.caX509)
	u.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		u.mu.Lock()
		u.seen = append(u.seen, r)
		u.mu.Unlock()
		_, _ = io.WriteString(w, "ok")
	}))
	u.srv.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}}
	u.srv.StartTLS()
	t.Cleanup(u.srv.Close)
	u.bundle = writePEMBundle(t, ca.caX509)
	return u
}

func writePEMBundle(t *testing.T, cert *x509.Certificate) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (u *gheUpstream) addr() string { return u.srv.Listener.Addr().String() }

func (u *gheUpstream) requests() []*http.Request {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]*http.Request(nil), u.seen...)
}

// gheProxy is a test proxy whose upstream TLS to host lands on u, through the
// production dial (so the per-host bundle is what verifies it).
func gheProxy(t *testing.T, u *gheUpstream) *GitHubProxy {
	t.Helper()
	p, _, _ := personPRProxy(personPRJSON, nil)
	p.proxyAdvisoryOK = true // no UID map in tests; accept the header identity
	p.gheCheckHostport = func(string) string { return u.addr() }
	p.interceptDial = func(_, serverName string, timeout time.Duration) (net.Conn, error) {
		return p.dialUpstreamTLS(u.addr(), serverName, timeout)
	}
	p.connectTunnelDial = func(string) (net.Conn, error) { return net.Dial("tcp", u.addr()) }
	return p
}

func TestParseGHECABundles(t *testing.T) {
	got, bad := parseGHECABundles(" GHE.example.com.=/etc/a.pem, ,ghe2.example.com = /etc/b.pem,nohost,=/x,h=")
	want := map[string]string{"ghe.example.com": "/etc/a.pem", "ghe2.example.com": "/etc/b.pem"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("bundles = %v, want %v", got, want)
	}
	if !reflect.DeepEqual(bad, []string{"nohost", "=/x", "h="}) {
		t.Errorf("malformed = %v", bad)
	}
}

// Only a registered GHE host whose bundle passes the TLS check is guarded.
// No bundle, the wrong CA, an unreadable bundle or the operator rollback keep
// the tunnel.
func TestGHEPushGuardBootCheck(t *testing.T) {
	const gheHost = "ghe.boot-check-test.example.com"
	RegisterGitHubHost(gheHost)
	defer unregisterGitHubHost(gheHost)
	u := newGHEUpstream(t, gheHost)

	none := gheProxy(t, u)
	none.checkGHEPushGuardHosts(nil)
	if none.lanePushGuardOnly(gheHost, "scanner") {
		t.Error("a GHE host without a bundle must keep the tunnel")
	}

	wrong := gheProxy(t, u)
	wrong.checkGHEPushGuardHosts(map[string]string{gheHost: writePEMBundle(t, newTestProxy().caX509)})
	if wrong.lanePushGuardOnly(gheHost, "scanner") || wrong.upstreamRoots(gheHost) != nil {
		t.Error("a GHE host that fails the handshake must keep the tunnel")
	}

	missing := gheProxy(t, u)
	missing.checkGHEPushGuardHosts(map[string]string{gheHost: filepath.Join(t.TempDir(), "absent.pem")})
	if missing.lanePushGuardOnly(gheHost, "scanner") {
		t.Error("a GHE host with an unreadable bundle must keep the tunnel")
	}

	rollback := gheProxy(t, u)
	rollback.laneGitHubTunnel = true
	rollback.checkGHEPushGuardHosts(map[string]string{gheHost: u.bundle})
	if rollback.lanePushGuardOnly(gheHost, "scanner") || rollback.upstreamRoots(gheHost) != nil {
		t.Error("the operator rollback must keep GHE hosts on the tunnel")
	}

	ok := gheProxy(t, u)
	ok.checkGHEPushGuardHosts(map[string]string{gheHost: u.bundle, "unregistered.example.com": u.bundle})
	if !ok.lanePushGuardOnly(gheHost, "scanner") || !ok.lanePushGuardOnly(gheHost, "") {
		t.Error("a GHE host that passes the check must be guarded like github.com")
	}
	if ok.lanePushGuardOnly(gheHost, internalCallerName) {
		t.Error("the hive's own control plane keeps the tunnel")
	}
	if ok.lanePushGuardOnly("unregistered.example.com", "scanner") {
		t.Error("a bundle for an unregistered host must be ignored")
	}
	if !ok.lanePushGuardOnly("github.com", "scanner") || ok.upstreamRoots("github.com") != nil {
		t.Error("github.com must be unaffected")
	}
	ok.laneGitHubTunnel = true
	if ok.lanePushGuardOnly(gheHost, "scanner") {
		t.Error("the operator rollback must cover GHE hosts")
	}
}

// connectGHE sends a CONNECT for host from the scanner lane through p and
// returns the client side once the proxy has answered 200.
func connectGHE(t *testing.T, p *GitHubProxy, host string) net.Conn {
	t.Helper()
	req, err := http.NewRequest(http.MethodConnect, "http://"+host+":443", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host + ":443"
	req.Header.Set("Proxy-Authorization", "hive scanner")
	clientConn, proxyClient := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.handleConnectDirect(proxyClient, req)
		_ = proxyClient.Close()
	}()
	t.Cleanup(func() {
		_ = clientConn.Close()
		<-done
	})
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
	if br.Buffered() != 0 {
		t.Fatal("unexpected bytes after the CONNECT response")
	}
	return clientConn
}

// sendThroughGHE opens a CONNECT to host, completes TLS against roots and
// sends one raw request, returning the response.
func sendThroughGHE(t *testing.T, p *GitHubProxy, host string, roots *x509.CertPool, raw string) *http.Response {
	t.Helper()
	conn := connectGHE(t, p, host)
	tlsConn := tls.Client(conn, &tls.Config{ServerName: host, RootCAs: roots, MinVersion: tls.VersionTLS12})
	if err := tlsConn.Handshake(); err != nil {
		t.Fatalf("TLS handshake: %v", err)
	}
	if _, err := io.WriteString(tlsConn, raw); err != nil {
		t.Fatalf("write request: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(tlsConn), nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp
}

func gheRawPush(host, path string, body []byte) string {
	return strings.Replace(rawPush(path, body), "Host: github.com", "Host: "+host, 1)
}

// With a valid bundle, a lane push onto a person's PR branch on a GHE host is
// refused and never reaches GHE, while fetches, API calls and LFS pass
// through to GHE untouched with the lane's own credential.
func TestConnectGHEWithBundleGuardsPush(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	const gheHost = "ghe.push-guard-test.example.com"
	RegisterGitHubHost(gheHost)
	defer unregisterGitHubHost(gheHost)
	u := newGHEUpstream(t, gheHost)
	p := gheProxy(t, u)
	var lookups []string
	inner := p.referenceLookup
	p.referenceLookup = func(url, token string) ([]byte, error) {
		lookups = append(lookups, url)
		return inner(url, token)
	}
	p.checkGHEPushGuardHosts(map[string]string{gheHost: u.bundle})

	proxyRoots := x509.NewCertPool()
	proxyRoots.AddCert(p.caX509)

	resp := sendThroughGHE(t, p, gheHost, proxyRoots, gheRawPush(gheHost, "/o/r.git/git-receive-pack", laneCommitPush(t)))
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get(ProxyDenialHeader) != DenyReasonPushPersonPR {
		t.Fatalf("push: status %d, %s = %q; want 403 %s", resp.StatusCode, ProxyDenialHeader, resp.Header.Get(ProxyDenialHeader), DenyReasonPushPersonPR)
	}
	if len(u.requests()) != 0 {
		t.Fatal("the refused push reached the GHE host")
	}
	if len(lookups) == 0 || !strings.HasPrefix(lookups[0], "https://"+gheHost+"/api/v3/") {
		t.Errorf("PR lookup went to %v, want the GHE host's /api/v3", lookups)
	}

	passes := []string{
		"GET /o/r.git/info/refs?service=git-upload-pack HTTP/1.1\r\nHost: " + gheHost + "\r\nAuthorization: token lane-own-token\r\n\r\n",
		"POST /o/r.git/git-upload-pack HTTP/1.1\r\nHost: " + gheHost + "\r\nAuthorization: token lane-own-token\r\nContent-Length: 4\r\n\r\n0000",
		"GET /api/v3/repos/o/r HTTP/1.1\r\nHost: " + gheHost + "\r\nAuthorization: token lane-own-token\r\n\r\n",
		"POST /o/r.git/info/lfs/objects/batch HTTP/1.1\r\nHost: " + gheHost + "\r\nAuthorization: token lane-own-token\r\nContent-Type: application/vnd.git-lfs+json\r\nContent-Length: 2\r\n\r\n{}",
	}
	for i, raw := range passes {
		resp := sendThroughGHE(t, p, gheHost, proxyRoots, raw)
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK || string(body) != "ok" {
			t.Fatalf("request %d: status %d body %q, want the GHE host's 200", i, resp.StatusCode, body)
		}
		seen := u.requests()
		if len(seen) != i+1 {
			t.Fatalf("request %d: GHE saw %d requests, want %d", i, len(seen), i+1)
		}
		if got := seen[i].Header.Get("Authorization"); got != "token lane-own-token" {
			t.Errorf("request %d: Authorization = %q, want the lane's own, untouched", i, got)
		}
	}
}

// Without a bundle, or with one that fails the check, a CONNECT to the GHE
// host is tunneled as before: the client completes TLS with the GHE host's
// own certificate, which the proxy CA does not sign.
func TestConnectGHEWithoutPassingBundleKeepsTunnel(t *testing.T) {
	const gheHost = "ghe.tunnel-test.example.com"
	RegisterGitHubHost(gheHost)
	defer unregisterGitHubHost(gheHost)
	u := newGHEUpstream(t, gheHost)

	for name, bundles := range map[string]map[string]string{
		"no bundle":    nil,
		"wrong bundle": {gheHost: writePEMBundle(t, newTestProxy().caX509)},
	} {
		t.Run(name, func(t *testing.T) {
			p := gheProxy(t, u)
			p.checkGHEPushGuardHosts(bundles)
			before := len(u.requests())
			raw := gheRawPush(gheHost, "/o/r.git/git-receive-pack", []byte("0000"))
			resp := sendThroughGHE(t, p, gheHost, u.roots, raw)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want the GHE host's own 200 through the tunnel", resp.StatusCode)
			}
			if got := len(u.requests()); got != before+1 {
				t.Fatalf("GHE saw %d new requests, want 1", got-before)
			}
		})
	}
}

// The check's log names each outcome.
func TestGHEPushGuardBootCheckLogs(t *testing.T) {
	const gheHost = "ghe.boot-log-test.example.com"
	RegisterGitHubHost(gheHost)
	defer unregisterGitHubHost(gheHost)
	u := newGHEUpstream(t, gheHost)
	p := gheProxy(t, u)
	var buf strings.Builder
	p.logger = slog.New(slog.NewTextHandler(&buf, nil))
	t.Setenv(gheCABundlesEnv, fmt.Sprintf("%s=%s,broken", gheHost, u.bundle))
	p.checkGHEPushGuardHostsFromEnv()
	out := buf.String()
	if !strings.Contains(out, "passed the CA bundle check") || !strings.Contains(out, "malformed GHE CA bundle entry") {
		t.Errorf("log does not report the check:\n%s", out)
	}
}

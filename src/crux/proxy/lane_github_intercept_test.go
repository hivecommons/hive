package proxy

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/agent"
)

// #20637: with injection OFF (the default), an identified lane must not reach
// github.com through a tunnel the push guards cannot read. Every
// GitHub-family host is intercepted for it; unidentified callers and the
// hive's own control plane keep the historical tunnel; the operator rollback
// restores the tunnel only for lanes not under write_surface.enforce.
func TestHostNeedsMITMFor_IdentifiedLaneWithoutInjection(t *testing.T) {
	const gheHost = "ghe.lane-intercept-test.example.com"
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
		{"github.com", "reviewer", true},
		{gheHost, "scanner", true},
		{"api.github.com", "scanner", true},
		// Unidentified and control-plane callers are not lanes.
		{"github.com", "", false},
		{"github.com", internalCallerName, false},
		{"api.github.com", "", true},
		// Never a host the proxy does not front.
		{"example.com", "scanner", false},
	}
	for _, tc := range cases {
		if got := p.hostNeedsMITMFor(tc.host, tc.agent); got != tc.want {
			t.Errorf("hostNeedsMITMFor(%q, %q) = %v, want %v", tc.host, tc.agent, got, tc.want)
		}
	}

	p.laneGitHubTunnel = true
	if p.hostNeedsMITMFor("github.com", "scanner") {
		t.Error("rollback set: an identified, non-enforced lane must get the tunnel back")
	}
	if !p.hostNeedsMITMFor("api.github.com", "scanner") {
		t.Error("rollback never affects api.github.com")
	}
}

func TestLaneGitHubTunnelEnv(t *testing.T) {
	for value, want := range map[string]bool{
		"":        false,
		"false":   false,
		"1":       false,
		"TRUE":    false,
		"true":    true,
		" true ":  true,
		"yes":     false,
		"tunnel?": false,
	} {
		t.Setenv(laneGitHubTunnelEnv, value)
		if got := laneGitHubTunnelEnabled(); got != want {
			t.Errorf("%s=%q: enabled = %v, want %v", laneGitHubTunnelEnv, value, got, want)
		}
	}
}

// End to end on the CONNECT path: with injection off, a CONNECT to
// github.com from an identified lane is answered by the proxy's own TLS
// (a certificate for github.com signed by the proxy CA), which is what lets
// the push guards read the request. An opaque tunnel would hand the client
// GitHub's real certificate, which the proxy CA does not sign.
func TestConnectGitHubIdentifiedLaneIsDecryptedWithoutInjection(t *testing.T) {
	p := newTestProxy()
	p.proxyAdvisoryOK = true // no UID map in tests; accept the header identity

	req, err := http.NewRequest(http.MethodConnect, "http://github.com:443", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "github.com:443"
	req.Header.Set("Proxy-Authorization", "hive scanner")

	clientConn, proxyClient := net.Pipe()
	t.Cleanup(func() { _ = clientConn.Close() })
	go func() {
		p.handleConnectDirect(proxyClient, req)
		_ = proxyClient.Close()
	}()

	const deadline = 10 * time.Second
	_ = clientConn.SetDeadline(time.Now().Add(deadline))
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

	roots := x509.NewCertPool()
	roots.AddCert(p.caX509)
	tlsConn := tls.Client(clientConn, &tls.Config{ServerName: "github.com", RootCAs: roots, MinVersion: tls.VersionTLS12})
	if err := tlsConn.Handshake(); err != nil {
		t.Fatalf("TLS handshake against the proxy CA failed, so github.com was tunneled unread: %v", err)
	}
	_ = tlsConn.Close()
}

// The lookup the person's-PR rule makes needs no injected token: with no
// hub-held token source wired, it carries the lane's own git credential
// (the Basic password git sends), and a person's PR is still refused.
func TestPersonPRPushRefusalWithoutInjectionUsesLaneCredential(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	p, calls, _ := personPRProxy(personPRJSON, nil)
	if p.injectGHAuth || p.agentTokenSource != nil {
		t.Fatal("precondition: no injection and no hub-held token source")
	}
	var tokens []string
	inner := p.referenceLookup
	p.referenceLookup = func(url, token string) ([]byte, error) {
		tokens = append(tokens, token)
		return inner(url, token)
	}
	req := pushReq(laneCommitPush(t))
	req.SetBasicAuth("x-access-token", "lane-own-token")
	if got := p.personPRPushRefusal(req, "scanner"); got == "" {
		t.Fatal("a lane push onto a person's PR branch must be refused without injection")
	}
	if atomic.LoadInt32(calls) == 0 {
		t.Fatal("the PR lookup never ran")
	}
	for _, tok := range tokens {
		if tok != "lane-own-token" {
			t.Fatalf("lookup token = %q, want the lane's own credential", tok)
		}
	}
}

// Now that identified lanes reach the gates on github.com, git fetch must stay
// a read there: a clone of a repository outside the hive config, or of a
// remote named without ".git", is not refused, while a push is still gated.
func TestGitFetchStaysAReadUnderInterception(t *testing.T) {
	allowed := map[string]bool{"org/hive": true}
	for _, path := range []string{"/other/dep.git/git-upload-pack", "/other/dep/git-upload-pack"} {
		if !RepoFilterAllowed(allowed, http.MethodPost, path) {
			t.Errorf("RepoFilterAllowed refused fetch %s outside the hive config", path)
		}
		if !AllowedByModeCaps(agent.ModeAdvisory, agent.AgentCapabilities{}, http.MethodPost, path) {
			t.Errorf("fetch %s refused at ADVISORY", path)
		}
	}
	if RepoFilterAllowed(allowed, http.MethodPost, "/other/dep.git/git-receive-pack") {
		t.Error("a push to a repository outside the hive config must still be refused")
	}
	if AllowedByModeCaps(agent.ModeAdvisory, agent.AgentCapabilities{}, http.MethodPost, "/org/hive.git/git-receive-pack") {
		t.Error("a push must still need more than ADVISORY")
	}
	if AllowedByModeCaps(agent.ModeAdvisory, agent.AgentCapabilities{}, http.MethodPost, "/org/hive/git-receive-pack") {
		t.Error("a push to a remote without .git must not pass as a fetch")
	}
	for _, path := range []string{"/a/b/c/git-upload-pack", "/o/r/git-upload-pack/x", "git-upload-pack", "/o/git-upload-pack"} {
		if gitUploadPackPath.MatchString(path) {
			t.Errorf("gitUploadPackPath matched %q, which is not a fetch endpoint", path)
		}
	}
}

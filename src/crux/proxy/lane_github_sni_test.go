package proxy

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/agent"
)

// Tests for #20837: GitHub reached by IP literal or alias, and unidentified
// callers, are held to the person's-PR guard.

const (
	// githubIPLiteral stands for an address GitHub serves from. Every dial in
	// these tests goes to a pipe, never to it.
	githubIPLiteral = "140.82.112.3:443"
	// otherIPLiteral stands for a non-GitHub site reached by address.
	otherIPLiteral = "93.184.216.34:443"
	// sniQuietWait is how long a test waits to be sure nothing arrived.
	sniQuietWait = 200 * time.Millisecond
	// slowHelloTestTimeout is the ClientHello deadline for the slow-client
	// tests, well under laneRelayTestTimeout.
	slowHelloTestTimeout = 100 * time.Millisecond
)

func TestInnerSNIRoute(t *testing.T) {
	const gheHost = "ghe.sni-route-test.example.com"
	RegisterGitHubHost(gheHost)
	defer unregisterGitHubHost(gheHost)

	p := newTestProxy()
	cases := []struct {
		target, sni, agent string
		want               innerSNIVerdict
	}{
		{"140.82.112.3", "github.com", "scanner", innerSNIIntercept},
		{"140.82.112.3", "GitHub.com.", "scanner", innerSNIIntercept},
		{"140.82.112.3", "github.com", "", innerSNIIntercept},
		{"140.82.112.3", "api.github.com", "scanner", innerSNIIntercept},
		{"alias.example.net", "github.com", "scanner", innerSNIIntercept},
		{"140.82.112.3", "codeload.github.com", "scanner", innerSNIRefuse},
		{"140.82.112.3", gheHost, "scanner", innerSNIRefuse},
		{"140.82.112.3", "", "scanner", innerSNITunnel}, // https://<address>/ sends no SNI
		{"140.82.112.3", linearHost, "scanner", innerSNIIntercept},
		{"140.82.112.3", "140.82.112.3", "scanner", innerSNIRefuse},
		{"93.184.216.34", "example.com", "scanner", innerSNITunnel},
		{"93.184.216.34", "example.com", "", innerSNITunnel},
		{"codeload.github.com", "codeload.github.com", "", innerSNITunnel},
		{"objects.githubusercontent.com", "objects.githubusercontent.com", "scanner", innerSNITunnel},
	}
	for _, tc := range cases {
		got, reason := p.innerSNIRoute(tc.target, tc.sni, tc.agent)
		if got != tc.want {
			t.Errorf("innerSNIRoute(%q, %q, %q) = %v (%q), want %v", tc.target, tc.sni, tc.agent, got, reason, tc.want)
		}
		if (got == innerSNIRefuse) != (reason != "") {
			t.Errorf("innerSNIRoute(%q, %q, %q): a refusal needs a reason and nothing else one, got %q", tc.target, tc.sni, tc.agent, reason)
		}
	}
}

func TestInnerSNIPeekApplies(t *testing.T) {
	const gheHost = "ghe.sni-peek-test.example.com"
	RegisterGitHubHost(gheHost)
	defer unregisterGitHubHost(gheHost)

	p := newTestProxy()
	cases := []struct {
		hostport, agent string
		want            bool
	}{
		{githubIPLiteral, "scanner", true},
		{githubIPLiteral, "", true},
		{"[2606:50c0:8000::153]:443", "scanner", true},
		{"alias.example.net:443", "scanner", true},
		{githubIPLiteral, internalCallerName, false}, // the hive itself
		{"140.82.112.3:80", "scanner", false},
		{gheHost + ":443", "scanner", false}, // GHE by name keeps the tunnel (#20859)
		{"ssh.github.com:443", "scanner", false},
		{"altssh.gitlab.com:443", "scanner", false},
		{"altssh.bitbucket.org:443", "", false},
		{"no-port.example.net", "scanner", false},
	}
	for _, tc := range cases {
		if got := p.innerSNIPeekApplies(tc.hostport, tc.agent); got != tc.want {
			t.Errorf("innerSNIPeekApplies(%q, %q) = %v, want %v", tc.hostport, tc.agent, got, tc.want)
		}
	}

	rollback := newTestProxy()
	rollback.laneGitHubTunnel = true
	if rollback.innerSNIPeekApplies(githubIPLiteral, "scanner") || rollback.innerSNIPeekApplies(githubIPLiteral, "") {
		t.Error("the operator rollback must restore the unread tunnel")
	}
}

func TestTransparentSNIRefusal(t *testing.T) {
	p := newTestProxy()
	for _, host := range []string{"140.82.112.3", "2606:50c0:8000::153"} {
		for _, agentName := range []string{"scanner", ""} {
			if p.transparentSNIRefusal(host, agentName) == "" {
				t.Errorf("transparent SNI %q from %q was not refused", host, agentName)
			}
		}
		if p.transparentSNIRefusal(host, internalCallerName) != "" {
			t.Errorf("the hive itself was refused for SNI %q", host)
		}
	}
	for _, host := range []string{"github.com", "example.com"} {
		if reason := p.transparentSNIRefusal(host, "scanner"); reason != "" {
			t.Errorf("transparent SNI %q refused: %q", host, reason)
		}
	}
	rollback := newTestProxy()
	rollback.laneGitHubTunnel = true
	if rollback.transparentSNIRefusal("140.82.112.3", "scanner") != "" {
		t.Error("the operator rollback must restore the old transparent behaviour")
	}
}

// readClientHelloSNI returns the SNI and every byte it read; a peer that
// sends something other than a ClientHello, or nothing in time, is not read
// as one.
func TestReadClientHelloSNI(t *testing.T) {
	t.Run("ClientHello", func(t *testing.T) {
		client, server := net.Pipe()
		defer func() { _ = client.Close(); _ = server.Close() }()
		go func() {
			_ = tls.Client(client, &tls.Config{ServerName: "github.com", InsecureSkipVerify: true}).Handshake() //nolint:gosec // never completes; only the ClientHello matters
		}()
		sni, consumed, ok := readClientHelloSNI(server, laneRelayTestTimeout)
		if !ok || sni != "github.com" {
			t.Fatalf("readClientHelloSNI = %q, %v; want github.com, true", sni, ok)
		}
		if got := extractSNI(consumed); got != "github.com" {
			t.Fatalf("the bytes kept for replay carry SNI %q, want the whole ClientHello", got)
		}
	})
	t.Run("not TLS", func(t *testing.T) {
		client, server := net.Pipe()
		defer func() { _ = client.Close(); _ = server.Close() }()
		go func() { _, _ = io.WriteString(client, "GET / HTTP/1.1\r\nHost: github.com\r\n\r\n") }()
		if sni, _, ok := readClientHelloSNI(server, laneRelayTestTimeout); ok {
			t.Fatalf("plain HTTP was read as a ClientHello naming %q", sni)
		}
	})
	t.Run("silent", func(t *testing.T) {
		client, server := net.Pipe()
		defer func() { _ = client.Close(); _ = server.Close() }()
		start := time.Now()
		if _, _, ok := readClientHelloSNI(server, slowHelloTestTimeout); ok {
			t.Fatal("a silent client was read as a ClientHello")
		}
		if time.Since(start) > laneRelayTestTimeout {
			t.Fatal("the ClientHello deadline was not applied")
		}
	})
	t.Run("stalls mid-record", func(t *testing.T) {
		client, server := net.Pipe()
		defer func() { _ = client.Close(); _ = server.Close() }()
		go func() { _, _ = client.Write([]byte{0x16, 0x03, 0x01, 0x00, 0xC8, 0x01}) }()
		if _, _, ok := readClientHelloSNI(server, slowHelloTestTimeout); ok {
			t.Fatal("a truncated ClientHello was read as one")
		}
	})
}

// sniConnectHarness drives handleConnectDirect over pipes. tunnelFar is the
// far end of the raw leg to the CONNECT target; githubFar is the far end of
// the intercepted TLS leg, and intercepted receives the host:port it was
// dialed for.
type sniConnectHarness struct {
	client      net.Conn
	tunnelFar   net.Conn
	githubFar   net.Conn
	intercepted chan string
	done        chan struct{}
}

func newSNIConnectHarness(t *testing.T, p *GitHubProxy, target, agentName string) *sniConnectHarness {
	t.Helper()
	clientConn, proxyClient := net.Pipe()
	return newSNIConnectHarnessOn(t, p, target, agentName, clientConn, proxyClient)
}

// newSNIConnectHarnessOn is newSNIConnectHarness over a given client
// connection pair, such as a loopback pair whose proxy side has a peer port
// the socket table can be asked about.
func newSNIConnectHarnessOn(t *testing.T, p *GitHubProxy, target, agentName string, clientConn, proxyClient net.Conn) *sniConnectHarness {
	t.Helper()
	p.proxyAdvisoryOK = true // no UID map in tests; accept the header identity
	tunnelNear, tunnelFar := net.Pipe()
	githubNear, githubFar := net.Pipe()
	h := &sniConnectHarness{client: clientConn, tunnelFar: tunnelFar, githubFar: githubFar, intercepted: make(chan string, 1), done: make(chan struct{})}
	p.connectTunnelDial = func(string) (net.Conn, error) { return tunnelNear, nil }
	p.interceptDial = func(hostport, _ string, _ time.Duration) (net.Conn, error) {
		h.intercepted <- hostport
		return githubNear, nil
	}

	req, err := http.NewRequest(http.MethodConnect, "http://"+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = target
	if agentName != "" {
		req.Header.Set("Proxy-Authorization", "hive "+agentName)
	}
	go func() {
		defer close(h.done)
		p.handleConnectDirect(proxyClient, req)
		_ = proxyClient.Close()
	}()
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = tunnelFar.Close()
		_ = githubFar.Close()
		_ = tunnelNear.Close()
		_ = githubNear.Close()
		<-h.done
	})

	_ = clientConn.SetDeadline(time.Now().Add(laneRelayTestTimeout))
	resp, err := http.ReadResponse(bufio.NewReader(clientConn), req)
	if err != nil {
		t.Fatalf("read CONNECT response: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT status = %d, want 200", resp.StatusCode)
	}
	return h
}

// handshake completes the client's TLS handshake, trusting only the proxy CA, so a
// success proves the proxy terminated TLS for serverName.
func (h *sniConnectHarness) handshake(t *testing.T, p *GitHubProxy, serverName string) *tls.Conn {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(p.caX509)
	conn := tls.Client(h.client, &tls.Config{ServerName: serverName, RootCAs: roots, MinVersion: tls.VersionTLS12})
	if err := conn.Handshake(); err != nil {
		t.Fatalf("TLS handshake against the proxy CA for %s failed, so it was not intercepted: %v", serverName, err)
	}
	return conn
}

func (h *sniConnectHarness) wantIntercepted(t *testing.T, hostport string) {
	t.Helper()
	select {
	case got := <-h.intercepted:
		if got != hostport {
			t.Fatalf("intercepted upstream dialed %q, want %q", got, hostport)
		}
	case <-time.After(laneRelayTestTimeout):
		t.Fatalf("no intercepted upstream was dialed, want %q", hostport)
	}
}

// wantTunnelQuiet asserts nothing the client sent reached the CONNECT target.
func (h *sniConnectHarness) wantTunnelQuiet(t *testing.T) {
	t.Helper()
	_ = h.tunnelFar.SetReadDeadline(time.Now().Add(sniQuietWait))
	buf := make([]byte, 1)
	if n, _ := h.tunnelFar.Read(buf); n != 0 {
		t.Fatal("bytes reached the CONNECT target unread")
	}
}

// forwarded reads the next request sent to the intercepted upstream, or nil.
func (h *sniConnectHarness) forwarded(wait time.Duration) *http.Request {
	_ = h.githubFar.SetReadDeadline(time.Now().Add(wait))
	req, err := http.ReadRequest(bufio.NewReader(h.githubFar))
	if err != nil {
		return nil
	}
	return req
}

func assertPersonPRRefused(t *testing.T, conn net.Conn) {
	t.Helper()
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no response to the push: %v", err)
	}
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("push status = %d, want 403", resp.StatusCode)
	}
	if got := resp.Header.Get(ProxyDenialHeader); got != DenyReasonPushPersonPR {
		t.Fatalf("%s = %q, want %q", ProxyDenialHeader, got, DenyReasonPushPersonPR)
	}
}

// A lane that CONNECTs to an IP literal and then speaks TLS for github.com is
// intercepted as github.com: its push onto a person's PR branch is refused
// and nothing reaches the address it named, nor GitHub.
func TestConnectIPLiteralGitHubSNIGoesThroughGuard(t *testing.T) {
	for _, agentName := range []string{"scanner", ""} {
		t.Run("caller="+agentName, func(t *testing.T) {
			t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
			p, _, _ := personPRProxy(personPRJSON, nil)
			h := newSNIConnectHarness(t, p, githubIPLiteral, agentName)
			conn := h.handshake(t, p, "github.com")
			h.wantIntercepted(t, "github.com:443")
			go func() { _, _ = io.WriteString(conn, rawPush("/o/r.git/git-receive-pack", laneCommitPush(t))) }()
			assertPersonPRRefused(t, conn)
			if req := h.forwarded(sniQuietWait); req != nil {
				t.Fatalf("refused push reached GitHub: %s %s", req.Method, req.URL.Path)
			}
			h.wantTunnelQuiet(t)
		})
	}
}

// A ClientHello that cannot be parsed is refused: the connection closes and
// nothing reaches the CONNECT target.
func TestConnectIPLiteralUnparseableClientHelloRefused(t *testing.T) {
	p := newTestProxy()
	h := newSNIConnectHarness(t, p, githubIPLiteral, "scanner")
	go func() {
		_, _ = io.WriteString(h.client, "POST /o/r.git/git-receive-pack HTTP/1.1\r\nHost: github.com\r\nContent-Length: 4\r\n\r\n0000")
	}()
	h.wantTunnelQuiet(t)
	select {
	case <-h.done:
	case <-time.After(laneRelayTestTimeout):
		t.Fatal("the handler did not refuse and return")
	}
	select {
	case hp := <-h.intercepted:
		t.Fatalf("an unparseable ClientHello was intercepted for %q", hp)
	default:
	}
}

// A client that closes the tunnel without sending a byte is refused quietly:
// nothing arrived to judge, so it is not counted as a violation.
func TestConnectClosedBeforeClientHelloNotAViolation(t *testing.T) {
	p := newTestProxy()
	p.violations = make(map[string]int)
	h := newSNIConnectHarness(t, p, otherIPLiteral, "scanner")
	_ = h.client.Close()
	select {
	case <-h.done:
	case <-time.After(laneRelayTestTimeout):
		t.Fatal("the handler did not return")
	}
	if n := p.violations["scanner"]; n != 0 {
		t.Errorf("violations = %d, want 0 for a tunnel closed before any ClientHello", n)
	}
}

// Non-GitHub traffic by IP literal is tunneled as before: the ClientHello
// reaches the target byte for byte and nothing is intercepted.
func TestConnectIPLiteralNonGitHubUnaffected(t *testing.T) {
	p := newTestProxy()
	h := newSNIConnectHarness(t, p, otherIPLiteral, "scanner")
	go func() {
		_ = tls.Client(h.client, &tls.Config{ServerName: "example.com", InsecureSkipVerify: true}).Handshake() //nolint:gosec // the far end is a pipe; only the ClientHello matters
	}()
	_ = h.tunnelFar.SetReadDeadline(time.Now().Add(laneRelayTestTimeout))
	hdr := make([]byte, tlsRecordHeaderLen)
	if _, err := io.ReadFull(h.tunnelFar, hdr); err != nil {
		t.Fatalf("the ClientHello never reached the target: %v", err)
	}
	body := make([]byte, int(hdr[3])<<8|int(hdr[4]))
	if _, err := io.ReadFull(h.tunnelFar, body); err != nil {
		t.Fatalf("the target received a truncated ClientHello: %v", err)
	}
	if got := extractSNI(append(hdr, body...)); got != "example.com" {
		t.Fatalf("replayed ClientHello names %q, want example.com", got)
	}
	select {
	case hp := <-h.intercepted:
		t.Fatalf("non-GitHub traffic was intercepted for %q", hp)
	default:
	}
}

// HTTPS by IP address (no SNI, as every client sends for https://<address>/)
// is tunneled as before, ClientHello byte for byte.
func TestConnectIPLiteralWithoutSNITunneled(t *testing.T) {
	p := newTestProxy()
	h := newSNIConnectHarness(t, p, otherIPLiteral, "")
	go func() {
		_ = tls.Client(h.client, &tls.Config{InsecureSkipVerify: true}).Handshake() //nolint:gosec // the far end is a pipe; only the ClientHello matters
	}()
	_ = h.tunnelFar.SetReadDeadline(time.Now().Add(laneRelayTestTimeout))
	hdr := make([]byte, tlsRecordHeaderLen)
	if _, err := io.ReadFull(h.tunnelFar, hdr); err != nil {
		t.Fatalf("an SNI-less ClientHello never reached the target: %v", err)
	}
	if hdr[0] != 0x16 {
		t.Fatalf("target got record type %#x, want a handshake", hdr[0])
	}
	select {
	case hp := <-h.intercepted:
		t.Fatalf("HTTPS by address was intercepted for %q", hp)
	default:
	}
}

// A person's dashboard terminal session is not a lane: a caller the proxy
// cannot name whose socket is owned by a session UID keeps the old
// behaviour, while any other unnamed caller is guarded.
func TestGuardIdentityUserSession(t *testing.T) {
	const (
		sessionUID = 20001 // first slot of the default session range
		unknownUID = 5555
	)
	if !agent.IsUserSessionUID(sessionUID) || agent.IsUserSessionUID(unknownUID) {
		t.Fatal("precondition: UID fixtures must straddle the session range")
	}
	uidMap := &agent.UIDMap{Agents: map[string]int{"scanner": agentUIDFixture}, ProxyUID: 1001, BaseUID: 2001}

	_, server := loopbackPair(t)
	p := newTestProxy()
	p.uidMap = uidMap

	writeProcNetTable(t, procNetRow{peerPort(t, server), sessionUID})
	if got := p.guardIdentity(server, ""); got != internalCallerName {
		t.Errorf("session caller guard identity = %q, want the unguarded %q", got, internalCallerName)
	}
	if p.lanePushGuardOnly("github.com", p.guardIdentity(server, "")) {
		t.Error("a person's session must keep the github.com tunnel")
	}

	writeProcNetTable(t, procNetRow{peerPort(t, server), unknownUID})
	if got := p.guardIdentity(server, ""); got != "" {
		t.Errorf("unknown caller guard identity = %q, want unidentified", got)
	}
	if got := p.guardIdentity(server, "scanner"); got != "scanner" {
		t.Errorf("a named lane's guard identity = %q, want scanner", got)
	}
	if got := newTestProxy().guardIdentity(server, ""); got != "" {
		t.Errorf("without a UID map guard identity = %q, want unidentified", got)
	}
}

// An unidentified caller's github.com traffic goes through the guard: a push
// onto a person's PR branch is refused, while a fetch and other requests are
// forwarded untouched with the caller's own credential.
func TestConnectUnidentifiedCallerGuarded(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")

	t.Run("push refused", func(t *testing.T) {
		p, _, _ := personPRProxy(personPRJSON, nil)
		h := newSNIConnectHarness(t, p, "github.com:443", "")
		conn := h.handshake(t, p, "github.com")
		go func() { _, _ = io.WriteString(conn, rawPush("/o/r.git/git-receive-pack", laneCommitPush(t))) }()
		assertPersonPRRefused(t, conn)
		if req := h.forwarded(sniQuietWait); req != nil {
			t.Fatalf("refused push reached GitHub: %s %s", req.Method, req.URL.Path)
		}
	})

	for _, tc := range []struct{ name, raw, path string }{
		{"fetch", "POST /o/r.git/git-upload-pack HTTP/1.1\r\nHost: github.com\r\nAuthorization: token caller-own-token\r\nContent-Type: application/x-git-upload-pack-request\r\nContent-Length: 4\r\n\r\n0000", "/o/r.git/git-upload-pack"},
		{"ref advertisement", "GET /o/r.git/info/refs?service=git-upload-pack HTTP/1.1\r\nHost: github.com\r\nAuthorization: token caller-own-token\r\n\r\n", "/o/r.git/info/refs"},
		{"LFS batch", "POST /o/r.git/info/lfs/objects/batch HTTP/1.1\r\nHost: github.com\r\nAuthorization: token caller-own-token\r\nContent-Type: application/vnd.git-lfs+json\r\nContent-Length: 2\r\n\r\n{}", "/o/r.git/info/lfs/objects/batch"},
		{"release download", "GET /o/r/releases/download/v1/a.tgz HTTP/1.1\r\nHost: github.com\r\nAuthorization: token caller-own-token\r\n\r\n", "/o/r/releases/download/v1/a.tgz"},
	} {
		t.Run(tc.name+" forwarded", func(t *testing.T) {
			p, _, _ := personPRProxy(personPRJSON, nil)
			h := newSNIConnectHarness(t, p, "github.com:443", "")
			conn := h.handshake(t, p, "github.com")
			go func() { _, _ = io.WriteString(conn, tc.raw) }()
			req := h.forwarded(laneRelayTestTimeout)
			if req == nil {
				t.Fatal("the request was not forwarded")
			}
			if req.URL.Path != tc.path {
				t.Errorf("forwarded path = %q, want %q", req.URL.Path, tc.path)
			}
			if got := req.Header.Get("Authorization"); got != "token caller-own-token" {
				t.Errorf("Authorization = %q, want the caller's own, untouched", got)
			}
		})
	}
}

// HIVE_PROXY_LANE_GITHUB_TUNNEL=true restores the old behaviour: a CONNECT
// by IP literal is tunneled without reading its ClientHello, and an
// unidentified caller's github.com is not intercepted.
func TestConnectRollbackRestoresTunnel(t *testing.T) {
	t.Setenv(laneGitHubTunnelEnv, laneGitHubTunnelOnValue)
	p := newTestProxy()
	p.laneGitHubTunnel = laneGitHubTunnelEnabled()
	if !p.laneGitHubTunnel {
		t.Fatal("precondition: rollback must be on")
	}
	for _, target := range []string{githubIPLiteral, "github.com:443"} {
		t.Run(target, func(t *testing.T) {
			h := newSNIConnectHarness(t, p, target, "")
			const payload = "not a ClientHello"
			go func() { _, _ = io.WriteString(h.client, payload) }()
			_ = h.tunnelFar.SetReadDeadline(time.Now().Add(laneRelayTestTimeout))
			got := make([]byte, len(payload))
			if _, err := io.ReadFull(h.tunnelFar, got); err != nil {
				t.Fatalf("the rollback did not tunnel: %v", err)
			}
			if !bytes.Equal(got, []byte(payload)) {
				t.Fatalf("tunneled %q, want %q", got, payload)
			}
			select {
			case hp := <-h.intercepted:
				t.Fatalf("intercepted %q under the rollback", hp)
			default:
			}
		})
	}
}

// A transparent ClientHello from an unidentified caller for github.com is
// terminated by the proxy (the guard relay), not tunneled.
func TestTransparentUnidentifiedGitHubIntercepted(t *testing.T) {
	p := newTestProxy()
	p.upstream = refusedUpstream(t)
	p.tunnelDial = func(host string) (net.Conn, error) {
		t.Errorf("tunnel dialed %q: an unidentified caller's github.com must be intercepted", host)
		return nil, io.ErrClosedPipe
	}
	roots := x509.NewCertPool()
	roots.AddCert(p.caX509)
	err, done := runTransparentTLS(t, p, "github.com", &tls.Config{ServerName: "github.com", RootCAs: roots, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatalf("handshake against the proxy CA failed, so github.com was tunneled: %v", err)
	}
	waitDone(t, done)
}

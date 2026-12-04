package proxy

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/agent"
)

// Tests for #20983: a person's dashboard terminal session keeps the push
// behaviour it had before #20837 on every path, including the full MITM
// chain that GitHub auth injection (#1861) routes github.com through.

const (
	// sessionUIDFixture is the first slot of the default session UID range.
	sessionUIDFixture = 20001
	// unknownUIDFixture is a UID that is neither an agent's nor a session's.
	unknownUIDFixture = 5555
	// sessionPushRepoLevel is a per-repo autonomy level at which an
	// unidentified caller's push passes the mode gate, so the person's-PR
	// guard is what decides it.
	sessionPushRepoLevel = 5
	// sessionPushRepo is the repo rawPush and personPRProxy speak for.
	sessionPushRepo = "o/r"
)

// sessionGuardProxy is a person's-PR proxy with a UID map loaded and the
// socket table naming the proxy side of a fresh loopback pair as owned by
// uid. It returns the proxy and the pair.
func sessionGuardProxy(t *testing.T, uid int, injectGHAuth bool) (p *GitHubProxy, client, server net.Conn) {
	t.Helper()
	if !agent.IsUserSessionUID(sessionUIDFixture) || agent.IsUserSessionUID(unknownUIDFixture) {
		t.Fatal("precondition: UID fixtures must straddle the session range")
	}
	p, _, _ = personPRProxy(personPRJSON, nil)
	p.injectGHAuth = injectGHAuth
	p.uidMap = &agent.UIDMap{Agents: map[string]int{"scanner": agentUIDFixture}, ProxyUID: 1001, BaseUID: 2001}
	client, server = loopbackPair(t)
	writeProcNetTable(t, procNetRow{peerPort(t, server), uid})
	return p, client, server
}

// With injection on, github.com is intercepted for every caller. A session
// UID's push onto a person's PR branch is still forwarded, as before #20837;
// the same push from a UID that is neither a lane's nor a session's is
// refused with the person's-PR reason and never reaches GitHub.
func TestConnectSessionPushUnderInjection(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	setAutonomyRepoLevelForTest(t, sessionPushRepo, sessionPushRepoLevel)
	const pushPath = "/" + sessionPushRepo + ".git/git-receive-pack"

	t.Run("session uid forwarded", func(t *testing.T) {
		p, client, server := sessionGuardProxy(t, sessionUIDFixture, true)
		h := newSNIConnectHarnessOn(t, p, "github.com:443", "", client, server)
		conn := h.handshake(t, p, "github.com")
		h.wantIntercepted(t, "github.com:443")
		go func() { _, _ = io.WriteString(conn, rawPush(pushPath, laneCommitPush(t))) }()
		req := h.forwarded(laneRelayTestTimeout)
		if req == nil {
			t.Fatal("a person's session push was not forwarded")
		}
		if req.URL.Path != pushPath {
			t.Errorf("forwarded path = %q, want %q", req.URL.Path, pushPath)
		}
		// Unchanged by #20983: injection forwards an unidentified caller,
		// session or not, without credentials (rewriteGitHubAuth).
		if got := req.Header.Get("Authorization"); got != "" {
			t.Errorf("Authorization = %q, want it stripped for an unidentified caller under injection", got)
		}
	})

	t.Run("unknown uid refused", func(t *testing.T) {
		p, client, server := sessionGuardProxy(t, unknownUIDFixture, true)
		h := newSNIConnectHarnessOn(t, p, "github.com:443", "", client, server)
		conn := h.handshake(t, p, "github.com")
		h.wantIntercepted(t, "github.com:443")
		go func() { _, _ = io.WriteString(conn, rawPush(pushPath, laneCommitPush(t))) }()
		assertPersonPRRefused(t, conn)
		if req := h.forwarded(sniQuietWait); req != nil {
			t.Fatalf("refused push reached GitHub: %s %s", req.Method, req.URL.Path)
		}
	})

	t.Run("no uid map stays guarded", func(t *testing.T) {
		p, client, server := sessionGuardProxy(t, sessionUIDFixture, true)
		p.uidMap = nil // fail closed: without the map no socket is a session's
		h := newSNIConnectHarnessOn(t, p, "github.com:443", "", client, server)
		conn := h.handshake(t, p, "github.com")
		h.wantIntercepted(t, "github.com:443")
		go func() { _, _ = io.WriteString(conn, rawPush(pushPath, laneCommitPush(t))) }()
		assertPersonPRRefused(t, conn)
		if req := h.forwarded(sniQuietWait); req != nil {
			t.Fatalf("refused push reached GitHub: %s %s", req.Method, req.URL.Path)
		}
	})

	t.Run("socket lookup miss stays guarded", func(t *testing.T) {
		p, client, server := sessionGuardProxy(t, sessionUIDFixture, true)
		// The socket table holds no row for this connection's port.
		writeProcNetTable(t, procNetRow{peerPort(t, server) + 1, sessionUIDFixture})
		h := newSNIConnectHarnessOn(t, p, "github.com:443", "", client, server)
		conn := h.handshake(t, p, "github.com")
		h.wantIntercepted(t, "github.com:443")
		go func() { _, _ = io.WriteString(conn, rawPush(pushPath, laneCommitPush(t))) }()
		assertPersonPRRefused(t, conn)
		if req := h.forwarded(sniQuietWait); req != nil {
			t.Fatalf("refused push reached GitHub: %s %s", req.Method, req.URL.Path)
		}
	})
}

// The transparent (iptables-redirected) path with injection on: a session
// UID's push onto a person's PR branch is forwarded, and an unknown UID's is
// refused, exactly as on the CONNECT path.
func TestTransparentSessionPushUnderInjection(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	setAutonomyRepoLevelForTest(t, sessionPushRepo, sessionPushRepoLevel)
	const pushPath = "/" + sessionPushRepo + ".git/git-receive-pack"

	for _, tc := range []struct {
		name          string
		uid           int
		wantForwarded bool
	}{
		{"session uid forwarded", sessionUIDFixture, true},
		{"unknown uid refused", unknownUIDFixture, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, client, server := sessionGuardProxy(t, tc.uid, true)
			githubNear, githubFar := net.Pipe()
			t.Cleanup(func() { _ = githubNear.Close(); _ = githubFar.Close() })
			p.interceptDial = func(string, string, time.Duration) (net.Conn, error) { return githubNear, nil }
			p.tunnelDial = func(host string) (net.Conn, error) {
				t.Errorf("tunnel dialed %q: github.com must be intercepted under injection", host)
				return nil, io.ErrClosedPipe
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				peeked := make([]byte, 1)
				if _, err := server.Read(peeked); err != nil {
					return
				}
				p.handleTransparentTLS(server, peeked)
			}()
			t.Cleanup(func() { _ = client.Close(); _ = server.Close(); <-done })

			roots := x509.NewCertPool()
			roots.AddCert(p.caX509)
			conn := tls.Client(client, &tls.Config{ServerName: "github.com", RootCAs: roots, MinVersion: tls.VersionTLS12})
			_ = client.SetDeadline(time.Now().Add(laneRelayTestTimeout))
			if err := conn.Handshake(); err != nil {
				t.Fatalf("handshake against the proxy CA failed, so github.com was not intercepted: %v", err)
			}
			go func() { _, _ = io.WriteString(conn, rawPush(pushPath, laneCommitPush(t))) }()

			_ = githubFar.SetReadDeadline(time.Now().Add(laneRelayTestTimeout))
			if !tc.wantForwarded {
				assertPersonPRRefused(t, conn)
				_ = githubFar.SetReadDeadline(time.Now().Add(sniQuietWait))
			}
			req, err := http.ReadRequest(bufio.NewReader(githubFar))
			switch {
			case tc.wantForwarded && err != nil:
				t.Fatalf("a person's session push was not forwarded: %v", err)
			case tc.wantForwarded && req.URL.Path != pushPath:
				t.Errorf("forwarded path = %q, want %q", req.URL.Path, pushPath)
			case !tc.wantForwarded && err == nil:
				t.Fatalf("refused push reached GitHub: %s %s", req.Method, req.URL.Path)
			}
		})
	}
}

// With injection off, a session UID that CONNECTs to an IP literal and then
// speaks TLS for github.com is tunneled, as before #20837: its ClientHello
// reaches the CONNECT target byte for byte and nothing is intercepted. Any
// other unidentified caller is intercepted
// (TestConnectIPLiteralGitHubSNIGoesThroughGuard). This pins #20875's
// session carve-out on the CONNECT path alongside the injected-path tests.
func TestConnectSessionIPLiteralTunneled(t *testing.T) {
	p, client, server := sessionGuardProxy(t, sessionUIDFixture, false)
	h := newSNIConnectHarnessOn(t, p, githubIPLiteral, "", client, server)
	go func() {
		_ = tls.Client(h.client, &tls.Config{ServerName: "github.com", InsecureSkipVerify: true}).Handshake() //nolint:gosec // the far end is a pipe; only the ClientHello matters
	}()
	_ = h.tunnelFar.SetReadDeadline(time.Now().Add(laneRelayTestTimeout))
	hdr := make([]byte, tlsRecordHeaderLen)
	if _, err := io.ReadFull(h.tunnelFar, hdr); err != nil {
		t.Fatalf("a person's session was not tunneled: %v", err)
	}
	body := make([]byte, int(hdr[3])<<8|int(hdr[4]))
	if _, err := io.ReadFull(h.tunnelFar, body); err != nil {
		t.Fatalf("the target received a truncated ClientHello: %v", err)
	}
	if got := extractSNI(append(hdr, body...)); got != "github.com" {
		t.Fatalf("tunneled ClientHello names %q, want github.com", got)
	}
	select {
	case hp := <-h.intercepted:
		t.Fatalf("a person's session was intercepted for %q", hp)
	default:
	}
}

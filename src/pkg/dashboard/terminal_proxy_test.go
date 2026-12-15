package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
)

// startFakeTtyd runs a local HTTP server standing in for ttyd and points
// HIVE_TTYD_PORT at it. It records the last path+query it was asked for so
// tests can assert the /terminal prefix is stripped and the query survives.
func startFakeTtyd(t *testing.T) (lastURL *string) {
	t.Helper()
	var last string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		last = r.URL.RequestURI()
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ttyd-ok")
	}))
	t.Cleanup(backend.Close)
	_, port, err := net.SplitHostPort(strings.TrimPrefix(backend.URL, "http://"))
	if err != nil {
		t.Fatalf("splitting backend addr: %v", err)
	}
	t.Setenv("HIVE_TTYD_PORT", port)
	return &last
}

func newTerminalTestHandler(t *testing.T, authToken string) http.Handler {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
	if authToken == "" {
		return NewServer(0, logger).Handler()
	}
	t.Setenv(spoke.EnvTerminalKey, "terminal-proxy-test-key")
	s := NewServerWithAuth(0, authToken, logger)
	s.deps = &Dependencies{Config: &config.Config{HiveID: "terminal-proxy-test"}}
	return s.Handler()
}

// The dashboard builds terminal links as /terminal/?arg=hive-<agent> (see
// terminalUrl in static/index.html). On hosted spokes whose route sends the
// whole host to the Go server, that exact URL returned the FileServer's bare
// 404 — the regression under test. It must reach ttyd with the prefix
// stripped and the ?arg= query intact.
func TestTerminalProxyServesDashboardLink(t *testing.T) {
	last := startFakeTtyd(t)
	h := newTerminalTestHandler(t, "")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/terminal/?arg=hive-quality", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /terminal/?arg=hive-quality: got %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if *last != "/?arg=hive-quality" {
		t.Fatalf("backend saw %q, want %q", *last, "/?arg=hive-quality")
	}
}

func TestTerminalProxyPathRewrites(t *testing.T) {
	last := startFakeTtyd(t)
	h := newTerminalTestHandler(t, "")

	cases := []struct{ in, want string }{
		{"/terminal", "/"},
		{"/terminal/", "/"},
		{"/terminal/token", "/token"},
		{"/terminal/ws?arg=hive-quality", "/ws?arg=hive-quality"},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, c.in, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s: got %d, want 200", c.in, rec.Code)
			continue
		}
		if *last != c.want {
			t.Errorf("GET %s: backend saw %q, want %q", c.in, *last, c.want)
		}
	}
}

// Terminal access must sit behind the same auth gate as the rest of the
// dashboard: no credential → 401, ?token= is rejected, and a short-lived
// handoff code minted by an authenticated request is accepted once.
func TestTerminalProxyAuth(t *testing.T) {
	last := startFakeTtyd(t)
	const token = "test-terminal-token"
	h := newTerminalTestHandler(t, token)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/terminal/?arg=hive-quality", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: got %d, want 401", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/terminal/?arg=hive-quality&token="+token, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("with ?token=: got %d, want 401 (body %q)", rec.Code, rec.Body.String())
	}

	req := httptest.NewRequest(http.MethodPost, terminalHandoffPath, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("create handoff: got %d (body %q)", rec.Code, rec.Body.String())
	}
	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Code == "" {
		t.Fatalf("handoff response did not include code: body=%q err=%v", rec.Body.String(), err)
	}
	code := body.Code

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/terminal/?arg=hive-quality&code="+code, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("with handoff code: got %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if strings.Contains(*last, "code=") || strings.Contains(*last, "token=") {
		t.Fatalf("backend saw sensitive query value: %q", *last)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/terminal/?arg=hive-quality&code="+code, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("replayed handoff code: got %d, want 401", rec.Code)
	}
}

// When ttyd is down the proxy must answer 502 "Terminal unavailable" (the
// Node proxy's contract), never the FileServer's bare 404.
func TestTerminalProxyTtydDown(t *testing.T) {
	// Reserve a port with nothing listening on it.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserving port: %v", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	t.Setenv("HIVE_TTYD_PORT", strconv.Itoa(port))
	h := newTerminalTestHandler(t, "")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/terminal/", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("ttyd down: got %d, want 502", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Terminal unavailable") {
		t.Fatalf("ttyd down: body %q, want it to mention Terminal unavailable", rec.Body.String())
	}
}

// hivecommons/hive#24093: a ttyd that is not listening is an operator
// condition on that spoke — the proxy answers the Node proxy's 502 and the
// entrypoint's respawn loop heals it — so the log must be the classified
// warning, never the bare "terminal proxy error" ERROR the fleet self-report
// folded into unclassified_error_repeated for a user retrying a dead
// terminal.
func TestTerminalProxyTtydDownLogsClassifiedWarning(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserving port: %v", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	t.Setenv("HIVE_TTYD_PORT", strconv.Itoa(port))

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	rec := httptest.NewRecorder()
	NewServer(0, logger).Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/terminal/", nil))

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("ttyd down: got %d, want 502", rec.Code)
	}
	out := buf.String()
	if strings.Contains(out, "terminal proxy error") {
		t.Fatalf("ttyd down still logs the unclassified ERROR:\n%s", out)
	}
	if !strings.Contains(out, "terminal proxy: ttyd unreachable") {
		t.Fatalf("ttyd down missing the classified warning:\n%s", out)
	}
}

// Only a dial failure is "ttyd unreachable"; a fault while talking to a
// listening ttyd (or any other error) stays a generic ERROR.
func TestTerminalProxyUnreachableClassifiesDialErrors(t *testing.T) {
	dialErr := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")}
	if !terminalProxyUnreachable(dialErr) {
		t.Fatal("a refused dial must classify as unreachable")
	}
	if !terminalProxyUnreachable(fmt.Errorf("proxy: %w", dialErr)) {
		t.Fatal("a wrapped dial failure must classify as unreachable")
	}
	for _, err := range []error{
		&net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")},
		errors.New("unexpected EOF"),
		context.Canceled,
	} {
		if terminalProxyUnreachable(err) {
			t.Fatalf("%v classified as unreachable; only dial failures are", err)
		}
	}
}

// startFakeTtydSocket runs the fake ttyd on a Unix socket and points the
// terminal proxy at it in socket mode (GHSA-4gvf-ww8h-xwq9).
func startFakeTtydSocket(t *testing.T, sawAuth *string) *string {
	t.Helper()
	var last string
	dir := t.TempDir()
	sock := dir + "/ttyd.sock"
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listening on unix socket: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		_ = http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			last = r.URL.RequestURI()
			if sawAuth != nil {
				*sawAuth = r.Header.Get("Authorization")
			}
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "ttyd-ok")
		}))
	}()
	t.Setenv("HIVE_TTYD_TRANSPORT", "socket")
	t.Setenv("HIVE_TTYD_SOCKET", sock)
	return &last
}

// Socket mode: the proxy reaches ttyd over the Unix socket with the /terminal
// prefix stripped, and presents no basic-auth credential even when a
// dashboard token is set — the socket's 0700 directory is the gate, so the
// token no longer needs to be anywhere ttyd (or its argv) can be read from.
func TestTerminalProxySocketMode(t *testing.T) {
	var sawAuth string
	last := startFakeTtydSocket(t, &sawAuth)
	t.Setenv("HIVE_DASHBOARD_TOKEN", "dash-token-must-not-be-presented")
	h := newTerminalTestHandler(t, "")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/terminal/?arg=hive-quality", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /terminal/?arg=hive-quality in socket mode: got %d (body %q)", rec.Code, rec.Body.String())
	}
	if *last != "/?arg=hive-quality" {
		t.Fatalf("backend saw %q, want %q", *last, "/?arg=hive-quality")
	}
	if sawAuth != "" {
		t.Fatalf("socket mode presented a credential to ttyd: %q", sawAuth)
	}
}

// HIVE_TTYD_BIND is the legacy escape hatch: set, it forces TCP mode even
// when a transport decision says socket.
func TestTerminalProxyBindForcesTCP(t *testing.T) {
	t.Setenv(ttydTransportEnv, "socket")
	t.Setenv("HIVE_TTYD_BIND", "127.0.0.1")
	if ttydSocketMode() {
		t.Fatal("HIVE_TTYD_BIND must force TCP mode")
	}
	// The credential is derived and presented as before in TCP mode.
	user, pass, ok := ttydCredential()
	t.Setenv("HIVE_DASHBOARD_TOKEN", "dash-tcp-token")
	_, _ = user, pass
	if ok {
		t.Fatal("no credential is derived without a token set")
	}
	user, pass, ok = ttydCredential()
	if !ok || user != "hive" || pass != "dash-tcp-token" {
		t.Fatalf("TCP mode credential = %q %q %v, want hive dash-tcp-token", user, pass, ok)
	}
}

// HIVE_TTYD_TRANSPORT is the ONLY source of truth for the transport: this
// server reads nothing else, so absence (started outside the entrypoint, or an
// image that predates the decision) must keep the historical TCP behavior and
// an explicit "tcp" must reach ttyd over loopback. Socket mode is the narrow
// case — the exact string "socket" with no HIVE_TTYD_BIND.
//
// This is the Go half of the #23978 export regression: the entrypoint exported
// the decision under the right name with NO VALUE, so this server saw "" and
// correctly dialed TCP :7681 while ttyd listened on its Unix socket — every
// /terminal/ request answered 502. The shell half
// (src/deploy/test_ttyd_transport_export.sh) proves the child processes now
// inherit "socket"; this proves that anything other than that exact value stays
// on TCP instead of silently guessing.
func TestTerminalProxyTransportDefaultsToTCP(t *testing.T) {
	cases := []struct {
		name  string
		value string
		unset bool
	}{
		{name: "absent", unset: true},
		{name: "empty", value: ""},
		{name: "explicit tcp", value: "tcp"},
		{name: "unknown value", value: "unix"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// t.Setenv records the restore; the Unsetenv below removes the
			// name for the duration of this subtest only.
			t.Setenv(ttydTransportEnv, tc.value)
			if tc.unset {
				if err := os.Unsetenv(ttydTransportEnv); err != nil {
					t.Fatalf("unsetting %s: %v", ttydTransportEnv, err)
				}
			}
			t.Setenv("HIVE_TTYD_BIND", "")

			if ttydSocketMode() {
				t.Fatalf("%s must not select socket mode", tc.name)
			}
			if tr := ttydDialTransport(); tr != nil {
				t.Fatalf("%s must use the default (TCP) transport, got a custom dialer", tc.name)
			}

			last := startFakeTtyd(t)
			h := newTerminalTestHandler(t, "")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/terminal/?arg=hive-quality", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /terminal/ over TCP: got %d (body %q)", rec.Code, rec.Body.String())
			}
			if *last != "/?arg=hive-quality" {
				t.Fatalf("backend saw %q, want %q", *last, "/?arg=hive-quality")
			}
		})
	}
}

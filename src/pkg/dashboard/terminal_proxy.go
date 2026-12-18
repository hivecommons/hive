package dashboard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// defaultTtydPort is where the container's ttyd process listens (see
// deploy/entrypoint.sh, which starts ttyd alongside this server). Overridable
// via HIVE_TTYD_PORT, mirroring the Node proxy's knob in proxy/server.js.
const defaultTtydPort = 7681

// ttydTransportEnv names the transport the entrypoint decided on and exported
// before this server started: "socket" (ttyd listens on a Unix socket in a
// 0700 directory, no credential — GHSA-4gvf-ww8h-xwq9) or "tcp". Absent (this
// server started outside the entrypoint, or an image that predates the
// decision) keeps the historical TCP behavior.
const ttydTransportEnv = "HIVE_TTYD_TRANSPORT"

// defaultTtydSocket is where the container's ttyd process listens in socket
// mode. The entrypoint exports HIVE_TTYD_SOCKET when it moves the path; the
// default matches the entrypoint's own.
const defaultTtydSocket = "/var/run/hive/ttyd.sock"

// terminalPathPrefix is the public path the dashboard's "▶ terminal" links
// point at (see terminalUrl() in static/index.html). It is stripped before
// forwarding because ttyd serves its UI and websocket at the root.
const terminalPathPrefix = "/terminal"

// ttydCredential resolves the basic-auth credential ttyd itself was started
// with, mirroring deploy/entrypoint.sh exactly: an explicit
// HIVE_TTYD_CREDENTIAL wins, else "hive:<HIVE_DASHBOARD_TOKEN>" when a token
// is set, else none. Returned split on the first ':' (ttyd's -c user:pass
// form); ok is false when ttyd runs uncredentialed. Socket mode is always
// uncredentialed (the socket's 0700 directory is the gate), so no credential
// is derived or presented there.
//
// Resolved once at proxy construction and never logged: the pass half IS the
// dashboard token on every default TCP deployment.
func ttydCredential() (user, pass string, ok bool) {
	if ttydSocketMode() {
		return "", "", false
	}
	cred := os.Getenv("HIVE_TTYD_CREDENTIAL")
	if cred == "" {
		if tok := os.Getenv("HIVE_DASHBOARD_TOKEN"); tok != "" {
			cred = "hive:" + tok
		}
	}
	if cred == "" {
		return "", "", false
	}
	user, pass, _ = strings.Cut(cred, ":")
	return user, pass, true
}

// ttydSocketMode reports whether ttyd listens on a Unix socket: the
// entrypoint's exported decision, with HIVE_TTYD_BIND (the legacy TCP
// override) always winning.
func ttydSocketMode() bool {
	if strings.TrimSpace(os.Getenv("HIVE_TTYD_BIND")) != "" {
		return false
	}
	return strings.TrimSpace(os.Getenv(ttydTransportEnv)) == "socket"
}

// ttydSocketPath is the Unix socket ttyd listens on in socket mode.
func ttydSocketPath() string {
	if p := strings.TrimSpace(os.Getenv("HIVE_TTYD_SOCKET")); p != "" {
		return p
	}
	return defaultTtydSocket
}

// ttydDialTransport returns the RoundTripper that reaches ttyd: a Unix-socket
// dialer in socket mode, nil (http.DefaultTransport) in TCP mode.
func ttydDialTransport() http.RoundTripper {
	if !ttydSocketMode() {
		return nil
	}
	sock := ttydSocketPath()
	return &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}
}

// terminalProxyUnreachable reports whether err is the proxy failing to reach
// ttyd at all, rather than failing while talking to it: a refused loopback
// connection in TCP mode ("dial tcp 127.0.0.1:7681: connect: connection
// refused") or a missing socket in socket mode ("dial unix
// /var/run/hive/ttyd.sock: connect: no such file or directory"). Both are a
// *net.OpError whose Op is "dial".
//
// The distinction matters for the fleet report: this server answered the
// request correctly (502 "Terminal unavailable"), the entrypoint respawns
// ttyd on its own, and a user retrying a dead terminal is not a defect in
// this process. Logging it as a generic ERROR folded it into
// unclassified_error_repeated (hivecommons/hive#24093).
func terminalProxyUnreachable(err error) bool {
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}

// ttydPort resolves the local ttyd port, falling back to the default on an
// unset or malformed HIVE_TTYD_PORT.
func ttydPort() int {
	if v := os.Getenv("HIVE_TTYD_PORT"); v != "" {
		if p, err := strconv.Atoi(v); err == nil && p > 0 {
			return p
		}
	}
	return defaultTtydPort
}

// registerTerminalProxy mounts /terminal on the Go dashboard mux, reverse
// proxying to the in-container ttyd (HTTP assets and the terminal
// websocket — httputil.ReverseProxy passes protocol upgrades through).
//
// Why the Go server must serve this itself: hosted spokes route the
// dashboard host's "/" straight to this server (port 3002), while the
// Ingress/Route that is supposed to peel off /terminal to the Node proxy
// (port 3001) does not exist on every spoke — clicking "▶ terminal" then
// landed on the static FileServer here and returned a bare Go
// "404 page not found" (task #39, heartbeat-only-cluster hosted spokes). Serving /terminal
// from this server makes the link work regardless of which Service port the
// cluster's route actually targets, and puts terminal access behind the same
// authenticate() middleware as the rest of the dashboard (session cookie, hub-injected identity, terminal assertion cookie,
// or a short-lived terminal handoff code minted by an authenticated dashboard
// request).
//
// Registered with an explicit GET method: everything ttyd serves (assets,
// auth token endpoint, websocket handshake) is a GET, and a method-less
// "/terminal/" pattern would conflict with Start()'s "GET /" under the Go
// 1.22 ServeMux precedence rules (overlapping, neither more specific).
//
// The proxy presents ttyd's own basic-auth credential on every forwarded
// request (assets, /token, and the websocket upgrade, which all go through
// this same Rewrite). The entrypoint starts ttyd with -c hive:<token> whenever
// HIVE_DASHBOARD_TOKEN is set, and without this header ttyd answered the
// already-authenticated browser with a 401 that surfaced as a native
// user/password dialog after the dashboard had admitted it. Hosted spokes run
// ttyd uncredentialed, which is why only token-protected spokes saw it. Any
// Authorization the browser sent is dropped rather than forwarded: it
// authenticated the browser to the dashboard, not to ttyd.
func (s *Server) registerTerminalProxy() {
	// In socket mode the target host is a placeholder the Unix-socket
	// dialer never connects to; it only keeps httputil.ReverseProxy's URL
	// parsing happy (and sets the Host header, which ttyd does not check).
	target := &url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", ttydPort())}
	if ttydSocketMode() {
		target = &url.URL{Scheme: "http", Host: "ttyd"}
	}
	ttydUser, ttydPass, ttydCredentialed := ttydCredential()
	proxy := &httputil.ReverseProxy{
		Transport: ttydDialTransport(),
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Header.Del("Authorization")
			if ttydCredentialed {
				pr.Out.SetBasicAuth(ttydUser, ttydPass)
			}
			// Strip the /terminal prefix: ttyd serves at the root. Mirrors the
			// Node proxy's pathRewrite (p.replace(/^\/terminal/, '') || '/').
			p := strings.TrimPrefix(pr.In.URL.Path, terminalPathPrefix)
			if p == "" || !strings.HasPrefix(p, "/") {
				p = "/" + p
			}
			pr.Out.URL.Path = p
			pr.Out.URL.RawPath = ""
			// The document is rewritten on the way back (#9941,
			// terminal_clipboard.go), which needs plaintext HTML. Only the
			// document: the assets keep their compression.
			if terminalDocumentPath(p) {
				pr.Out.Header.Set("Accept-Encoding", "identity")
			}
			q := pr.Out.URL.Query()
			q.Del("token")
			q.Del(terminalHandoffCodeParam)
			// An authorised user-session request (see guardTerminalSession)
			// carries the per-session attach token as ttyd's second arg;
			// ttyd-tmux.sh verifies it. It is added here, after the guard, and
			// only ever on the outbound request. The keyboard holder's request
			// also carries the write token as the third arg; without it
			// ttyd-tmux.sh attaches read-only (api_sessions_keyboard.go).
			if args := q["arg"]; len(args) == 1 && strings.HasPrefix(args[0], sessionTmuxPrefix) {
				out := []string{args[0], ttydAttachToken(args[0])}
				if sessionAttachWritableFrom(pr.In) {
					out = append(out, ttydAttachWriteToken(args[0]))
				}
				q["arg"] = out
			}
			pr.Out.URL.RawQuery = q.Encode()
		},
		ModifyResponse: modifyTerminalResponse,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			switch {
			case errors.Is(err, context.Canceled):
				// The browser navigated away (or closed the terminal tab)
				// while the forward was in flight: nobody is listening and
				// the request was not a failure of this server.
				s.logger.Debug("terminal proxy: client canceled", "request", redactedRequestURI(r.URL))
			case terminalProxyUnreachable(err):
				// ttyd answered nothing at all: its loopback port refused the
				// connection or its Unix socket is missing. That is the
				// upstream being unavailable on THIS spoke — an operator
				// condition the entrypoint's respawn loop heals — not a
				// fault here, and the 502 below is the whole user-visible
				// contract. It is a named, low-severity log-fed class so a
				// user retrying a dead terminal is not filed as
				// unclassified_error_repeated on the fleet
				// (hivecommons/hive#24093).
				s.logger.Warn("terminal proxy: ttyd unreachable", "request", redactedRequestURI(r.URL), "error", err)
			default:
				s.logger.Error("terminal proxy error", "request", redactedRequestURI(r.URL), "error", err)
			}
			// Same body the Node proxy returns when ttyd is down — a clear
			// signal, not a bare 404.
			http.Error(w, "Terminal unavailable", http.StatusBadGateway)
		},
	}
	guarded := s.guardTerminalSession(proxy)
	s.mux.Handle("GET "+terminalPathPrefix, guarded)
	s.mux.Handle("GET "+terminalPathPrefix+"/", guarded)
	// sandbox.runtime: job agents have no tmux session to proxy to; their
	// terminal is the Job pod log viewer, served under the same prefix so the
	// terminal handoff and assertion cookie apply unchanged (#14798).
	s.registerJobTerminal()
}

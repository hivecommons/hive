// Command authproxy is the streamer's local credential injector
// (src/deploy/stream, hivecommons/hive#15594).
//
// Chromium cannot attach an Authorization header to a kiosk URL, and putting
// the token in the URL would paint it on the stream. So the browser talks to
// this proxy on loopback and the proxy forwards to the dashboard origin with
// `Authorization: Bearer $DASHBOARD_TOKEN` added. The token never reaches the
// renderer, the URL bar, or a screenshot. Stdlib only; one binary, one flag.
package main

import (
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

const (
	defaultListen        = "127.0.0.1:8099"
	dialTimeout          = 10 * time.Second
	responseHeaderWindow = 60 * time.Second
	idleConnWindow       = 90 * time.Second
	// Hop-by-hop Upgrade requests (ttyd websockets) are passed straight
	// through by httputil; FlushInterval -1 keeps SSE (/api/events) flowing.
	sseFlushInterval = -1
)

func main() {
	listen := flag.String("listen", envOr("AUTHPROXY_LISTEN", defaultListen), "loopback address to serve the browser on")
	target := flag.String("target", os.Getenv("DASHBOARD_URL"), "dashboard origin, e.g. https://hive.example.com (path is ignored)")
	flag.Parse()

	token := strings.TrimSpace(os.Getenv("DASHBOARD_TOKEN"))
	public := os.Getenv("STREAM_PROFILE") == "public-safe"
	var rp *httputil.ReverseProxy
	var err error
	if public {
		rp, err = newPublicProxy(*target, token)
	} else {
		rp, err = newProxy(*target, token)
	}
	if err != nil {
		slog.Error("authproxy: startup failed", "error", err)
		os.Exit(1)
	}
	srv := &http.Server{Addr: *listen, Handler: newMux(rp), ReadHeaderTimeout: dialTimeout}
	if public {
		slog.Info("authproxy: serving", "listen", *listen, "target", redactURL(*target), "profile", "public-safe: anonymous, no credential, no cookies")
	} else {
		slog.Info("authproxy: serving", "listen", *listen, "target", redactURL(*target), "token", yesNo(token != ""))
	}
	if err := srv.ListenAndServe(); err != nil {
		slog.Error("authproxy: server exited", "error", err)
		os.Exit(1)
	}
}

// newMux wires the proxy's own endpoints. Split from main so a unit test can
// drive readyz without a listener.
//
// healthz is the bind gate entrypoint.sh polls at startup: the process is up
// and listening. Whether the kiosk content the proxy forwards is actually
// fine is a different question, answered by readyz from live traffic.
func newMux(rp *httputil.ReverseProxy) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/-/authproxy/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("/-/authproxy/readyz", func(w http.ResponseWriter, _ *http.Request) {
		v := kiosk.Load()
		if v == nil || v.ok {
			_, _ = w.Write([]byte("ok\n"))
			return
		}
		http.Error(w, fmt.Sprintf("%s since %s", v.reason, v.since.UTC().Format(time.RFC3339)), http.StatusServiceUnavailable)
	})
	mux.Handle("/", readOnly(rp))
	return mux
}

// kioskVerdict is the cached content-health verdict built from live traffic:
// every proxied request that came back from the dashboard marks it ok; an
// upstream failure or a hub login redirect marks it broken with the reason.
// readyz serves the verdict, so polling it costs no extra upstream call.
type kioskVerdict struct {
	ok     bool
	reason string // upstream-unreachable | token-rejected | login-required
	since  time.Time
}

var kiosk atomic.Pointer[kioskVerdict]

func init() { kiosk.Store(&kioskVerdict{ok: true}) }

// markKioskBroken records the first time a failure mode appears; repeats of
// the same reason keep the original timestamp.
func markKioskBroken(reason string) {
	if v := kiosk.Load(); v != nil && !v.ok && v.reason == reason {
		return
	}
	kiosk.Store(&kioskVerdict{ok: false, reason: reason, since: time.Now()})
}

func markKioskOK() {
	if v := kiosk.Load(); v != nil && v.ok {
		return
	}
	kiosk.Store(&kioskVerdict{ok: true})
}

// newProxy builds the reverse proxy. It is split from main so a unit test can
// assert the header is injected and the Host rewritten without a listener.
func newProxy(target, token string) (*httputil.ReverseProxy, error) {
	if target == "" {
		return nil, fmt.Errorf("DASHBOARD_URL (or -target) is required")
	}
	u, err := url.Parse(target)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("DASHBOARD_URL %q must be an absolute http(s) origin", redactURL(target))
	}
	origin := &url.URL{Scheme: u.Scheme, Host: u.Host}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(origin)
			pr.Out.Host = origin.Host
			// Never forward the loopback client's own headers as if they
			// were the user's — this proxy IS the client.
			pr.Out.Header.Del("X-Forwarded-For")
			if token != "" {
				pr.Out.Header.Set("Authorization", "Bearer "+token)
			}
		},
		FlushInterval: sseFlushInterval,
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: dialTimeout}).DialContext,
			ResponseHeaderTimeout: responseHeaderWindow,
			IdleConnTimeout:       idleConnWindow,
			ForceAttemptHTTP2:     true,
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			markKioskBroken("upstream-unreachable")
			slog.Error("authproxy: upstream unreachable", "path", r.URL.Path, "error", err)
			http.Error(w, "dashboard unreachable", http.StatusBadGateway)
		},
	}
	// A hub login redirect means the credential never got the kiosk in: with a
	// token configured that is a rejected or expired DASHBOARD_TOKEN, without
	// one the hub is not serving anonymous content. Surface it (log + readyz)
	// instead of letting Chromium bounce to github.com forever.
	loginReason := "token-rejected"
	if token == "" {
		loginReason = "login-required"
	}
	// Cookies the dashboard sets are scoped to the loopback origin by the
	// browser, which is what we want; nothing else needs rewriting.
	rp.ModifyResponse = func(resp *http.Response) error {
		if loc := resp.Header.Get("Location"); resp.StatusCode/100 == 3 && strings.Contains(loc, "/login") {
			markKioskBroken(loginReason)
			slog.Error("authproxy: upstream redirected to login — DASHBOARD_TOKEN rejected or missing", "path", resp.Request.URL.Path, "location", redactURL(loc), "readyz", loginReason)
			return nil
		}
		markKioskOK()
		return nil
	}
	return rp, nil
}

// newPublicProxy is the STREAM_PROFILE=public-safe variant (hivecommonsfleet,
// hivecommons/hive#15966). Twitch output is public whatever the dashboard's
// authentication, so this proxy makes the kiosk an anonymous visitor by
// construction: it refuses to start with a token, strips any Authorization or
// Cookie the browser sends, and drops Set-Cookie from responses so no session
// can form behind it. The broadcast can then only ever show what the hub
// serves to the anonymous public, never a user's private fleet rows.
func newPublicProxy(target, token string) (*httputil.ReverseProxy, error) {
	if token != "" {
		return nil, fmt.Errorf("DASHBOARD_TOKEN must be unset under STREAM_PROFILE=public-safe")
	}
	rp, err := newProxy(target, "")
	if err != nil {
		return nil, err
	}
	rewrite := rp.Rewrite
	rp.Rewrite = func(pr *httputil.ProxyRequest) {
		rewrite(pr)
		pr.Out.Header.Del("Authorization")
		pr.Out.Header.Del("Cookie")
	}
	modify := rp.ModifyResponse
	rp.ModifyResponse = func(resp *http.Response) error {
		resp.Header.Del("Set-Cookie")
		return modify(resp)
	}
	return rp, nil
}

// readOnly forwards only GET and HEAD. The bearer this proxy injects is the
// spoke's shared dashboard token, which the dashboard treats as an unscoped
// owner; the kiosk is a display and never mutates anything (every POST/PUT/
// DELETE in the SPA is behind an operator click that a kiosk cannot make).
// Refusing other methods here means a compromised renderer — Chromium runs
// --no-sandbox in the pod — can read what the tracker reads but cannot drive
// agent control, config or settings with the owner's authority.
func readOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			next.ServeHTTP(w, r)
		default:
			slog.Warn("authproxy: refused non-read method (kiosk is read-only)", "method", r.Method, "path", r.URL.Path)
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "kiosk proxy is read-only", http.StatusMethodNotAllowed)
		}
	})
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func yesNo(b bool) string {
	if b {
		return "set"
	}
	return "UNSET"
}

// redactURL drops the query so a token someone put in DASHBOARD_URL by
// mistake does not end up in the logs.
func redactURL(s string) string {
	if i := strings.IndexByte(s, '?'); i >= 0 {
		return s[:i] + "?…"
	}
	return s
}

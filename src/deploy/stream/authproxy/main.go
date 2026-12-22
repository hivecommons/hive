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
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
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
	// Readiness reasons, distinct so a probe (or an operator reading its 503
	// body) can tell a dead dashboard from a rejected token (#26046).
	reasonUpstreamUnreachable = "upstream unreachable"
	reasonTokenRejected       = "token rejected"
)

func main() {
	listen := flag.String("listen", envOr("AUTHPROXY_LISTEN", defaultListen), "loopback address to serve the browser on")
	target := flag.String("target", os.Getenv("DASHBOARD_URL"), "dashboard origin, e.g. https://hive.example.com (path is ignored)")
	flag.Parse()

	token := strings.TrimSpace(os.Getenv("DASHBOARD_TOKEN"))
	public := os.Getenv("STREAM_PROFILE") == "public-safe"
	st := newKioskState()
	var rp *httputil.ReverseProxy
	var err error
	if public {
		rp, err = newPublicProxyWithState(*target, token, st)
	} else {
		rp, err = newProxyWithState(*target, token, st)
	}
	if err != nil {
		slog.Error("authproxy: invalid configuration", "error", err)
		os.Exit(1)
	}
	srv := &http.Server{Addr: *listen, Handler: newMux(rp, st), ReadHeaderTimeout: dialTimeout}
	if public {
		slog.Info("authproxy: listening", "listen", *listen, "target", redactURL(*target), "mode", "public-safe: anonymous, no credential, no cookies")
	} else {
		slog.Info("authproxy: listening", "listen", *listen, "target", redactURL(*target), "token", yesNo(token != ""))
	}
	if err := srv.ListenAndServe(); err != nil {
		slog.Error("authproxy: server exited", "error", err)
		os.Exit(1)
	}
}

// newMux wires the proxy behind its health endpoints. Split from main so a
// unit test can drive readyz through real proxied traffic.
//
// /-/authproxy/healthz is the bind signal the entrypoint gates startup on:
// the listener is up. /-/authproxy/readyz is the content signal
// (hivecommons/hive#26046): the cached verdict from live proxied traffic, so
// a kiosk that is rendering a "dashboard unreachable" 502 page or a hub login
// bounce — perfectly healthy by every encoder probe — is visible to the
// watchdog. Before any traffic it answers ok: nothing has failed yet.
func newMux(rp *httputil.ReverseProxy, st *kioskState) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/-/authproxy/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("/-/authproxy/readyz", func(w http.ResponseWriter, _ *http.Request) {
		reason, since := st.verdict()
		if reason == "" {
			_, _ = w.Write([]byte("ok\n"))
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		http.Error(w, fmt.Sprintf("%s since %s", reason, since.UTC().Format(time.RFC3339)), http.StatusServiceUnavailable)
	})
	mux.Handle("/", readOnly(rp))
	return mux
}

// kioskState is the proxy's cached readiness verdict, fed by live traffic:
// every proxied request either clears it (the dashboard answered something
// that was not a login redirect) or records why the kiosk is showing a
// broken page. Reading it costs no extra upstream calls — health probes only
// look at what real kiosk traffic already saw.
type kioskState struct {
	mu     sync.Mutex
	reason string    // "" = healthy; otherwise one of the reason* constants
	since  time.Time // when the current verdict was set (kept across repeats)
}

func newKioskState() *kioskState { return &kioskState{} }

// fail records a failure reason; an unchanged reason keeps its original
// timestamp so "since" shows how long the kiosk has been broken, not how long
// since the most recent request.
func (s *kioskState) fail(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reason == reason {
		return
	}
	s.reason = reason
	s.since = time.Now()
}

// healthy clears the verdict: the dashboard answered and was not a login
// bounce, so whatever failed before has recovered.
func (s *kioskState) healthy() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reason = ""
	s.since = time.Time{}
}

func (s *kioskState) verdict() (reason string, since time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reason, s.since
}

// newProxy builds the reverse proxy. It is split from main so a unit test can
// assert the header is injected and the Host rewritten without a listener.
func newProxy(target, token string) (*httputil.ReverseProxy, error) {
	return newProxyWithState(target, token, newKioskState())
}

// newProxyWithState is newProxy wired to feed a readiness verdict the caller
// holds (main serves it as /-/authproxy/readyz).
func newProxyWithState(target, token string, st *kioskState) (*httputil.ReverseProxy, error) {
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
			// A request the kiosk itself cancelled (page reload, navigation,
			// Chromium restart) says nothing about the dashboard, so it does
			// not poison the readiness verdict; every real upstream failure
			// does (#26046).
			if !errors.Is(err, context.Canceled) {
				st.fail(reasonUpstreamUnreachable)
			}
			slog.Error("authproxy: upstream error", "path", r.URL.Path, "error", err)
			http.Error(w, "dashboard unreachable", http.StatusBadGateway)
		},
	}
	// Cookies the dashboard sets are scoped to the loopback origin by the
	// browser, which is what we want; nothing else needs rewriting.
	rp.ModifyResponse = func(resp *http.Response) error {
		// A hub login redirect means the token was rejected: record it as the
		// readiness verdict (#26046) instead of letting Chromium bounce to
		// github.com forever with no signal anything can act on.
		if loc := resp.Header.Get("Location"); resp.StatusCode/100 == 3 && strings.Contains(loc, "/login") {
			st.fail(reasonTokenRejected)
			slog.Error("authproxy: upstream redirected to login — DASHBOARD_TOKEN rejected or missing", "path", resp.Request.URL.Path, "location", redactURL(loc))
		} else {
			st.healthy()
		}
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
	return newPublicProxyWithState(target, token, newKioskState())
}

// newPublicProxyWithState is newPublicProxy wired to the caller's readiness
// state, so the anonymous kiosk gets the same content signal.
func newPublicProxyWithState(target, token string, st *kioskState) (*httputil.ReverseProxy, error) {
	if token != "" {
		return nil, fmt.Errorf("DASHBOARD_TOKEN must be unset under STREAM_PROFILE=public-safe")
	}
	rp, err := newProxyWithState(target, "", st)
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

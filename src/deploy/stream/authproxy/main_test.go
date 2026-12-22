package main

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"strings"
	"sync/atomic"
	"testing"
)

// resetKiosk points the package-level verdict back to ok; tests run in one
// binary and share the cached readyz state.
func resetKiosk(t *testing.T) {
	t.Helper()
	kiosk.Store(&kioskVerdict{ok: true})
}

// noRedirect is a client that hands the 3xx back instead of following it, so
// the login-redirect test never leaves the loopback test servers.
var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// readyzOf drives the mux exactly as main serves it and returns (status, body).
func readyzOf(t *testing.T, rp *httputil.ReverseProxy) (int, string) {
	t.Helper()
	front := httptest.NewServer(newMux(rp))
	defer front.Close()
	resp, err := noRedirect.Get(front.URL + "/-/authproxy/readyz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(body))
}

func TestProxyInjectsBearerAndRewritesHost(t *testing.T) {
	var got http.Header
	var gotHost string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		gotHost = r.Host
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	rp, err := newProxy(upstream.URL+"/ignored/path?kiosk=1", "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(rp)
	defer front.Close()

	req, _ := http.NewRequest(http.MethodGet, front.URL+"/api/stage-tracker", nil)
	req.Header.Set("Authorization", "Bearer from-browser")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if got.Get("Authorization") != "Bearer s3cret" {
		t.Errorf("Authorization = %q, want the injected token to replace the browser's", got.Get("Authorization"))
	}
	if gotHost != upstream.Listener.Addr().String() {
		t.Errorf("Host = %q, want upstream host", gotHost)
	}
	if got.Get("X-Forwarded-For") != "" {
		t.Errorf("X-Forwarded-For leaked: %q", got.Get("X-Forwarded-For"))
	}
}

func TestReadOnlyForwardsOnlyGetAndHead(t *testing.T) {
	var upstreamMethods []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamMethods = append(upstreamMethods, r.Method)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	rp, err := newProxy(upstream.URL, "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(readOnly(rp))
	defer front.Close()

	do := func(method string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(method, front.URL+"/api/agents/pause", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp
	}

	for _, m := range []string{http.MethodGet, http.MethodHead} {
		if resp := do(m); resp.StatusCode != http.StatusNoContent {
			t.Errorf("%s status = %d, want 204 (forwarded)", m, resp.StatusCode)
		}
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions} {
		resp := do(m)
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s status = %d, want 405 (refused before the token is attached)", m, resp.StatusCode)
		}
		if resp.Header.Get("Allow") != "GET, HEAD" {
			t.Errorf("%s Allow = %q", m, resp.Header.Get("Allow"))
		}
	}
	if len(upstreamMethods) != 2 {
		t.Errorf("upstream saw %v, want only the GET and HEAD", upstreamMethods)
	}
}

func TestProxyRejectsBadTarget(t *testing.T) {
	for _, target := range []string{"", "hive.example.com", "/relative"} {
		if _, err := newProxy(target, ""); err == nil {
			t.Errorf("newProxy(%q) accepted an invalid origin", target)
		}
	}
}

func TestRedactURL(t *testing.T) {
	if got := redactURL("https://h/x?token=abc"); got != "https://h/x?…" {
		t.Errorf("redactURL = %q", got)
	}
}

// TestPublicProxyIsAnonymous pins the public-safe guarantee (#15966): whatever
// the browser holds, the upstream never sees a credential or cookie, and no
// session cookie reaches the kiosk, so the stream can only show the hub's
// anonymous public view.
func TestPublicProxyIsAnonymous(t *testing.T) {
	var got http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		http.SetCookie(w, &http.Cookie{Name: "hive_session", Value: "v"})
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	rp, err := newPublicProxy(upstream.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(readOnly(rp))
	defer front.Close()

	req, _ := http.NewRequest(http.MethodGet, front.URL+"/activity", nil)
	req.Header.Set("Authorization", "Bearer from-browser")
	req.Header.Set("Cookie", "hive_session=owner")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if v := got.Get("Authorization"); v != "" {
		t.Errorf("upstream saw Authorization %q, want none", v)
	}
	if v := got.Get("Cookie"); v != "" {
		t.Errorf("upstream saw Cookie %q, want none", v)
	}
	if v := resp.Header.Get("Set-Cookie"); v != "" {
		t.Errorf("kiosk received Set-Cookie %q, want it dropped", v)
	}
}

func TestPublicProxyRefusesToken(t *testing.T) {
	if _, err := newPublicProxy("https://hub.example", "s3cret"); err == nil {
		t.Fatal("newPublicProxy accepted a DASHBOARD_TOKEN; a public-safe stream must carry none")
	}
}

// TestReadyzTracksUpstreamFailure pins the readiness contract (#26046): readyz
// is a cached verdict from live traffic. An unreachable dashboard turns it 503
// with the upstream-unreachable reason, and the next successful response
// clears it — a probe never costs an extra upstream call, and a blip that
// recovers does not linger.
func TestReadyzTracksUpstreamFailure(t *testing.T) {
	resetKiosk(t)
	// A closed port: the proxy dials it and its ErrorHandler answers 502.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadOrigin := "http://" + ln.Addr().String()
	ln.Close()

	rp, err := newProxy(deadOrigin, "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(newMux(rp))
	defer front.Close()

	if code, body := readyzOf(t, rp); code != http.StatusOK || body != "ok" {
		t.Fatalf("before any traffic: readyz = %d %q, want 200 ok", code, body)
	}
	resp, err := noRedirect.Get(front.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("proxied status = %d, want 502", resp.StatusCode)
	}
	code, body := readyzOf(t, rp)
	if code != http.StatusServiceUnavailable || !strings.HasPrefix(body, "upstream-unreachable") {
		t.Fatalf("after upstream failure: readyz = %d %q, want 503 upstream-unreachable", code, body)
	}
}

// TestReadyzTracksLoginRedirectAndRecovery pins the token case: a hub login
// redirect flips readyz to 503 token-rejected (login-required when no token
// is configured, e.g. the public-safe profile), and a later successful page
// clears it.
func TestReadyzTracksLoginRedirectAndRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, token, wantReason string
	}{
		{"token", "s3cret", "token-rejected"},
		{"anonymous", "", "login-required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetKiosk(t)
			var redirect atomic.Bool
			redirect.Store(true)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if redirect.Load() {
					http.Redirect(w, r, "https://github.com/login", http.StatusFound)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer upstream.Close()

			rp, err := newProxy(upstream.URL, tc.token)
			if err != nil {
				t.Fatal(err)
			}
			front := httptest.NewServer(newMux(rp))
			defer front.Close()

			resp, err := noRedirect.Get(front.URL + "/")
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusFound {
				t.Fatalf("proxied status = %d, want the 302 passed through", resp.StatusCode)
			}
			code, body := readyzOf(t, rp)
			if code != http.StatusServiceUnavailable || !strings.HasPrefix(body, tc.wantReason) {
				t.Fatalf("after login redirect: readyz = %d %q, want 503 %s", code, body, tc.wantReason)
			}

			redirect.Store(false)
			resp, err = noRedirect.Get(front.URL + "/")
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusNoContent {
				t.Fatalf("proxied status = %d, want 204", resp.StatusCode)
			}
			if code, body := readyzOf(t, rp); code != http.StatusOK || body != "ok" {
				t.Fatalf("after recovery: readyz = %d %q, want 200 ok", code, body)
			}
		})
	}
}

// TestHealthzStaysStatic pins the split between the two endpoints: healthz is
// the startup bind gate entrypoint.sh polls and answers ok whatever the kiosk
// content verdict is, so a broken page never blocks the pod from starting.
func TestHealthzStaysStatic(t *testing.T) {
	resetKiosk(t)
	markKioskBroken("token-rejected")
	rp, err := newProxy("http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(newMux(rp))
	defer front.Close()
	resp, err := noRedirect.Get(front.URL + "/-/authproxy/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != "ok" {
		t.Fatalf("healthz = %d %q, want 200 ok regardless of the content verdict", resp.StatusCode, body)
	}
}

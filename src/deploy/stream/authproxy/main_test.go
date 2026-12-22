package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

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

// kioskFront serves the mux main builds (healthz, readyz, the read-only
// proxy) against a real upstream, so readyz can be driven through live
// proxied traffic the way the watchdog polls it.
func kioskFront(t *testing.T, target string) *httptest.Server {
	t.Helper()
	st := newKioskState()
	rp, err := newProxyWithState(target, "", st)
	if err != nil {
		t.Fatal(err)
	}
	return httptest.NewServer(newMux(rp, st))
}

func readyz(t *testing.T, front *httptest.Server) (int, string) {
	t.Helper()
	resp, err := http.Get(front.URL + "/-/authproxy/readyz")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

// TestReadyzStartsOk pins the startup shape: before any traffic the verdict
// is ok (nothing has failed), and healthz keeps its bind-gate semantics.
func TestReadyzStartsOk(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	front := kioskFront(t, upstream.URL)
	defer front.Close()

	if code, body := readyz(t, front); code != http.StatusOK || body != "ok\n" {
		t.Fatalf("readyz before any traffic = %d %q, want 200 ok", code, body)
	}
	resp, err := http.Get(front.URL + "/-/authproxy/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz = %d, want the static 200 the entrypoint gates startup on", resp.StatusCode)
	}
}

// TestReadyzTracksUpstreamUnreachable: a proxied request that cannot reach
// the origin flips readyz to 503 "upstream unreachable" — the kiosk is
// showing the 502 page while every encoder probe stays green (#26046).
func TestReadyzTracksUpstreamUnreachable(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL // the address is only valid while the server runs
	dead.Close()

	front := kioskFront(t, deadURL)
	defer front.Close()

	resp, err := http.Get(front.URL + "/api/stage-tracker")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("proxied status = %d, want 502", resp.StatusCode)
	}
	code, body := readyz(t, front)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("readyz after an upstream failure = %d, want 503", code)
	}
	if !strings.Contains(body, reasonUpstreamUnreachable) {
		t.Fatalf("readyz body = %q, want reason %q", body, reasonUpstreamUnreachable)
	}
}

// TestReadyzTracksTokenRejection: the hub login redirect flips readyz to 503
// "token rejected", distinct from an unreachable upstream.
func TestReadyzTracksTokenRejection(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://hub.example/login?next=/", http.StatusFound)
	}))
	defer upstream.Close()
	front := kioskFront(t, upstream.URL)
	defer front.Close()

	// Do not follow the redirect: the bounce itself is the failure under test.
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, *http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noRedirect.Get(front.URL + "/api/stage-tracker")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("proxied status = %d, want the 302 passed through", resp.StatusCode)
	}
	code, body := readyz(t, front)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("readyz after a login redirect = %d, want 503", code)
	}
	if !strings.Contains(body, reasonTokenRejected) {
		t.Fatalf("readyz body = %q, want reason %q", body, reasonTokenRejected)
	}
}

// TestReadyzRecovers: once the dashboard answers again the verdict clears —
// readyz is a cached view of live traffic, not a latch.
func TestReadyzRecovers(t *testing.T) {
	var rejecting atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rejecting.Load() {
			http.Redirect(w, r, "https://hub.example/login", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	front := kioskFront(t, upstream.URL)
	defer front.Close()

	rejecting.Store(true)
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, *http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noRedirect.Get(front.URL + "/activity")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if code, _ := readyz(t, front); code != http.StatusServiceUnavailable {
		t.Fatalf("readyz while the token is rejected = %d, want 503", code)
	}

	rejecting.Store(false)
	resp, err = http.Get(front.URL + "/activity")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if code, body := readyz(t, front); code != http.StatusOK || body != "ok\n" {
		t.Fatalf("readyz after recovery = %d %q, want 200 ok", code, body)
	}
}

// TestCanceledRequestKeepsVerdictHealthy: Chromium cancels in-flight requests
// on every page reload; a cancellation is not an upstream failure and must
// not flip readyz to "upstream unreachable".
func TestCanceledRequestKeepsVerdictHealthy(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	defer close(release)
	front := kioskFront(t, upstream.URL)
	defer front.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, front.URL+"/api/stage-tracker", nil)
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	// Give the proxy's error handler a moment, then require the verdict to
	// still be clean.
	time.Sleep(250 * time.Millisecond)
	if code, body := readyz(t, front); code != http.StatusOK || body != "ok\n" {
		t.Fatalf("readyz after a cancelled client request = %d %q, want 200 ok (a cancel is not an upstream failure)", code, body)
	}
}

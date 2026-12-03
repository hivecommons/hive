package dashboard

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// A signed-out browser that clicks an advisory digest's export link
// (/api/overview/prs.csv?band=blocked) must get the sign-in page, not a
// dead-end {"error":"unauthorized"} JSON body, and the page must remember the
// export path so the device flow returns there (#21120).
func TestOverviewExportBrowserNavigationServesSignIn(t *testing.T) {
	s := newDirectRouteServer(t, "custom:abc:owner")

	for _, dest := range []string{"document", ""} {
		req := httptest.NewRequest(http.MethodGet, "/api/overview/prs.csv?band=blocked", nil)
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
		if dest != "" {
			req.Header.Set("Sec-Fetch-Dest", dest)
		}
		w := httptest.NewRecorder()
		s.authenticate(recordingHandler(nil, nil)).ServeHTTP(w, req)

		if w.Code != http.StatusUnauthorized {
			t.Fatalf("Sec-Fetch-Dest=%q: status = %d, want 401", dest, w.Code)
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("Sec-Fetch-Dest=%q: Content-Type = %q, want text/html", dest, ct)
		}
		body := w.Body.String()
		if strings.Contains(body, `{"error":"unauthorized"}`) {
			t.Fatalf("Sec-Fetch-Dest=%q: browser navigation must not get the JSON dead end", dest)
		}
		wantNext := `data-next="/api/overview/prs.csv?band=blocked"`
		if !strings.Contains(body, wantNext) || !strings.Contains(body, "Sign in with GitHub") {
			t.Fatalf("Sec-Fetch-Dest=%q: sign-in page must carry %s, got:\n%s", dest, wantNext, body)
		}
	}
}

// A programmatic caller keeps the parseable JSON 401 — fetch/curl/SSE must not
// silently receive an HTML login document.
func TestOverviewExportAPIClientStillGetsJSON401(t *testing.T) {
	s := newDirectRouteServer(t, "custom:abc:owner")

	for name, mutate := range map[string]func(*http.Request){
		"no-accept":         func(*http.Request) {},
		"json-accept":       func(r *http.Request) { r.Header.Set("Accept", "application/json") },
		"sse-fetch-dest":    func(r *http.Request) { r.Header.Set("Sec-Fetch-Dest", "empty") },
		"csv-accept":        func(r *http.Request) { r.Header.Set("Accept", "text/csv") },
		"script-fetch-dest": func(r *http.Request) { r.Header.Set("Sec-Fetch-Dest", "script"); r.Header.Set("Accept", "text/html") },
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/overview/prs.csv?band=blocked", nil)
		mutate(req)
		w := httptest.NewRecorder()
		s.authenticate(recordingHandler(nil, nil)).ServeHTTP(w, req)

		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d, want 401", name, w.Code)
		}
		// http.Error normalizes the body's media type to text/plain; what
		// matters is that the client gets the parseable JSON body, never the
		// sign-in document.
		if ct := w.Header().Get("Content-Type"); strings.Contains(ct, "text/html") {
			t.Fatalf("%s: Content-Type = %q, must not be the sign-in page", name, ct)
		}
		if body := strings.TrimSpace(w.Body.String()); body != `{"error":"unauthorized"}` {
			t.Fatalf("%s: body = %q", name, body)
		}
	}
}

// A write is never a browser navigation target even when it carries an HTML
// Accept header, so a mutation is not answered with a login document.
func TestOverviewExportPOSTKeepsJSON401(t *testing.T) {
	s := newDirectRouteServer(t, "custom:abc:owner")
	req := httptest.NewRequest(http.MethodPost, "/api/overview/prs.json", nil)
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Sec-Fetch-Dest", "document")
	w := httptest.NewRecorder()
	s.authenticate(recordingHandler(nil, nil)).ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), `{"error":"unauthorized"}`) {
		t.Fatalf("POST got %d %q, want the JSON 401", w.Code, w.Body.String())
	}
}

// The device-flow completion returns the browser to the export path, and only
// a same-origin path is accepted (#21120; no open redirect).
func TestGHUserAuthSessionHonorsLocalNextOnly(t *testing.T) {
	s := newDirectRouteServer(t, "custom:abc:owner")

	cases := []struct{ next, want string }{
		{"/api/overview/prs.csv?band=blocked&repo=octo%2Fdemo", "/api/overview/prs.csv?band=blocked&repo=octo%2Fdemo"},
		{"", "/"},
		{"/", "/"},
		{"//evil.example/x", "/"},
		{`/\evil.example/x`, "/"},
		{"https://evil.example/x", "/"},
		{"/ok\r\nSet-Cookie: x=y", "/"},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, "/api/gh-user-auth/session?next="+url.QueryEscape(c.next), nil)
		w := httptest.NewRecorder()
		s.handleGHUserAuthSession(w, req)
		if w.Code != http.StatusFound {
			t.Fatalf("next=%q: status = %d, want 302", c.next, w.Code)
		}
		if got := w.Header().Get("Location"); got != c.want {
			t.Fatalf("next=%q: Location = %q, want %q", c.next, got, c.want)
		}
	}
}

// The plain root sign-in page stays byte-identical to loginPage — the CSP
// script hashes are computed over that const and existing tests pin it.
func TestSignInPageForRootIsUnchanged(t *testing.T) {
	s := newDirectRouteServer(t, "custom:abc:owner")
	for _, next := range []string{"", "/", "//evil.example", "https://evil.example"} {
		if got := s.signInPageFor(next); got != loginPage {
			t.Fatalf("signInPageFor(%q) must serve the unchanged loginPage", next)
		}
	}
}

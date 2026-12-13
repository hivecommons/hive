package hub

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// #7453: on a hosted spoke the Operations tab never recognised a signed-in
// user — /api/contribute/me was 401 for everyone, the owner included — because
// the identity #7364 expects (X-Hive-User from the hub's nginx) never reached
// /api/contribute: the hive-contribute Ingress had no auth-url, and even the
// gated Ingresses got a bare 200 for a public path, before the hub resolved
// the user. Both halves are pinned here.

// publicPathAuthCheck runs the auth-check for hiveID with X-Original-URI set
// to a public path, as the caller (or anonymously when username is "").
func publicPathAuthCheck(t *testing.T, s *HubServer, hiveID, uri, username string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if username == "" {
		req = httptest.NewRequest(http.MethodGet, "/api/saas/auth-check?hive="+hiveID, nil)
	} else {
		req = reqWithUser(http.MethodGet, "/api/saas/auth-check?hive="+hiveID, "", username)
	}
	req.Header.Set("X-Original-URI", uri)
	rec := httptest.NewRecorder()
	s.handleSaaSAuthCheck(rec, req)
	return rec
}

func TestSaaSAuthCheckPublicPathIdentifiesSignedInCaller(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	s := newHandlerHub()
	demotedOwnerFixture(t, s, "spoke-owner", "owned-hive")
	if err := saveSaaSUser(&SaaSUser{GitHubUsername: "reader", Hives: map[string]string{"owned-hive": "read-write"}}); err != nil {
		t.Fatal(err)
	}
	if err := saveSaaSUser(&SaaSUser{GitHubUsername: "stranger", Hives: map[string]string{"other-hive": "owner"}}); err != nil {
		t.Fatal(err)
	}

	// The owner: identified, elevated to owner exactly as on the gated path.
	rec := publicPathAuthCheck(t, s, "owned-hive", "/api/contribute/me", "spoke-owner")
	if rec.Code != http.StatusOK {
		t.Fatalf("owner on a public path: status = %d, want 200 (a public path never refuses)", rec.Code)
	}
	if got := rec.Header().Get("X-Hive-User"); got != "spoke-owner" {
		t.Errorf("X-Hive-User = %q, want spoke-owner — without it /api/contribute/me answers 401 to the hive's own owner (#7453)", got)
	}
	if got := rec.Header().Get("X-Hive-Role"); got != "owner" {
		t.Errorf("X-Hive-Role = %q, want owner (demoted stored role must not mask the true owner, #4081)", got)
	}

	// A user with a grant: identified with that grant.
	rec = publicPathAuthCheck(t, s, "owned-hive", "/api/contribute/me", "reader")
	if rec.Code != http.StatusOK || rec.Header().Get("X-Hive-User") != "reader" || rec.Header().Get("X-Hive-Role") != "read-write" {
		t.Errorf("granted user: status=%d user=%q role=%q, want 200/reader/read-write", rec.Code, rec.Header().Get("X-Hive-User"), rec.Header().Get("X-Hive-Role"))
	}

	// A signed-in user with NO grant on this hive: still identified (it is
	// their own contribution the page shows), with the guest role that grants
	// nothing beyond anonymous — and still 200, never 403, on a public path.
	for _, uri := range []string{"/api/contribute/leaderboard", "/api/gh-user-auth/status", "/auth/return?to=%2Fcontribute%2Fprofile"} {
		rec = publicPathAuthCheck(t, s, "owned-hive", uri, "stranger")
		if rec.Code != http.StatusOK {
			t.Fatalf("grant-less user on public path %s: status = %d, want 200", uri, rec.Code)
		}
		if got := rec.Header().Get("X-Hive-User"); got != "stranger" {
			t.Errorf("grant-less user on %s: X-Hive-User = %q, want stranger", uri, got)
		}
		if got := rec.Header().Get("X-Hive-Role"); got != publicPathGuestRole {
			t.Errorf("grant-less user on %s: X-Hive-Role = %q, want %q", uri, got, publicPathGuestRole)
		}
	}
	// The gated path is still refused for that same user. It returns 401 so
	// ingress-nginx sends the browser to /login, where the hub can render the
	// branded "not authorized for this hive" page rather than a bare nginx 403.
	req := reqWithUser(http.MethodGet, "/api/saas/auth-check?hive=owned-hive", "", "stranger")
	req.Header.Set("X-Original-URI", "/api/config/governor")
	gated := httptest.NewRecorder()
	s.handleSaaSAuthCheck(gated, req)
	if gated.Code != http.StatusUnauthorized {
		t.Errorf("grant-less user on a gated path: status = %d, want 401 login handoff", gated.Code)
	}
}

func TestSaaSAuthCheckPublicPathStaysAnonymousWithoutSession(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	s := newHandlerHub()
	demotedOwnerFixture(t, s, "spoke-owner", "owned-hive")

	for _, uri := range []string{"/api/contribute/me", "/api/contribute/ws", "/contribute/operations", "/api/leaderboard", "/snapshot/x", ssoHandoffPath, knowledgeExportPath, "/api/gh-user-auth/status", "/auth/return?to=%2Fcontribute%2Fprofile"} {
		rec := publicPathAuthCheck(t, s, "owned-hive", uri, "")
		if rec.Code != http.StatusOK {
			t.Errorf("%s anonymous: status = %d, want 200 — the leaderboard and the contributor relay must stay reachable signed out", uri, rec.Code)
		}
		for _, h := range []string{"X-Hive-User", "X-Hive-Role", proxyAuthHeader} {
			if got := rec.Header().Get(h); got != "" {
				t.Errorf("%s anonymous: %s = %q, want unset — an anonymous public request must carry no identity and no proof", uri, h, got)
			}
		}
	}
}

func TestSaaSAuthCheckAuthReturnIsExactPublicPath(t *testing.T) {
	for _, tc := range []struct {
		uri  string
		want bool
	}{
		{"/auth/return", true},
		{"/auth/return?to=%2Fcontribute%2Fprofile", true},
		{"/auth/return/extra", false},
		{"/auth/returning", false},
	} {
		if got := isSaaSPublicPath(tc.uri); got != tc.want {
			t.Errorf("isSaaSPublicPath(%q) = %v, want %v", tc.uri, got, tc.want)
		}
	}
}

// The phone widget's read-only summary must bypass the hub's auth_request gate
// (the widget has no browser session; the spoke authenticates the widget
// token itself), but only that exact path: token mint/revoke and the rest of
// /api/widget stay hub-private.
func TestSaaSAuthCheckWidgetSummaryIsExactPublicPath(t *testing.T) {
	for _, tc := range []struct {
		uri  string
		want bool
	}{
		{"/api/widget/summary", true},
		{"/api/widget/summary?ts=1", true},
		{"/api/widget/token", false},
		{"/api/widget", false},
		{"/api/widget/summary/extra", false},
		{"/api/widget/summaryx", false},
	} {
		if got := isSaaSPublicPath(tc.uri); got != tc.want {
			t.Errorf("isSaaSPublicPath(%q) = %v, want %v", tc.uri, got, tc.want)
		}
	}
}

func TestSaaSAuthCheckGHUserStatusIsOnlyPublicAuthStatus(t *testing.T) {
	for _, tc := range []struct {
		uri  string
		want bool
	}{
		{"/api/gh-user-auth/status", true},
		{"/api/gh-user-auth/status?fresh=1", true},
		{"/api/gh-user-auth/start", false},
		{"/api/gh-user-auth/poll", false},
		{"/api/gh-user-auth/logout", false},
		{"/api/gh-user-auth/status/extra", false},
		{"/api/gh-user-auth/statuses", false},
	} {
		if got := isSaaSPublicPath(tc.uri); got != tc.want {
			t.Errorf("isSaaSPublicPath(%q) = %v, want %v", tc.uri, got, tc.want)
		}
	}
}

func TestContributorLandingFetchesAreExplicitlyClassifiedForSaaSPublicAuth(t *testing.T) {
	raw, err := os.ReadFile("../dashboard/contribute_landing.go")
	if err != nil {
		t.Fatal(err)
	}
	matches := regexp.MustCompile(`fetch\('(/api/[^']*)'`).FindAllSubmatch(raw, -1)
	if len(matches) == 0 {
		t.Fatal("found no contributor landing API fetches to classify")
	}

	publicPrefixes := []string{"/api/contribute", "/api/leaderboard"}
	publicExact := map[string]bool{
		"/api/gh-user-auth/status": true,
		"/api/themes":              true,
	}
	privatePrefixes := []string{"/api/config/governor", "/api/contributors/", "/api/repos/"}
	privateExact := map[string]bool{
		"/api/audit":        true,
		"/api/contributors": true,
		"/api/role":         true,
		"/api/version":      true,
	}
	seen := map[string]bool{}
	for _, match := range matches {
		uri := string(match[1])
		path := uri
		if i := strings.IndexByte(path, '?'); i >= 0 {
			path = path[:i]
		}
		if seen[path] {
			continue
		}
		seen[path] = true
		wantPublic, classified := publicExact[path]
		if !classified {
			for _, prefix := range publicPrefixes {
				if path == prefix || strings.HasPrefix(path, prefix+"/") {
					wantPublic, classified = true, true
					break
				}
			}
		}
		if !classified {
			if privateExact[path] {
				wantPublic, classified = false, true
			}
		}
		if !classified {
			for _, prefix := range privatePrefixes {
				if path == prefix || strings.HasPrefix(path, prefix) {
					wantPublic, classified = false, true
					break
				}
			}
		}
		if !classified {
			t.Fatalf("contributor landing fetch %q is not classified as hub-public or hub-private", path)
		}
		if got := isSaaSPublicPath(uri); got != wantPublic {
			t.Errorf("contributor landing fetch %q: isSaaSPublicPath = %v, want %v", uri, got, wantPublic)
		}
	}
	// #10682: the public footer reads served_sha from /api/contribute/status;
	// /api/version stays private, so fetching it would only ever show anonymous
	// visitors "Hive version unavailable".
	if seen["/api/version"] {
		t.Error("contributor landing must not fetch the hub-private /api/version; use the public /api/contribute/status served_sha")
	}
	if isSaaSPublicPath("/api/version") {
		t.Error("/api/version must stay hub-private")
	}
}

// TestContributeIngressAsksWhoIsCallingButNeverRedirects pins the
// provisioning half: hive-contribute carries the same auth-url and
// auth-response-headers as the page Ingress (so nginx asks the hub and copies
// the identity onto the request) and no auth-signin (the path is public;
// fetch() could not follow the redirect anyway).
func TestContributeIngressAsksWhoIsCallingButNeverRedirects(t *testing.T) {
	for _, useWildcard := range []bool{false, true} {
		blocks := ingressBlocks(t, renderManifestWildcard(t, useWildcard))
		raw, ok := blocks["hive-contribute"]
		if !ok {
			t.Fatalf("useWildcard=%v: no hive-contribute Ingress", useWildcard)
		}
		var doc struct {
			Metadata struct {
				Annotations map[string]string `yaml:"annotations"`
			} `yaml:"metadata"`
		}
		if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatalf("hive-contribute does not parse: %v\n%s", err, raw)
		}
		ann := doc.Metadata.Annotations
		authURL := ann["nginx.ingress.kubernetes.io/auth-url"]
		if !strings.Contains(authURL, "/api/saas/auth-check?hive=hosted-hive-x") || !strings.Contains(authURL, "uri=$request_uri") {
			t.Errorf("useWildcard=%v: hive-contribute has no per-hive auth-url, so X-Hive-User never reaches /api/contribute/me (#7453): %q", useWildcard, authURL)
		}
		if ann["nginx.ingress.kubernetes.io/auth-response-headers"] != "X-Hive-User,X-Hive-Role,X-Hive-Proxy-Auth" {
			t.Errorf("useWildcard=%v: hive-contribute does not copy the identity headers onto the request: %q", useWildcard, ann["nginx.ingress.kubernetes.io/auth-response-headers"])
		}
		if _, has := ann["nginx.ingress.kubernetes.io/auth-signin"]; has {
			t.Errorf("useWildcard=%v: hive-contribute carries auth-signin on a public path", useWildcard)
		}
		if ann["nginx.ingress.kubernetes.io/proxy-read-timeout"] != "3600" {
			t.Errorf("useWildcard=%v: the relay's long-poll timeout was lost", useWildcard)
		}
		// #12111: without an explicit list the Ingress inherits the controller's
		// global custom-http-errors, which includes 403 — and nginx then swaps
		// the spoke's JSON 403 for the error backend's HTML, served as 200, so
		// the "Your contribution" card reported a bug instead of an empty state.
		codes, has := ann["nginx.ingress.kubernetes.io/custom-http-errors"]
		if !has {
			t.Errorf("useWildcard=%v: hive-contribute has no custom-http-errors; it inherits the controller's global list and a JSON 403 on /api/contribute comes back as an HTML 200 (#12111)", useWildcard)
		}
		for _, code := range strings.Split(codes, ",") {
			switch strings.TrimSpace(code) {
			case "401", "403", "404":
				t.Errorf("useWildcard=%v: hive-contribute intercepts %s, a status its handlers answer with JSON on purpose", useWildcard, code)
			}
		}
		if ann["nginx.ingress.kubernetes.io/default-backend"] != "hive-error-pages" {
			t.Errorf("useWildcard=%v: hive-contribute routes intercepted statuses to %q, want hive-error-pages like the page and XHR Ingresses", useWildcard, ann["nginx.ingress.kubernetes.io/default-backend"])
		}
	}
}

// #8294: a containerised contributor fetches its agent.md from
// /api/knowledge/export with its registration token and no browser session.
// The gated Ingress asked the hub, the hub said "not authenticated", and
// auth-signin turned that into a 302 to the login page - so the spoke's own
// registration-token check (#2438, server.go) never ran and every hosted
// contributor started without hive knowledge. The path is public on the hub
// side exactly like /api/contribute: the spoke authenticates it.
func TestSaaSAuthCheckKnowledgeExportPassesToTheSpoke(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	s := newHandlerHub()
	demotedOwnerFixture(t, s, "spoke-owner", "owned-hive")

	// Anonymous (the contributor container): 200 with no identity and no
	// proof, so the spoke sees a bare Authorization: Bearer <registration
	// token> request and applies its own check.
	rec := publicPathAuthCheck(t, s, "owned-hive", knowledgeExportPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("%s anonymous: status = %d, want 200 - a 401 here becomes an auth-signin redirect and the contributor never installs agent.md (#8294)", knowledgeExportPath, rec.Code)
	}
	for _, h := range []string{"X-Hive-User", "X-Hive-Role", proxyAuthHeader} {
		if got := rec.Header().Get(h); got != "" {
			t.Errorf("%s anonymous: %s = %q, want unset", knowledgeExportPath, h, got)
		}
	}

	// A signed-in hub user is still identified on the way through (#7453).
	rec = publicPathAuthCheck(t, s, "owned-hive", knowledgeExportPath, "spoke-owner")
	if rec.Code != http.StatusOK || rec.Header().Get("X-Hive-User") != "spoke-owner" || rec.Header().Get("X-Hive-Role") != "owner" {
		t.Errorf("owner on %s: status=%d user=%q role=%q, want 200/spoke-owner/owner", knowledgeExportPath, rec.Code, rec.Header().Get("X-Hive-User"), rec.Header().Get("X-Hive-Role"))
	}

	// Only the export is public. Its siblings under /api/knowledge (search,
	// facts, vaults) stay behind the hub gate for an anonymous caller.
	for _, uri := range []string{"/api/knowledge", "/api/knowledge/search", "/api/knowledge/facts"} {
		rec = publicPathAuthCheck(t, s, "owned-hive", uri, "")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s anonymous: status = %d, want 401 - only the export is a public path", uri, rec.Code)
		}
	}
}

// The hub relays GitHub App webhooks to the spoke at /api/webhook/github with
// no hub session (#13231). The auth-check must wave exactly that path through
// - with or without a query string - or nginx turns every delivery into an
// auth-signin 302 and the spoke never sees an event. Only that exact path:
// its siblings stay hub-private.
func TestSaaSAuthCheckWebhookRelayIsExactPublicPath(t *testing.T) {
	if spokeWebhookPath != spokeWebhookRelayPath {
		t.Fatalf("relay target %q != auth-check public path %q - the hub would POST to a login redirect", spokeWebhookPath, spokeWebhookRelayPath)
	}
	for _, tc := range []struct {
		uri  string
		want bool
	}{
		{spokeWebhookRelayPath, true},
		{spokeWebhookRelayPath + "?delivery=abc", true},
		{"/api/webhook", false},
		{"/api/webhook/githubx", false},
		{"/api/webhook/github/extra", false},
		{"/api/webhook/linear", false},
	} {
		if got := isSaaSPublicPath(tc.uri); got != tc.want {
			t.Errorf("isSaaSPublicPath(%q) = %v, want %v", tc.uri, got, tc.want)
		}
	}
}

// Through the real handler: an anonymous POST to the relay path gets a bare
// 200 (no identity, no proxy-auth proof) so the spoke runs its own HMAC
// check; a signed-in hub user is still identified on the way through; and a
// sibling path is still gated.
func TestSaaSAuthCheckWebhookRelayPassesToTheSpoke(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	s := newHandlerHub()
	demotedOwnerFixture(t, s, "spoke-owner", "owned-hive")

	rec := publicPathAuthCheck(t, s, "owned-hive", spokeWebhookRelayPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("%s anonymous: status = %d, want 200 - a 401 here becomes an auth-signin redirect and the relayed webhook never reaches the spoke (#13231)", spokeWebhookRelayPath, rec.Code)
	}
	for _, h := range []string{"X-Hive-User", "X-Hive-Role", proxyAuthHeader} {
		if got := rec.Header().Get(h); got != "" {
			t.Errorf("%s anonymous: %s = %q, want unset", spokeWebhookRelayPath, h, got)
		}
	}

	rec = publicPathAuthCheck(t, s, "owned-hive", spokeWebhookRelayPath, "spoke-owner")
	if rec.Code != http.StatusOK || rec.Header().Get("X-Hive-User") != "spoke-owner" || rec.Header().Get("X-Hive-Role") != "owner" {
		t.Errorf("owner on %s: status=%d user=%q role=%q, want 200/spoke-owner/owner", spokeWebhookRelayPath, rec.Code, rec.Header().Get("X-Hive-User"), rec.Header().Get("X-Hive-Role"))
	}

	rec = publicPathAuthCheck(t, s, "owned-hive", "/api/webhook/linear", "")
	if rec.Code == http.StatusOK {
		t.Errorf("/api/webhook/linear anonymous: status = 200, want gated")
	}
}

// A public-path auth-check for a hive whose dashboard token the hub cannot
// resolve still identifies the signed-in caller, but sends NO proxy proof —
// and a strict spoke strips identity without proof, so on /auth/return the
// visitor loops instead of landing on their tab. The gated path warns about
// exactly this once per hive (logSpokeProxyAuthUnresolved); the public path
// must warn too, or the operator sees no signal at all. The hive ID here is
// deliberately absent from the registry so spokeProxyAuthToken resolves to ""
// without touching a cluster.
func TestSaaSAuthCheckPublicPathUnresolvedProofTokenWarns(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	s := newHandlerHub()
	var buf bytes.Buffer
	s.logger = slog.New(slog.NewTextHandler(&buf, nil))
	if err := saveSaaSUser(&SaaSUser{GitHubUsername: "proof-warner", Hives: map[string]string{}}); err != nil {
		t.Fatal(err)
	}

	rec := publicPathAuthCheck(t, s, "auth-return-unresolved-hive", "/auth/return?to=%2Fcontribute%2Fprofile", "proof-warner")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (a public path never refuses)", rec.Code)
	}
	if got := rec.Header().Get("X-Hive-User"); got != "proof-warner" {
		t.Fatalf("X-Hive-User = %q, want proof-warner", got)
	}
	if got := rec.Header().Get(proxyAuthHeader); got != "" {
		t.Fatalf("%s = %q, want unset — the fixture hive has no resolvable token", proxyAuthHeader, got)
	}
	logged := buf.String()
	if !strings.Contains(logged, "auth-return-unresolved-hive") || !strings.Contains(logged, "could not resolve") {
		t.Fatalf("unresolved-token warning must name the hive and the cause; logs:\n%s", logged)
	}
}

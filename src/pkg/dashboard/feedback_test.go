package dashboard

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
)

func TestFeedbackRedactsAndBuildsPrefillURL(t *testing.T) {
	req := feedbackReportRequest{
		Title:              "Bug with token ghp_secret123",
		Description:        "bearer abc.def user@example.com password=opensesame",
		RequestType:        feedbackTypeBug,
		TargetRepo:         feedbackTargetHive,
		IncludeDiagnostics: true,
		Diagnostics:        &feedbackDiagnostics{HiveID: "hive-one", Page: "/?token=secret", Agents: []feedbackAgentDiagnostic{{Name: "scanner", Repo: "private/repo"}}},
	}

	if err := validateFeedbackRequest(&req); err != nil {
		t.Fatal(err)
	}
	sanitizeFeedbackRequest(&req)
	body := buildFeedbackBundleReport(req)
	if strings.Contains(body, "ghp_secret") || strings.Contains(body, "abc.def") || strings.Contains(body, "user@example.com") || strings.Contains(body, "opensesame") || strings.Contains(body, "private/repo") {
		t.Fatalf("feedback body leaked sensitive data:\n%s", body)
	}
	if !strings.Contains(body, "## Diagnostics included") || !strings.Contains(body, "Recent failed /api calls") {
		t.Fatalf("feedback body missing diagnostics disclosure:\n%s", body)
	}
	prefill := feedbackPrefillURL(req, "https://github.com/hivecommons/hive/blob/hive-feedback/feedback-bundles/x/report.md", "")
	if !strings.Contains(prefill, "github.com/hivecommons/hive/issues/new") {
		t.Fatalf("prefill did not target hive repo: %s", prefill)
	}
	u, err := url.Parse(prefill)
	if err != nil {
		t.Fatal(err)
	}
	pb := u.Query().Get("body")
	if strings.Contains(pb, "ghp_secret") || strings.Contains(pb, "private/repo") {
		t.Fatalf("prefill body leaked sensitive data:\n%s", pb)
	}
	if !strings.Contains(pb, "Diagnostic bundle: https://github.com/hivecommons/hive/blob/hive-feedback/") {
		t.Fatalf("prefill body missing bundle link:\n%s", pb)
	}
}

func TestFeedbackSubmitterIdentitySources(t *testing.T) {
	s := NewServer(0, dismissLogger())
	sessionID := s.createUserSession("octocat", "owner")
	oauthReq := httptest.NewRequest(http.MethodPost, "/api/feedback/report", nil)
	oauthReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionID})
	if got := s.feedbackSubmitterIdentity(oauthReq, ""); got.Name != "octocat" || got.GitHubLogin != "octocat" || got.Source != "GitHub dashboard identity" {
		t.Fatalf("oauth identity = %+v", got)
	}

	// A verified session login must win over whatever the form sent: otherwise
	// any signed-in user could attribute feedback to an arbitrary account.
	if got := s.feedbackSubmitterIdentity(oauthReq, "mallory"); got.GitHubLogin != "octocat" || got.Source != "GitHub dashboard identity" {
		t.Fatalf("entered login overrode verified identity = %+v", got)
	}

	enteredReq := httptest.NewRequest(http.MethodPost, "/api/feedback/report", nil)
	if got := s.feedbackSubmitterIdentity(enteredReq, "alice"); got.Name != "alice" || got.GitHubLogin != "alice" || got.Source != feedbackSourceEntered {
		t.Fatalf("entered identity = %+v", got)
	}

	headerReq := httptest.NewRequest(http.MethodPost, "/api/feedback/report", nil)
	headerReq.Header.Set("X-Hive-User", "basic-user")
	if got := s.feedbackSubmitterIdentity(headerReq, ""); got.Name != "basic-user" || got.GitHubLogin != "" || got.Source != "authenticated dashboard user" {
		t.Fatalf("header identity = %+v", got)
	}

	anonReq := httptest.NewRequest(http.MethodPost, "/api/feedback/report", nil)
	if got := s.feedbackSubmitterIdentity(anonReq, ""); got.Name != "an unidentified dashboard user" || got.GitHubLogin != "" {
		t.Fatalf("anonymous identity = %+v", got)
	}
}

func TestFeedbackStatusDoesNotUseOperatorPATCredential(t *testing.T) {
	oldTokenPath := userTokenPath
	t.Cleanup(func() { userTokenPath = oldTokenPath })
	userTokenPath = filepath.Join(t.TempDir(), "gh-user-token")
	if err := os.WriteFile(userTokenPath, []byte("gho_operator"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewServer(0, dismissLogger())
	s.deps = &Dependencies{Config: &config.Config{HiveID: "hive-solo"}}
	req := httptest.NewRequest(http.MethodGet, "/api/feedback/status", nil)
	req.Header.Set("X-Hive-User", "dashboard-user")
	got := s.feedbackAttributionContext(req, "")
	if got.CredentialLogin != "" || got.SubmitterName != "dashboard-user" || got.SubmitterLogin != "" || !got.NeedsIdentity || got.HiveID != "hive-solo" || got.HubName != "hub-less" {
		t.Fatalf("status = %+v", got)
	}
}

func TestFeedbackStatusUsesResolvedCredentialByDeploymentShape(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  config.Config
		auth bool
		want feedbackAttributionContext
	}{
		{
			name: "hub linked",
			cfg:  config.Config{HiveID: "hive-linked", Hub: config.HubConfig{Enabled: true, URL: "https://hub.example"}},
			want: feedbackAttributionContext{HiveID: "hive-linked", HubLinked: true, HubName: "https://hub.example", NeedsIdentity: true, SubmitterName: "an unidentified dashboard user"},
		},
		{
			// Even with a working App installation the issue is never filed by
			// the bot (#1927 zero-scope handoff) — the App only stores the bundle.
			name: "app never becomes the issue credential",
			cfg:  config.Config{HiveID: "hive-hosted", Hub: config.HubConfig{HiveType: ""}, GitHub: config.GitHubConfig{AppID: config.PublicGitHubAppID, InstallationID: 123}},
			auth: true,
			want: feedbackAttributionContext{CredentialLogin: "", HiveID: "hive-hosted", HubName: "hub-less", NeedsIdentity: true, SubmitterName: "an unidentified dashboard user"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewServer(0, dismissLogger())
			s.deps = &Dependencies{Config: &tc.cfg}
			if tc.auth {
				s.deps.GHAppAuth = newSucceedingAppAuth(t, "ghs_status_token")
			}
			got := s.feedbackAttributionContext(httptest.NewRequest(http.MethodGet, "/api/feedback/status", nil), "")
			if got.CredentialLogin != tc.want.CredentialLogin || got.HiveID != tc.want.HiveID || got.HubLinked != tc.want.HubLinked || got.HubName != tc.want.HubName || got.NeedsIdentity != tc.want.NeedsIdentity || got.SubmitterName != tc.want.SubmitterName {
				t.Fatalf("status = %+v want %+v", got, tc.want)
			}
		})
	}
}

func TestFeedbackReportWithoutAppTokenStillReturnsPrefill(t *testing.T) {
	s, _ := apiServer(t)
	body := `{"title":"A useful bug report","description":"Something went wrong in the dashboard","request_type":"bug","target_repo":"docs"}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/feedback/report", strings.NewReader(body))
	markOwnerRequest(req)
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out feedbackReportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK || out.IssueNumber != 0 || out.IssueURL != "" || out.BundleURL != "" || out.Warning == "" {
		t.Fatalf("unexpected response: %+v", out)
	}
	if !strings.Contains(out.BundleMarkdown, "A useful bug report") || !strings.Contains(out.Warning, "Copy the diagnostics") {
		t.Fatalf("unstored bundle must be offered as a download: %+v", out)
	}
	if !strings.Contains(out.PrefillURL, "github.com/hivecommons/docs/issues/new") {
		t.Fatalf("prefill did not target docs repo: %s", out.PrefillURL)
	}
	u, err := url.Parse(out.PrefillURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("title") != "A useful bug report" {
		t.Fatalf("title = %q", q.Get("title"))
	}
	// With the new BundleMarkdown feature, when the bundle cannot be stored,
	// the full diagnostic markdown is included directly in the prefill body.
	if pb := q.Get("body"); !strings.HasPrefix(pb, "Opened by ") || strings.Contains(pb, "Opened by the hive") || !strings.Contains(pb, "Diagnostic bundle (not stored") {
		t.Fatalf("prefill body is wrong:\n%s", pb)
	}
	if len(q.Get("body")) > 6<<10 {
		t.Fatalf("prefill body exceeds cap: %d", len(q.Get("body")))
	}
}

// TestFeedbackReportStoresBundleWithAppTokenAndPrefills covers the hub-less
// path: the bundle is committed with the App installation token and the
// prefilled issue links to it; no issue is ever created by the hive.
func TestFeedbackReportStoresBundleWithAppTokenAndPrefills(t *testing.T) {
	oldBase := feedbackGitHubAPIBase
	t.Cleanup(func() { feedbackGitHubAPIBase = oldBase })
	png := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, make([]byte, 24)...)
	uri := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	var puts []string
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghs_app_token" {
			t.Fatalf("bundle store must use the App installation token, got %q", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issues"):
			t.Fatalf("the hive must never create the issue itself")
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/repos/hivecommons/hive/contents/"):
			var payload map[string]string
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if payload["branch"] != "hive-feedback" {
				t.Fatalf("branch = %q", payload["branch"])
			}
			rel := strings.TrimPrefix(r.URL.Path, "/repos/hivecommons/hive/contents/")
			puts = append(puts, rel)
			_ = json.NewEncoder(w).Encode(map[string]any{"content": map[string]string{"html_url": "https://github.com/hivecommons/hive/blob/hive-feedback/" + rel, "download_url": "https://raw.example/" + rel}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/hivecommons/hive":
			_ = json.NewEncoder(w).Encode(map[string]string{"default_branch": "main"})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/hivecommons/hive/git/ref/heads/main":
			_ = json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": "abc123"}})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/hivecommons/hive/git/refs":
			w.WriteHeader(http.StatusCreated)
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer gh.Close()
	feedbackGitHubAPIBase = func() string { return gh.URL }

	s := NewServer(0, dismissLogger())
	s.deps = &Dependencies{Config: &config.Config{HiveID: "hive-solo", GitHub: config.GitHubConfig{AppID: config.PublicGitHubAppID, InstallationID: 123}}, GHAppAuth: newSucceedingAppAuth(t, "ghs_app_token")}
	body := `{"title":"A useful bug report","description":"Something went wrong in the dashboard","request_type":"bug","target_repo":"hive","screenshots":["` + uri + `"]}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/feedback/report", strings.NewReader(body))
	markOwnerRequest(req)
	req.Header.Set("X-Hive-User", "dashboard-user")
	s.handleFeedbackReport(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out feedbackReportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK || out.Warning != "" || out.IssueNumber != 0 || !strings.Contains(out.BundleURL, "/blob/hive-feedback/feedback-bundles/") || !strings.HasSuffix(out.BundleURL, "/report.md") {
		t.Fatalf("unexpected response: %+v", out)
	}
	if len(puts) != 2 || !strings.HasSuffix(puts[0], "/screenshot-1.png") || !strings.HasSuffix(puts[1], "/report.md") {
		t.Fatalf("stored paths = %v", puts)
	}
	u, err := url.Parse(out.PrefillURL)
	if err != nil {
		t.Fatal(err)
	}
	pb := u.Query().Get("body")
	if !strings.Contains(pb, "Diagnostic bundle: "+out.BundleURL) || !strings.Contains(pb, "Screenshots: 1, in the diagnostic bundle.") {
		t.Fatalf("prefill body does not link the bundle:\n%s", pb)
	}
}

func TestFeedbackReportUsesHubBundleURLWhenHubLinked(t *testing.T) {
	t.Setenv(spoke.EnvHeartbeatKey, "test-heartbeat")
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(feedbackReportResponse{OK: true, BundleURL: "https://github.com/hivecommons/hive/blob/hive-feedback/feedback-bundles/hub-1/report.md"})
	}))
	defer hub.Close()
	s := NewServer(0, dismissLogger())
	s.deps = &Dependencies{Config: &config.Config{HiveID: "hive-one", Hub: config.HubConfig{Enabled: true, URL: hub.URL, HiveType: "hosted"}}}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/feedback/report", strings.NewReader(`{"title":"A useful bug report","description":"Something went wrong in the dashboard","request_type":"bug"}`))
	markOwnerRequest(req)
	s.handleFeedbackReport(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out feedbackReportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK || out.BundleURL == "" || !strings.Contains(out.PrefillURL, url.QueryEscape(out.BundleURL)) {
		t.Fatalf("unexpected response: %+v", out)
	}
}

func TestFeedbackHubRelayCarriesHiveIDEvenWithoutDiagnostics(t *testing.T) {
	t.Setenv(spoke.EnvHeartbeatKey, "test-heartbeat")
	var got feedbackReportRequest
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != feedbackHubIngestPath {
			t.Fatalf("path = %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-heartbeat" {
			t.Fatalf("missing heartbeat bearer")
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		_ = json.NewEncoder(w).Encode(feedbackReportResponse{OK: true, BundleURL: "https://github.com/hivecommons/hive/blob/hive-feedback/feedback-bundles/7/report.md"})
	}))
	defer hub.Close()
	s := NewServer(0, dismissLogger())
	s.deps = &Dependencies{Config: &config.Config{HiveID: "hive-one", Hub: config.HubConfig{Enabled: true, URL: hub.URL, HiveType: "hosted"}}}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/feedback/report", strings.NewReader(`{"title":"A useful bug report","description":"Something went wrong in the dashboard","request_type":"bug","include_diagnostics":false}`))
	markOwnerRequest(req)
	req.Header.Set("X-Hive-User", "dashboard-user")
	s.handleFeedbackReport(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got.HiveID != "hive-one" {
		t.Fatalf("relayed hive_id = %q", got.HiveID)
	}
	if got.Diagnostics != nil {
		t.Fatalf("diagnostics should remain excluded, got %+v", got.Diagnostics)
	}
	if got.Submitter.Name != "dashboard-user" || got.Submitter.Source != "authenticated dashboard user" {
		t.Fatalf("submitter = %+v", got.Submitter)
	}
	if got.CredentialLogin != "" {
		t.Fatalf("relayed feedback must not name a filing credential, got %q", got.CredentialLogin)
	}
}

func TestFeedbackStaticUIWiring(t *testing.T) {
	b, err := os.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(b)
	for _, want := range []string{"data-action=\"openFeedbackModal\"", "id=\"feedback-bug-btn\"", "id=\"feedback-unread-pill\"", "installFeedbackCapture();", "FEEDBACK_DRAFT_KEY", "FEEDBACK_IDENTITY_KEY", "feedbackRedact", "/api/feedback/report", "/api/feedback/status"} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing %q", want)
		}
	}
	for _, removed := range []string{`class="hv-btn btn-primary feedback-fab"`, ".feedback-fab {", "💬 Feedback"} {
		if strings.Contains(html, removed) {
			t.Errorf("index.html still contains removed floating feedback button marker %q", removed)
		}
	}
	if strings.Contains(html, `href="https://github.com/hivecommons/hive/issues"`) {
		t.Fatal("sidebar Report an Issue still links externally instead of opening feedback modal")
	}
	if !strings.Contains(html, `data-action="openFeedbackModal" data-arg0="bug"`) {
		t.Fatal("sidebar Report an Issue does not open the feedback modal on the bug tab")
	}
	open := jsFunctionBody(t, html, "function openFeedbackModal(tab, prefill)")
	if strings.Contains(open, "window.prompt") || strings.Contains(open, "alert(") || strings.Contains(open, "confirm(") {
		t.Fatal("feedback modal uses a native browser dialog")
	}
	for _, want := range []string{
		".feedback-modal { max-width: 720px",
		"max-height: calc(100vh - var(--modal-gap) - var(--modal-gap))",
		".feedback-body { flex:1 1 auto; min-height:0; overflow:hidden; display:flex; flex-direction:column; padding:var(--sp-8);",
		".feedback-body > [role=\"tabpanel\"] { flex:1 1 auto; min-height:0; overflow:auto; }",
		".feedback-footer { flex:0 0 auto; position: sticky; bottom:0;",
		"class=\"feedback-footer\"",
		"class=\"feedback-body\"",
		"class=\"feedback-diagnostics-fieldset\"",
		"id=\"feedback-github-username\"",
		"id=\"feedback-attribution-line\"",
		"Optional. Used only to attribute you in the prefilled issue text; you submit the issue on GitHub as yourself.",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("feedback modal layout missing %q", want)
		}
	}
	if strings.Contains(open, "<details open") {
		t.Fatal("feedback preview should be collapsed by default")
	}
	if !strings.Contains(open, `<details class="feedback-preview-shell">`) {
		t.Fatal("feedback preview details element missing")
	}
	if !strings.Contains(open, "overlay.addEventListener('click', function(e) { if (e.target === overlay) closeFeedbackModal(); });") {
		t.Fatal("feedback modal does not close on backdrop click")
	}
	escapeHandler := regexp.MustCompile(`(?s)function hiveDismissTopOverlay\(\) \{.*?document\.getElementById\('feedback-overlay'\).*?closeFeedbackModal`).FindString(html)
	if escapeHandler == "" {
		t.Fatal("global Escape dismissal path is not wired to closeFeedbackModal")
	}
	submit := jsFunctionBody(t, html, "async function submitFeedbackReport()")
	if !strings.Contains(submit, "fetch('/api/feedback/report'") {
		t.Fatal("feedback submit does not post to the feedback endpoint")
	}
	if !strings.Contains(submit, "feedbackGitHubLogin(rawUsername)") {
		t.Fatal("feedback submit does not validate the entered GitHub username")
	}
	if strings.Contains(submit, "credential_login") || strings.Contains(submit, "GitHub username is required") {
		t.Fatal("feedback submit still requires a username / filing credential; the user files the issue themselves (#1927)")
	}
	if !strings.Contains(submit, "renderFeedbackPrefillResult(data)") {
		t.Fatal("feedback submit does not hand off to the prefilled GitHub issue")
	}
	render := jsFunctionBody(t, html, "function renderFeedbackPrefillResult(data)")
	for _, want := range []string{"window.open(prefill, '_blank')", "data-action=\"copyFeedbackPrefillURL\"", "id=\"feedback-prefill-url\"", "data.bundle_url", "data.bundle_markdown", "copyFeedbackDiagnostics"} {
		if !strings.Contains(render, want) {
			t.Errorf("prefill result handler missing %q (popup-blocked / copyable-link fallback)", want)
		}
	}
	for _, removed := range []string{"Created issue:", "automatic filing", "data.issue_url", "data.fallback_url"} {
		if strings.Contains(submit+render, removed) {
			t.Errorf("feedback UI still promises hive-side issue filing: %q", removed)
		}
	}
	buildPayload := jsFunctionBody(t, html, "async function buildFeedbackPayload()")
	if !strings.Contains(buildPayload, "submitter: { github_login: enteredLogin }") {
		t.Fatal("feedback payload does not include the entered GitHub username")
	}
	if !strings.Contains(html, `id="feedback-bug-btn" data-action="openFeedbackModal" data-arg0="submit"`) {
		t.Fatal("header feedback button must open the report form, not the empty reports tab")
	}
	if !strings.Contains(html, `data-arg0="submit">New report</button>`) {
		t.Fatal("feedback form tab is not labelled New report")
	}
	if !strings.Contains(submit, "' from /api/feedback/report: ' + (data.error || String(raw)") {
		t.Fatal("feedback failure toast must include the HTTP status and the server error message (or the raw non-JSON body)")
	}
	if strings.Contains(submit, "feedbackStripQuery(raw)") {
		t.Fatal("the raw error body must not go through the URL query stripper; it would truncate at ? or #")
	}
	if !strings.Contains(submit, "console.error('feedback submission failed', e)") {
		t.Fatal("submission failures must be logged to the browser console")
	}
	unread := jsFunctionBody(t, html, "function feedbackUnreadCount(items)")
	if !strings.Contains(unread, "updated_at > item.last_seen_updated_at") {
		t.Fatal("feedback unread pill is not derived from updated_at > last_seen_updated_at")
	}
}

func TestFeedbackAttributionLineTemplateNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable: feedback attribution template was not executed")
	}
	b, err := os.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(b)
	script := `const assert = require('node:assert/strict');
let nodes = {
  'feedback-attribution-line': { textContent: '' },
  'feedback-github-username': { value: '' }
};
global.window = { _feedbackStatus: {}, _lastStatus: {} };
global.document = { getElementById(id) { return nodes[id] || null; } };
function feedbackVal(id) { const el = document.getElementById(id); return el ? el.value : ''; }
function feedbackGitHubLogin(login) { login = String(login || '').trim().replace(/^@+/, ''); return /^[A-Za-z0-9](?:[A-Za-z0-9]|-(?=[A-Za-z0-9])){0,38}(?:\[bot\])?$/.test(login) ? login : ''; }
function feedbackMention(login) { login = feedbackGitHubLogin(login); return login ? '@' + login : ''; }
function feedbackHubLabel(status) { return status && status.hub_linked ? ('hub-linked: ' + (status.hub_name || 'hub')) : 'hub-less'; }
` + jsFunctionBody(t, html, "function updateFeedbackAttributionLine()") + `
window._feedbackStatus = { credential_login: '', submitter_login: 'alice', hive_id: 'hive-linked', hub_linked: true, hub_name: 'https://hub.example' };
updateFeedbackAttributionLine();
assert.equal(nodes['feedback-attribution-line'].textContent, 'Opens a prefilled GitHub issue for you to submit as yourself (attributed to @alice) \u00b7 diagnostic bundle stored by the hive\u2019s GitHub App \u00b7 hive hive-linked (hub-linked: https://hub.example)');
window._feedbackStatus = { credential_login: '', submitter_login: '', hive_id: 'hive-solo', hub_linked: false, hub_name: 'hub-less' };
nodes['feedback-github-username'].value = 'bob';
updateFeedbackAttributionLine();
assert.equal(nodes['feedback-attribution-line'].textContent, 'Opens a prefilled GitHub issue for you to submit as yourself (attributed to @bob (self-reported, unverified)) \u00b7 diagnostic bundle stored by the hive\u2019s GitHub App \u00b7 hive hive-solo (hub-less)');
// A credential_login from an older spoke/hub is ignored: the bot never files.
window._feedbackStatus = { credential_login: 'hivecommons-hive[bot]', submitter_login: 'octocat', hive_id: 'hive-solo', hub_linked: false, hub_name: 'hub-less' };
updateFeedbackAttributionLine();
assert.ok(!nodes['feedback-attribution-line'].textContent.includes('hivecommons-hive[bot]'));
assert.ok(nodes['feedback-attribution-line'].textContent.includes('attributed to @octocat'));
nodes['feedback-github-username'].value = '';
window._feedbackStatus = { credential_login: '', submitter_login: '', submitter_name: 'basic-user', hive_id: 'hive-solo', hub_linked: false, hub_name: 'hub-less' };
updateFeedbackAttributionLine();
assert.ok(nodes['feedback-attribution-line'].textContent.includes('attributed to basic-user'));
window._feedbackStatus = { credential_login: '', submitter_login: '', submitter_name: '', hive_id: 'hive-solo', hub_linked: false, hub_name: 'hub-less' };
updateFeedbackAttributionLine();
assert.ok(nodes['feedback-attribution-line'].textContent.includes('attributed to an unidentified dashboard user'));
nodes['feedback-github-username'].value = 'alice--bob';
updateFeedbackAttributionLine();
assert.ok(nodes['feedback-attribution-line'].textContent.includes('attributed to an unidentified dashboard user'));
`
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("node feedback attribution template failed: %v\n%s", err, out)
	}
}

func TestFeedbackDiagnosticDisclosureMatchesPayload(t *testing.T) {
	b, err := os.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(b)
	constBlockStart := strings.Index(html, "const FEEDBACK_DIAGNOSTIC_FIELDS = [")
	if constBlockStart < 0 {
		t.Fatal("missing FEEDBACK_DIAGNOSTIC_FIELDS")
	}
	constBlockEnd := strings.Index(html[constBlockStart:], "    ];")
	if constBlockEnd < 0 {
		t.Fatal("unterminated FEEDBACK_DIAGNOSTIC_FIELDS")
	}
	constBlock := html[constBlockStart : constBlockStart+constBlockEnd]
	keyRe := regexp.MustCompile(`key: '([^']+)'([^}]+)}`)
	var disclosedPayloadKeys []string
	for _, m := range keyRe.FindAllStringSubmatch(constBlock, -1) {
		if strings.Contains(m[2], "optionalProject") || strings.Contains(m[2], "outsideDiagnostics") {
			continue
		}
		disclosedPayloadKeys = append(disclosedPayloadKeys, m[1])
	}
	collect := jsFunctionBody(t, html, "async function collectFeedbackDiagnostics()")
	call := regexp.MustCompile(`feedbackDiagnosticPayloadFromValues\(\{([^;]+)\}\);`).FindStringSubmatch(collect)
	if call == nil {
		t.Fatal("collectFeedbackDiagnostics does not derive its payload from feedbackDiagnosticPayloadFromValues")
	}
	payloadKeyRe := regexp.MustCompile(`([a-z_]+):`)
	var collectedKeys []string
	for _, m := range payloadKeyRe.FindAllStringSubmatch(call[1], -1) {
		collectedKeys = append(collectedKeys, m[1])
	}
	if strings.Join(disclosedPayloadKeys, ",") != strings.Join(collectedKeys, ",") {
		t.Fatalf("disclosure keys %v != diagnostics payload keys %v", disclosedPayloadKeys, collectedKeys)
	}
	for _, want := range []string{"agents[].repo", "agents[].org", "console_errors", "failed_api_calls"} {
		if !strings.Contains(constBlock, "key: '"+want+"'") {
			t.Fatalf("diagnostics disclosure missing %s", want)
		}
	}
	if !strings.Contains(html, "function renderFeedbackDiagnosticsDisclosure()") || !strings.Contains(html, "FEEDBACK_DIAGNOSTIC_FIELDS.map") {
		t.Fatal("diagnostics disclosure is not rendered from FEEDBACK_DIAGNOSTIC_FIELDS")
	}
}

func TestFeedbackMineRequiresAuthAndRefreshesWithoutOperatorPAT(t *testing.T) {
	oldStore := feedbackSubmissionsPath
	oldToken := userTokenPath
	oldBase := feedbackGitHubAPIBase
	t.Cleanup(func() {
		feedbackSubmissionsPath = oldStore
		userTokenPath = oldToken
		feedbackGitHubAPIBase = oldBase
	})
	dir := t.TempDir()
	feedbackSubmissionsPath = filepath.Join(dir, "feedback-submissions.json")
	userTokenPath = filepath.Join(dir, "gh-user-token")
	if err := os.WriteFile(userTokenPath, []byte("ghu_test_token"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := saveFeedbackSubmissions([]feedbackSubmissionRecord{{
		Owner:             "hivecommons",
		Repo:              "hive",
		Number:            42,
		Title:             "Old title",
		State:             "open",
		HTMLURL:           "https://github.com/hivecommons/hive/issues/42",
		SubmittedAt:       "2026-10-01T00:00:00Z",
		UpdatedAt:         "2026-10-01T00:00:00Z",
		LastSeenUpdatedAt: "2026-10-01T00:00:00Z",
	}}); err != nil {
		t.Fatal(err)
	}
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/hivecommons/hive/issues/42" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		if strings.Contains(r.Header.Get("Authorization"), "ghu_test_token") {
			t.Fatalf("status refresh must never use the operator PAT")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"title":      "Updated feedback",
			"state":      "open",
			"html_url":   "https://github.com/hivecommons/hive/issues/42",
			"updated_at": "2026-10-02T00:00:00Z",
			"comments":   3,
		})
	}))
	defer gh.Close()
	feedbackGitHubAPIBase = func() string { return gh.URL }
	s := NewServer(0, dismissLogger())
	s.deps = &Dependencies{Config: &config.Config{}}

	unauth := httptest.NewRecorder()
	s.handleFeedbackMine(unauth, httptest.NewRequest(http.MethodGet, "/api/feedback/mine", nil))
	if unauth.Code != http.StatusForbidden {
		t.Fatalf("unauth status = %d", unauth.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/feedback/mine", nil)
	markOwnerRequest(req)
	rec := httptest.NewRecorder()
	s.handleFeedbackMine(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var got feedbackMineResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Unread != 1 || len(got.Items) != 1 || got.Items[0].Title != "Updated feedback" || got.Items[0].Comments != 3 {
		t.Fatalf("unexpected mine response: %+v", got)
	}

	reqSeen := httptest.NewRequest(http.MethodGet, "/api/feedback/mine?mark_seen=true", nil)
	markOwnerRequest(reqSeen)
	recSeen := httptest.NewRecorder()
	s.handleFeedbackMine(recSeen, reqSeen)
	if recSeen.Code != http.StatusOK {
		t.Fatalf("seen status = %d body=%s", recSeen.Code, recSeen.Body.String())
	}
	reloaded, err := loadFeedbackSubmissions()
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded) != 1 || reloaded[0].LastSeenUpdatedAt != "2026-10-02T00:00:00Z" {
		t.Fatalf("last seen not updated: %+v", reloaded)
	}
}

func TestFeedbackUnreadCount(t *testing.T) {
	got := feedbackUnreadCount([]feedbackSubmissionRecord{
		{UpdatedAt: "2026-10-02T00:00:00Z", LastSeenUpdatedAt: "2026-10-01T00:00:00Z"},
		{UpdatedAt: "2026-10-01T00:00:00Z", LastSeenUpdatedAt: "2026-10-01T00:00:00Z"},
		{UpdatedAt: "", LastSeenUpdatedAt: "2026-10-01T00:00:00Z"},
	})
	if got != 1 {
		t.Fatalf("unread = %s, want 1", strconv.Itoa(got))
	}
}

func TestFeedbackScreenshotsMustBeRealImages(t *testing.T) {
	png := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, make([]byte, 24)...)
	if _, ext, err := decodeFeedbackDataURI("data:image/png;base64," + base64.StdEncoding.EncodeToString(png)); err != nil || ext != "png" {
		t.Fatalf("real png rejected: ext=%q err=%v", ext, err)
	}
	for name, payload := range map[string][]byte{
		"shell": []byte("#!/bin/sh\necho hello\n"),
		"html":  []byte("<html><script>alert(1)</script></html>"),
		"svg":   []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>1</script></svg>`),
	} {
		uri := "data:image/png;base64," + base64.StdEncoding.EncodeToString(payload)
		if _, _, err := decodeFeedbackDataURI(uri); err == nil {
			t.Fatalf("%s payload accepted as image", name)
		}
		req := &feedbackReportRequest{Title: "A useful bug report", Description: "Something went wrong", RequestType: feedbackTypeBug, Screenshots: []string{uri}}
		if err := validateFeedbackRequest(req); err == nil {
			t.Fatalf("%s payload passed request validation", name)
		}
	}
}

func TestFeedbackReportInvalidRequestReturnsSpecificError(t *testing.T) {
	s := &Server{}
	rr := httptest.NewRecorder()
	s.handleFeedbackReport(rr, httptest.NewRequest(http.MethodPost, "/api/feedback/report", strings.NewReader(`{"title":"x","description":"","request_type":"bug"}`)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "description is required") {
		t.Fatalf("body = %s, want specific validation error", rr.Body.String())
	}
}

func TestFetchFeedbackIssueStatusClassifiesHTMLResponse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		want   string
	}{
		{"html 200", http.StatusOK, "non-JSON response (status 200"},
		{"html 503", http.StatusServiceUnavailable, "answered 503: <html>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte("<html>sign in</html>"))
			}))
			defer srv.Close()
			_, err := fetchFeedbackIssueStatus(context.Background(), srv.Client(), srv.URL, "", "hivecommons", "hive", 1)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "invalid character") {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestFeedbackBackoffGrowsAndResets(t *testing.T) {
	var b feedbackBackoff
	now := time.Now()
	if b.blocked(now) {
		t.Fatal("fresh backoff must not block")
	}
	prev := time.Duration(0)
	for i := 0; i < 3; i++ {
		d := b.fail(now)
		if d <= prev {
			t.Fatalf("failure %d: delay %v did not grow past %v", i, d, prev)
		}
		prev = d
		if !b.blocked(now) || b.blocked(now.Add(d)) {
			t.Fatalf("failure %d: blocked window wrong for %v", i, d)
		}
	}
	for i := 0; i < 20; i++ {
		prev = b.fail(now)
	}
	if prev != feedbackRefreshBackoffMax {
		t.Fatalf("delay = %v, want cap %v", prev, feedbackRefreshBackoffMax)
	}
	b.succeed()
	if b.blocked(now) || b.fail(now) != feedbackRefreshBackoffBase {
		t.Fatal("success must reset backoff")
	}
}

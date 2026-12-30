package dashboard

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/adminmcp"
)

// feedbackMCPServer is a spoke whose server-side diagnostics are populated:
// one agent in the published status, a hive ID, and a project repo the agent
// is scoped to.
func feedbackMCPServer(t *testing.T) *Server {
	t.Helper()
	s, deps := apiServer(t)
	deps.Config.HiveID = "hive-one"
	deps.Config.Project.Repos = []string{"myorg/repo1"}
	if a, ok := deps.Config.Agents["scanner"]; ok {
		a.Repos = []string{"myorg/repo1"}
		deps.Config.Agents["scanner"] = a
	}
	s.statusMu.Lock()
	s.status = &StatusPayload{HiveID: "hive-one", Agents: []FrontendAgent{{Name: "scanner", CLI: "claude", Model: "sonnet", State: "working"}}}
	s.statusMu.Unlock()
	return s
}

func TestFeedbackHiveDiagnosticsCollectsServerSideState(t *testing.T) {
	s := feedbackMCPServer(t)
	d := s.feedbackHiveDiagnostics(false)
	if d.HiveID != "hive-one" || d.Hosted || d.HubLinked {
		t.Fatalf("diagnostics = %+v", d)
	}
	if d.Version == "" || d.Commit == "" || d.ACMMLevel == "" {
		t.Fatalf("diagnostics missing build state: %+v", d)
	}
	if d.AgentCount != 1 || len(d.Agents) != 1 {
		t.Fatalf("agents = %+v", d)
	}
	a := d.Agents[0]
	if a.Name != "scanner" || a.Backend != "claude" || a.Model != "sonnet" || a.State != "working" {
		t.Fatalf("agent = %+v", a)
	}
	// Without the opt-in, no project org/repo is disclosed.
	if a.Repo != "" || a.Org != "" || d.IncludeProjectRepos {
		t.Fatalf("project scope leaked without the opt-in: %+v", a)
	}
	// Browser-only fields are left out, not invented.
	if d.BrowserUA != "" || d.BrowserPlatform != "" || d.Page != "" || d.ScreenSize != "" {
		t.Fatalf("browser fields invented: %+v", d)
	}

	withRepos := s.feedbackHiveDiagnostics(true)
	if got := withRepos.Agents[0]; got.Repo != "myorg/repo1" || got.Org != "myorg" || !withRepos.IncludeProjectRepos {
		t.Fatalf("project scope missing with the opt-in: %+v", got)
	}
}

func TestFeedbackHiveDiagnosticsWithoutConfig(t *testing.T) {
	s := NewServer(0, dismissLogger())
	d := s.feedbackHiveDiagnostics(false)
	if d == nil || d.AgentCount != 0 || len(d.Agents) != 0 {
		t.Fatalf("diagnostics = %+v", d)
	}
}

func TestFeedbackPrepareReturnsPrefillAndRedactedDiagnostics(t *testing.T) {
	s := feedbackMCPServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/feedback/prepare", strings.NewReader(`{"title":"A useful bug report","description":"Something went wrong","request_type":"feature","target_repo":"docs","include_diagnostics":true}`))
	req.Header.Set("Content-Type", "application/json")
	markOwnerRequest(req)
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out feedbackPrepareResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK || !out.DiagnosticsIncluded || out.PrefillURL == "" || out.BundleMarkdown == "" {
		t.Fatalf("response = %+v", out)
	}
	if !strings.Contains(out.PrefillURL, "github.com/hivecommons/docs/issues/new") {
		t.Fatalf("prefill targeted the wrong repo: %s", out.PrefillURL)
	}
	u, err := url.Parse(out.PrefillURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("title") != "A useful bug report" {
		t.Fatalf("title = %q", q.Get("title"))
	}
	if q.Get("labels") != "enhancement,user-feedback" {
		t.Fatalf("labels = %q", q.Get("labels"))
	}
	if pb := q.Get("body"); !strings.HasPrefix(pb, "Opened by ") || !strings.Contains(pb, "Diagnostic bundle (not stored - included below)") {
		t.Fatalf("prefill body wrong:\n%s", pb)
	}
	// The diagnostics the form would collect are in the markdown, gathered
	// server-side, and the disclosure table names them.
	for _, want := range []string{"## Diagnostics included", "Agent count", "scanner: backend=claude model=sonnet state=working", "hive-one"} {
		if !strings.Contains(out.BundleMarkdown, want) {
			t.Fatalf("bundle markdown missing %q:\n%s", want, out.BundleMarkdown)
		}
	}
	if strings.Contains(out.BundleMarkdown, "myorg/repo1") {
		t.Fatalf("project scope leaked without the opt-in:\n%s", out.BundleMarkdown)
	}
}

func TestFeedbackPrepareWithoutDiagnostics(t *testing.T) {
	s := feedbackMCPServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/feedback/prepare", strings.NewReader(`{"title":"No diagnostics please","description":"Something went wrong","include_diagnostics":false}`))
	req.Header.Set("Content-Type", "application/json")
	markOwnerRequest(req)
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out feedbackPrepareResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.DiagnosticsIncluded || strings.Contains(out.BundleMarkdown, "## Diagnostics included") || strings.Contains(out.BundleMarkdown, "Agent count") {
		t.Fatalf("diagnostics were included anyway: %+v\n%s", out, out.BundleMarkdown)
	}
	if !strings.Contains(out.PrefillURL, "github.com/hivecommons/hive/issues/new") {
		t.Fatalf("prefill = %s", out.PrefillURL)
	}
}

func TestFeedbackPrepareRejectsInvalidRequest(t *testing.T) {
	s := feedbackMCPServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/feedback/prepare", strings.NewReader(`{"description":"no title","request_type":"bug"}`))
	req.Header.Set("Content-Type", "application/json")
	markOwnerRequest(req)
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestFeedbackReportFillsServerSideDiagnosticsForBareRequests(t *testing.T) {
	s := feedbackMCPServer(t)
	// No GitHub App auth and no hub: the bundle cannot be stored, so the
	// response carries the redacted report as bundle_markdown — which must
	// hold the server-side diagnostics the request never sent.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/feedback/report", strings.NewReader(`{"title":"Bare report","description":"Something went wrong","request_type":"bug","include_diagnostics":true}`))
	req.Header.Set("Content-Type", "application/json")
	markOwnerRequest(req)
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out feedbackReportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Diagnostics included", "Agent count", "scanner: backend=claude model=sonnet state=working"} {
		if !strings.Contains(out.BundleMarkdown, want) {
			t.Fatalf("report missing server-side diagnostics (%q):\n%s", want, out.BundleMarkdown)
		}
	}
	if !strings.Contains(out.PrefillURL, "github.com/hivecommons/hive/issues/new") {
		t.Fatalf("prefill = %s", out.PrefillURL)
	}
}

// TestAdminMCPFeedbackReportPrepare serves the read tool through the admin
// MCP handler end to end: the arguments are validated by the shared helper
// and answered by the prepare endpoint as the caller, with nothing stored.
func TestAdminMCPFeedbackReportPrepare(t *testing.T) {
	s := feedbackMCPServer(t)
	provider := dashboardAdminMCPProvider{server: s, user: "octocat", role: "owner"}
	h := adminmcp.NewHandler(provider)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, adminmcp.EndpointPath, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"feedback_report_prepare","arguments":{"title":"Prepared over MCP","description":"Something went wrong"}}}`))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Result.Content) != 1 {
		t.Fatalf("content = %#v", resp.Result.Content)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(resp.Result.Content[0].Text), &out); err != nil {
		t.Fatal(err)
	}
	// The tool result rides in the data envelope (EncodeResult), the same
	// one adminMCPFeedbackCall unwraps.
	if data, ok := out["data"].(map[string]any); ok {
		out = data
	}
	if out["ok"] != true || out["diagnostics_included"] != true {
		t.Fatalf("out = %#v", out)
	}
	prefill, _ := out["prefill_url"].(string)
	if !strings.Contains(prefill, "github.com/hivecommons/hive/issues/new") {
		t.Fatalf("prefill = %s", prefill)
	}
	markdown, _ := out["bundle_markdown"].(string)
	if !strings.Contains(markdown, "scanner: backend=claude model=sonnet state=working") {
		t.Fatalf("markdown = %s", markdown)
	}
	// The attribution names the MCP caller, never a hive credential.
	if !strings.Contains(markdown, "Opened by octocat from hive hive-one") {
		t.Fatalf("markdown attribution wrong:\n%s", markdown)
	}

	// Invalid arguments are refused before anything is built.
	bad := httptest.NewRecorder()
	h.ServeHTTP(bad, httptest.NewRequest(http.MethodPost, adminmcp.EndpointPath, strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"feedback_report_prepare","arguments":{"description":"no title"}}}`)))
	if !strings.Contains(bad.Body.String(), "title is required") {
		t.Fatalf("bad-args answer = %s", bad.Body.String())
	}
}

// TestAdminMCPFeedbackBundleStore previews and confirms the write operation
// end to end: the bundle is stored on the hive-feedback branch with the App
// installation token, carrying the server-side diagnostics, and the result
// carries the prefilled issue URL that links it. No issue is ever created.
func TestAdminMCPFeedbackBundleStore(t *testing.T) {
	oldBase := feedbackGitHubAPIBase
	t.Cleanup(func() { feedbackGitHubAPIBase = oldBase })
	var storedReport string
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
			if raw, err := base64.StdEncoding.DecodeString(payload["content"]); err == nil {
				storedReport = string(raw)
			}
			rel := strings.TrimPrefix(r.URL.Path, "/repos/hivecommons/hive/contents/")
			_ = json.NewEncoder(w).Encode(map[string]any{"content": map[string]string{"html_url": "https://github.com/hivecommons/hive/blob/hive-feedback/" + rel}})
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

	s := feedbackMCPServer(t)
	s.deps.GHAppAuth = newSucceedingAppAuth(t, "ghs_app_token")
	provider := dashboardAdminMCPProvider{server: s, user: "octocat", role: "owner", ownerVerified: true}
	h := adminmcp.NewHandler(provider,
		adminmcp.WithWritesEnabled(true),
		adminmcp.WithPendingStore(adminmcp.NewMemoryPendingStore()),
		adminmcp.WithActor("octocat"),
		adminmcp.WithHiveID("dashboard"),
	)

	preview := adminMCPFeedbackCall(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"feedback.bundle_store","args":{"title":"Stored over MCP","description":"Something went wrong","request_type":"bug"}}}}`)
	confirmationID, _ := preview["confirmation_id"].(string)
	if confirmationID == "" {
		t.Fatalf("preview = %#v", preview)
	}
	if got, _ := preview["preview"].(map[string]any); got != nil {
		if req, _ := got["request"].(map[string]any); req["path"] != "/api/feedback/report" {
			t.Fatalf("preview request = %#v", req)
		}
	}
	confirm := adminMCPFeedbackCall(t, h, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_confirm","arguments":{"confirmation_id":"`+confirmationID+`"}}}`)
	if confirm["type"] != "write_result" {
		t.Fatalf("confirm = %#v", confirm)
	}
	result, _ := confirm["result"].(map[string]any)
	if result["ok"] != true {
		t.Fatalf("result = %#v", result)
	}
	bundleURL, _ := result["bundle_url"].(string)
	if !strings.Contains(bundleURL, "/blob/hive-feedback/feedback-bundles/") {
		t.Fatalf("bundle_url = %q", bundleURL)
	}
	prefill, _ := result["prefill_url"].(string)
	pu, err := url.Parse(prefill)
	if err != nil {
		t.Fatal(err)
	}
	// The prefill URL is query-encoded, so the link is asserted on the
	// decoded body, the way the form's own tests read it.
	if pb := pu.Query().Get("body"); !strings.Contains(pb, "Diagnostic bundle: "+bundleURL) {
		t.Fatalf("prefill does not link the bundle: %s", pb)
	}
	// The stored report carries the diagnostics the caller never typed.
	for _, want := range []string{"## Diagnostics included", "scanner: backend=claude model=sonnet state=working", "Opened by octocat"} {
		if !strings.Contains(storedReport, want) {
			t.Fatalf("stored report missing %q:\n%s", want, storedReport)
		}
	}
}

func adminMCPFeedbackCall(t *testing.T, h *adminmcp.Handler, body string) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, adminmcp.EndpointPath, strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Error != nil {
		t.Fatalf("rpc error: %s", resp.Error.Message)
	}
	if len(resp.Result.Content) != 1 {
		t.Fatalf("content = %#v", resp.Result.Content)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(resp.Result.Content[0].Text), &out); err != nil {
		t.Fatal(err)
	}
	// Every tool result rides in the data envelope (EncodeResult), the same
	// one confirmationID digs confirmation_id out of.
	if data, ok := out["data"].(map[string]any); ok {
		out = data
	}
	return out
}

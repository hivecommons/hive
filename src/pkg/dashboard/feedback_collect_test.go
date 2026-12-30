package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// postFeedbackReport drives POST /api/feedback/report as a marked owner.
func postFeedbackReport(t *testing.T, s *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/feedback/report", strings.NewReader(body))
	markOwnerRequest(req)
	s.mux.ServeHTTP(rec, req)
	return rec
}

// TestFeedbackReportCollectsHiveDiagnosticsServerSide covers the admin MCP
// path (#28612): a request with collect_diagnostics and no diagnostics of its
// own gets the hive-side fields — version, commit, channel, ACMM level, hive
// ID, hosted and hub-linked flags, agents with backend, model and state —
// filled by the hive, while browser-only fields stay absent.
func TestFeedbackReportCollectsHiveDiagnosticsServerSide(t *testing.T) {
	s, deps := apiServer(t)
	deps.Config.HiveID = "hive-mcp"
	level := 4
	deps.Config.ACMMLevel = &level
	s.UpdateStatus(&StatusPayload{
		HiveID: "hive-mcp",
		Agents: []FrontendAgent{
			{Name: "scanner", State: "idle", CLI: "claude", Model: "sonnet"},
			{Name: "reviewer", State: "working", CLI: "copilot", Model: "opus"},
		},
	})
	body := `{"title":"MCP report","description":"Something is wrong","request_type":"bug","target_repo":"hive","include_diagnostics":true,"collect_diagnostics":true}`
	rec := postFeedbackReport(t, s, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out feedbackReportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	// No App token in these tests, so the bundle comes back as markdown.
	md := out.BundleMarkdown
	for _, want := range []string{
		"| Version | " + versionShort + " |",
		"| Commit | " + versionHash + " |",
		"| ACMM Level | 4 |",
		"| Hive ID | hive-mcp |",
		"| Hosted | false |",
		"| Agent count | 2 |",
		"scanner: backend=claude model=sonnet state=idle",
		"reviewer: backend=copilot model=opus state=working",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("collected diagnostics missing %q in:\n%s", want, md)
		}
	}
	if strings.Contains(md, "Browser UA") || strings.Contains(md, "| Page |") {
		t.Fatalf("browser-only fields must be left out, not invented:\n%s", md)
	}
	// Project org/repos are opt-in, as in the form.
	if strings.Contains(md, "org=") || strings.Contains(md, "repo=") {
		t.Fatalf("project repos included without the opt-in:\n%s", md)
	}
}

func TestFeedbackReportCollectedDiagnosticsIncludeProjectReposWhenAsked(t *testing.T) {
	s, deps := apiServer(t)
	deps.Config.HiveID = "hive-mcp"
	deps.Config.Project.Org = "myorg"
	s.UpdateStatus(&StatusPayload{
		HiveID: "hive-mcp",
		Agents: []FrontendAgent{{Name: "scanner", State: "idle", CLI: "claude", Model: "sonnet"}},
	})
	body := `{"title":"MCP report","description":"Something is wrong","request_type":"bug","include_diagnostics":true,"collect_diagnostics":true,"diagnostics":{"include_project_repos":true}}`
	rec := postFeedbackReport(t, s, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out feedbackReportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.BundleMarkdown, "scanner: backend=claude model=sonnet state=idle org=myorg") {
		t.Fatalf("project org/repos not included on opt-in:\n%s", out.BundleMarkdown)
	}
}

func TestFeedbackReportCollectDiagnosticsRequiresIncludeDiagnostics(t *testing.T) {
	s, _ := apiServer(t)
	s.UpdateStatus(&StatusPayload{HiveID: "hive-mcp", Agents: []FrontendAgent{{Name: "scanner", State: "idle", CLI: "claude", Model: "sonnet"}}})
	body := `{"title":"MCP report","description":"Something is wrong","request_type":"bug","include_diagnostics":false,"collect_diagnostics":true}`
	rec := postFeedbackReport(t, s, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out feedbackReportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.BundleMarkdown, "scanner: backend=") || strings.Contains(out.BundleMarkdown, "## Diagnostics included") {
		t.Fatalf("diagnostics collected although include_diagnostics is false:\n%s", out.BundleMarkdown)
	}
}

// TestFeedbackReportCollectedFieldsDoNotOverrideCallerValues pins the merge
// rule: a field the request already carries wins, so the dashboard form —
// which sends its own browser-collected copy — is unchanged.
func TestFeedbackReportCollectedFieldsDoNotOverrideCallerValues(t *testing.T) {
	s, deps := apiServer(t)
	deps.Config.HiveID = "hive-server-side"
	s.UpdateStatus(&StatusPayload{HiveID: "hive-server-side", Agents: []FrontendAgent{{Name: "scanner", State: "idle", CLI: "claude", Model: "sonnet"}}})
	body := `{"title":"Form report","description":"Something is wrong","request_type":"bug","include_diagnostics":true,"collect_diagnostics":true,"diagnostics":{"version":"1.2.3","hive_id":"hive-form","agents":[{"name":"form-agent","backend":"claude","model":"haiku","state":"idle"}]}}`
	rec := postFeedbackReport(t, s, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out feedbackReportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| Version | 1.2.3 |", "| Hive ID | hive-form |", "form-agent: backend=claude model=haiku state=idle"} {
		if !strings.Contains(out.BundleMarkdown, want) {
			t.Fatalf("caller value not preserved, missing %q in:\n%s", want, out.BundleMarkdown)
		}
	}
	if strings.Contains(out.BundleMarkdown, "scanner: backend=") {
		t.Fatalf("collected agents replaced the caller's list:\n%s", out.BundleMarkdown)
	}
}

// TestFeedbackReportWithoutCollectDiagnosticsIsUnchanged pins that the form's
// own requests — no collect_diagnostics — never gain server-side fields.
func TestFeedbackReportWithoutCollectDiagnosticsIsUnchanged(t *testing.T) {
	s, deps := apiServer(t)
	deps.Config.HiveID = "hive-server-side"
	s.UpdateStatus(&StatusPayload{HiveID: "hive-server-side", Agents: []FrontendAgent{{Name: "scanner", State: "idle", CLI: "claude", Model: "sonnet"}}})
	body := `{"title":"Form report","description":"Something is wrong","request_type":"bug","include_diagnostics":true}`
	rec := postFeedbackReport(t, s, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out feedbackReportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.BundleMarkdown, "| Version |") || strings.Contains(out.BundleMarkdown, "scanner: backend=") {
		t.Fatalf("diagnostics appeared without collect_diagnostics:\n%s", out.BundleMarkdown)
	}
}

// TestCollectHiveFeedbackDiagnosticsHostedAndHubLinked checks the two flags
// the browser can only guess: hosted comes from the hive's own
// dashboard.hub_proxied, hub-linked from its hub view.
func TestCollectHiveFeedbackDiagnosticsHostedAndHubLinked(t *testing.T) {
	s, deps := apiServer(t)
	deps.Config.HiveID = "hive-flags"
	deps.Config.Dashboard.HubProxied = true
	deps.Config.Hub = config.HubConfig{Enabled: true, URL: "https://hub.example"}
	d := s.collectHiveFeedbackDiagnostics(false)
	if !d.Hosted {
		t.Fatalf("hosted = %v, want true for a hub-proxied hive", d.Hosted)
	}
	if !d.HubLinked {
		t.Fatalf("hub linked = %v, want true for a hub-linked hive", d.HubLinked)
	}
	if d.Version != versionShort || d.Commit != versionHash {
		t.Fatalf("version/commit = %q/%q, want %q/%q", d.Version, d.Commit, versionShort, versionHash)
	}
	if d.Channel != currentReleaseChannel() {
		t.Fatalf("channel = %q, want %q", d.Channel, currentReleaseChannel())
	}
}

// TestAdminMCPFeedbackReportPreparesReport runs the whole path a caller takes
// (#28612): write_preview discloses the diagnostics and stores nothing,
// write_confirm executes the form's own endpoint as the caller, and the result
// carries the prefilled GitHub link plus the hive-collected diagnostics. The
// hive creates no issue.
func TestAdminMCPFeedbackReportPreparesReport(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
	s := NewServerWithAuth(0, "secret", dismissLogger())
	deps := testDeps(t)
	deps.Config.HiveID = "hive-mcp"
	s.RegisterAPI(deps)
	s.UpdateStatus(&StatusPayload{
		HiveID: "hive-mcp",
		Agents: []FrontendAgent{{Name: "scanner", State: "idle", CLI: "claude", Model: "sonnet"}},
	})
	h := s.authenticate(s.roleEnforcement(s.securityHeaders(s.mux)))
	caller := adminMCPAs(t, h, map[string]string{"X-Hive-User": "alice", "X-Hive-Role": config.RoleReadWrite, proxyAuthHeader: "secret"})

	preview := caller(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"feedback.report","args":{"title":"Widget crashes when clicked","description":"It crashes.","type":"bug"}}}}`)
	if !strings.Contains(preview, "agents with backend, model and state") || !strings.Contains(preview, "the hive never creates the issue") {
		t.Fatalf("preview does not disclose the report:\n%s", preview)
	}
	id := confirmationID(t, preview)
	result := caller(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_confirm","arguments":{"confirmation_id":"` + id + `"}}}`)
	if !strings.Contains(result, `"write_result"`) {
		t.Fatalf("confirm = %s", result)
	}
	if !strings.Contains(result, "github.com/hivecommons/hive/issues/new") {
		t.Fatalf("result carries no prefilled link:\n%s", result)
	}
	// No App token in this test, so the bundle comes back as markdown with
	// the hive-collected diagnostics in it.
	if !strings.Contains(result, "scanner: backend=claude model=sonnet state=idle") || !strings.Contains(result, "| Hive ID | hive-mcp |") {
		t.Fatalf("result carries no hive-side diagnostics:\n%s", result)
	}
	if strings.Contains(result, "Browser UA") {
		t.Fatalf("browser-only fields must be left out:\n%s", result)
	}
}

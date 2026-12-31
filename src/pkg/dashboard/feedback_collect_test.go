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

// postFeedbackPrepare drives POST /api/feedback/prepare as a marked owner.
func postFeedbackPrepare(t *testing.T, s *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/feedback/prepare", strings.NewReader(body))
	markOwnerRequest(req)
	s.mux.ServeHTTP(rec, req)
	return rec
}

// feedbackDiagnosticsServer is a spoke with a known hive ID, org and agent.
func feedbackDiagnosticsServer(t *testing.T) *Server {
	t.Helper()
	s, deps := apiServer(t)
	deps.Config.HiveID = "hive-server-side"
	deps.Config.Project.Org = "myorg"
	level := 4
	deps.Config.ACMMLevel = &level
	s.UpdateStatus(&StatusPayload{
		HiveID: "hive-server-side",
		Agents: []FrontendAgent{{Name: "scanner", State: "idle", CLI: "claude", Model: "sonnet"}},
	})
	return s
}

// forbidFeedbackGitHub gives s a working App token and fails the test on any
// GitHub request, so "stores nothing" is asserted and not only assumed.
func forbidFeedbackGitHub(t *testing.T, s *Server) {
	t.Helper()
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(gh.Close)
	oldBase := feedbackGitHubAPIBase
	t.Cleanup(func() { feedbackGitHubAPIBase = oldBase })
	feedbackGitHubAPIBase = func() string { return gh.URL }
	s.deps.GHAppAuth = newSucceedingAppAuth(t, "ghs_app_token")
}

// TestFeedbackPrepareReturnsDiagnosticsAndStoresNothing: prepare returns the
// diagnostics values and the prefilled link, with no request to GitHub even
// when the hive holds a token that could store a bundle.
func TestFeedbackPrepareReturnsDiagnosticsAndStoresNothing(t *testing.T) {
	s := feedbackDiagnosticsServer(t)
	forbidFeedbackGitHub(t, s)
	rec := postFeedbackPrepare(t, s, `{"title":"MCP report","description":"It broke, token=abc123","request_type":"feature","target_repo":"docs","include_diagnostics":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out feedbackPrepareResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	d := out.Diagnostics
	if d == nil || d.HiveID != "hive-server-side" || d.ACMMLevel != "4" || d.Version != versionShort || d.Commit != versionHash || d.AgentCount != 1 || len(d.Agents) != 1 {
		t.Fatalf("diagnostics = %+v", d)
	}
	if a := d.Agents[0]; a.Name != "scanner" || a.Backend != "claude" || a.Model != "sonnet" || a.State != "idle" || a.Repo != "" || a.Org != "" {
		t.Fatalf("agent = %+v", a)
	}
	if d.BrowserUA != "" || d.Page != "" {
		t.Fatalf("browser-only fields must be left out: %+v", d)
	}
	if !strings.Contains(out.BundleMarkdown, "scanner: backend=claude model=sonnet state=idle") || strings.Contains(out.BundleMarkdown, "abc123") {
		t.Fatalf("markdown:\n%s", out.BundleMarkdown)
	}
	if !strings.HasPrefix(out.PrefillURL, "https://github.com/hivecommons/docs/issues/new?") {
		t.Fatalf("prefill = %s", out.PrefillURL)
	}
}

func TestFeedbackPrepareOptions(t *testing.T) {
	s := feedbackDiagnosticsServer(t)
	forbidFeedbackGitHub(t, s)
	for name, tc := range map[string]struct {
		options         string
		wantDiagnostics bool
		wantOrg         string
	}{
		"no diagnostics": {`"include_diagnostics":false,"include_project_repos":true`, false, ""},
		"project repos":  {`"include_diagnostics":true,"include_project_repos":true`, true, "myorg"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := postFeedbackPrepare(t, s, `{"title":"t","description":"d","request_type":"bug",`+tc.options+`}`)
			var out feedbackPrepareResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
				t.Fatalf("status = %d err=%v body=%s", rec.Code, err, rec.Body.String())
			}
			if (out.Diagnostics != nil) != tc.wantDiagnostics {
				t.Fatalf("diagnostics = %+v", out.Diagnostics)
			}
			if tc.wantDiagnostics && out.Diagnostics.Agents[0].Org != tc.wantOrg {
				t.Fatalf("agent = %+v", out.Diagnostics.Agents[0])
			}
			if !tc.wantDiagnostics && strings.Contains(out.BundleMarkdown, "scanner") {
				t.Fatalf("diagnostics leaked into the report:\n%s", out.BundleMarkdown)
			}
		})
	}
	for _, body := range []string{`{`, `{"description":"d","request_type":"bug"}`, `{"title":"t","description":"d"}`} {
		if rec := postFeedbackPrepare(t, s, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d", body, rec.Code)
		}
	}
}

// TestFeedbackReportRefusesDiagnosticsNobodySaw is the consent rule (#28867):
// asking for diagnostics without sending their values is refused before
// anything is stored, and the refusal says how to preview and send them.
func TestFeedbackReportRefusesDiagnosticsNobodySaw(t *testing.T) {
	s := feedbackDiagnosticsServer(t)
	forbidFeedbackGitHub(t, s)
	for name, options := range map[string]string{
		"include only":              `"include_diagnostics":true`,
		"include and collect":       `"include_diagnostics":true,"collect_diagnostics":true`,
		"collect only":              `"include_diagnostics":false,"collect_diagnostics":true`,
		"null object":               `"include_diagnostics":true,"diagnostics":null`,
		"empty object":              `"include_diagnostics":true,"diagnostics":{}`,
		"project opt-in, no values": `"include_diagnostics":true,"collect_diagnostics":true,"diagnostics":{"include_project_repos":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := postFeedbackReport(t, s, `{"title":"t","description":"d","request_type":"bug",`+options+`}`)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "/api/feedback/prepare") || !strings.Contains(rec.Body.String(), "feedback_report_prepare") {
				t.Fatalf("refusal does not say how to preview: %s", rec.Body.String())
			}
		})
	}
}

// TestFeedbackReportCarriesOnlySentDiagnostics: the report has the values the
// request carries and none from the hive's own state, even when an old caller
// still sets collect_diagnostics.
func TestFeedbackReportCarriesOnlySentDiagnostics(t *testing.T) {
	s := feedbackDiagnosticsServer(t)
	for _, collect := range []string{"", `"collect_diagnostics":true,`} {
		rec := postFeedbackReport(t, s, `{"title":"t","description":"d","request_type":"bug","include_diagnostics":true,`+collect+`"diagnostics":{"version":"1.2.3"}}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
		}
		var out feedbackReportResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.BundleMarkdown, "| Version | 1.2.3 |") {
			t.Fatalf("sent value missing:\n%s", out.BundleMarkdown)
		}
		if strings.Contains(out.BundleMarkdown, "scanner") || strings.Contains(out.BundleMarkdown, "| ACMM Level | 4 |") {
			t.Fatalf("the hive added diagnostics nobody saw:\n%s", out.BundleMarkdown)
		}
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

// adminMCPData unwraps the data envelope of one tool result.
func adminMCPData(t *testing.T, answer string) map[string]any {
	t.Helper()
	var out struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(answer), &out); err != nil || out.Data == nil {
		t.Fatalf("answer = %s (%v)", answer, err)
	}
	return out.Data
}

func feedbackMCPCaller(t *testing.T) func(string) string {
	t.Helper()
	s := NewServerWithAuth(0, "secret", dismissLogger())
	deps := testDeps(t)
	deps.Config.HiveID = "hive-mcp"
	s.RegisterAPI(deps)
	s.UpdateStatus(&StatusPayload{
		HiveID: "hive-mcp",
		Agents: []FrontendAgent{{Name: "scanner", State: "idle", CLI: "claude", Model: "sonnet"}},
	})
	h := s.authenticate(s.roleEnforcement(s.securityHeaders(s.mux)))
	return adminMCPAs(t, h, map[string]string{"X-Hive-User": "alice", "X-Hive-Role": config.RoleReadWrite, proxyAuthHeader: "secret"})
}

// TestAdminMCPFeedbackPrepareThenReport runs the whole consent path (#28867):
// prepare returns the values, write_preview shows the same values and stores
// nothing, and write_confirm sends exactly those.
func TestAdminMCPFeedbackPrepareThenReport(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
	caller := feedbackMCPCaller(t)

	prepared := adminMCPData(t, caller(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"feedback_report_prepare","arguments":{"title":"Widget crashes","description":"It crashes.","type":"bug"}}}`))
	diagnostics, err := json.Marshal(prepared["diagnostics"])
	if err != nil || !strings.Contains(string(diagnostics), `"name":"scanner"`) || !strings.Contains(string(diagnostics), `"hive_id":"hive-mcp"`) {
		t.Fatalf("prepared diagnostics = %s (%v)", diagnostics, err)
	}

	report := func(id, extra string) string {
		return caller(`{"jsonrpc":"2.0","id":` + id + `,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"feedback.report","args":{"title":"Widget crashes","description":"It crashes.","type":"bug"` + extra + `}}}}`)
	}
	if refused := report("2", `,"include_diagnostics":true`); !strings.Contains(refused, "feedback_report_prepare") || strings.Contains(refused, "confirmation_id") {
		t.Fatalf("diagnostics without values were not refused:\n%s", refused)
	}

	preview := report("3", `,"diagnostics":`+string(diagnostics))
	if !strings.Contains(preview, "scanner") || !strings.Contains(preview, "the hive never creates the issue") {
		t.Fatalf("preview does not show the values:\n%s", preview)
	}
	result := caller(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"write_confirm","arguments":{"confirmation_id":"` + confirmationID(t, preview) + `"}}}`)
	for _, want := range []string{`"write_result"`, "github.com/hivecommons/hive/issues/new", "scanner: backend=claude model=sonnet state=idle", "| Hive ID | hive-mcp |"} {
		if !strings.Contains(result, want) {
			t.Fatalf("result missing %q:\n%s", want, result)
		}
	}
}

// TestAdminMCPFeedbackPrepareWorksWithWritesOff: preparing stores nothing, so
// the writes switch does not apply to it.
func TestAdminMCPFeedbackPrepareWorksWithWritesOff(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "0")
	caller := feedbackMCPCaller(t)
	out := adminMCPData(t, caller(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"feedback_report_prepare","arguments":{"title":"t","description":"d","type":"bug","include_diagnostics":false}}}`))
	if link, _ := out["prefill_url"].(string); !strings.Contains(link, "/issues/new?") {
		t.Fatalf("out = %+v", out)
	}
	if _, has := out["diagnostics"]; has {
		t.Fatalf("diagnostics returned although left out: %+v", out)
	}
}

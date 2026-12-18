package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

func TestAdminMCPACMMPreviewConfirm(t *testing.T) {
	s, owner, member, creates := acmmMCPFixture(t)
	read := owner(codeScanningMCPCall("acmm_evaluation_read", `{"repo":"myorg/repo1","refresh":true}`))
	for _, want := range []string{`"last_evaluated_at":`, `"name":"Agent instruction file"`, `"level":2`, `"passed":false`, `"recommend":"skip"`, `"recommend_reason":"Not used here"`} {
		if !strings.Contains(read, want) || strings.Contains(read, `"repo":"repo2"`) {
			t.Fatalf("filtered evaluation missing %s or leaked repo2: %s", want, read)
		}
	}

	preview := codeScanningMCPCall("write_preview", `{"operation":"acmm.file_issues","args":{"repo":"myorg/repo1","all_recommended":true,"levels":[2]}}`)
	if out := member(preview); !strings.Contains(out, "owner access required") {
		t.Fatalf("member preview = %s", out)
	}
	out := owner(preview)
	id := confirmationID(t, out)
	for _, want := range []string{`"action":"reuse"`, `"issue_number":17`, `"action":"create"`, `"action":"skip"`, "Not used here", "ai-fix-requested"} {
		if !strings.Contains(out, want) {
			t.Fatalf("preview missing %s: %s", want, out)
		}
	}
	if creates.Load() != 0 {
		t.Fatalf("preview made %d creates", creates.Load())
	}
	// A direct POST requires both a verified owner and a server-issued preview.
	for _, verified := range []bool{false, true} {
		req := httptest.NewRequest(http.MethodPost, "/api/acmm/issues", strings.NewReader(`{"preview_id":"not-issued"}`))
		req.Header.Set("X-Hive-Role", config.RoleOwner)
		want := http.StatusForbidden
		if verified {
			req.Header.Set(ownerRoleVerifiedHeader, "true")
			want = http.StatusConflict
		}
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, req)
		if rec.Code != want || creates.Load() != 0 {
			t.Fatalf("batch without a valid receipt (verified=%t): status = %d, creates = %d", verified, rec.Code, creates.Load())
		}
	}

	out = owner(codeScanningMCPCall("write_confirm", `{"confirmation_id":"`+id+`"}`))
	var response struct {
		Data struct {
			Result struct {
				Items []struct {
					ID     string `json:"criterion_id"`
					Action string `json:"action"`
					Number int    `json:"issue_number"`
					URL    string `json:"issue_url"`
					Error  string `json:"error"`
				} `json:"items"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &response); err != nil {
		t.Fatal(err)
	}
	items := response.Data.Result.Items
	if len(items) != 3 || items[0].ID != "acmm:agent-instructions" || items[0].Action != "reuse" || items[0].Number != 17 || items[0].URL == "" ||
		items[1].ID != "acmm:prompts-catalog" || items[1].Error == "" ||
		items[2].ID != "acmm:correction-capture" || items[2].Number != 42 || items[2].URL == "" || creates.Load() != 2 {
		t.Fatalf("confirmed batch = %s; %d creates", out, creates.Load())
	}
	if rows := s.audit.RecentWithPrefixSince(time.Now().Add(-time.Minute), ghpkg.AuditActionHiveIssueCreated); len(rows) != 1 {
		t.Fatalf("want one hive_issue_created audit for the created issue, got %+v", rows)
	}
	if rows := s.audit.RecentWithPrefixSince(time.Now().Add(-time.Minute), ghpkg.AuditActionHiveIssueReused); len(rows) != 1 {
		t.Fatalf("want one hive_issue_reused audit for the reused issue, got %+v", rows)
	}

	retry := owner(preview)
	if !strings.Contains(retry, `"issue_number":42`) {
		t.Fatalf("retry preview did not find the successful create: %s", retry)
	}
	out = owner(codeScanningMCPCall("write_confirm", `{"confirmation_id":"`+confirmationID(t, retry)+`"}`))
	if creates.Load() != 3 || !strings.Contains(out, `"action":"created","criterion_id":"acmm:prompts-catalog","issue_number":43`) ||
		!strings.Contains(out, `"action":"reuse","criterion_id":"acmm:correction-capture","issue_number":42`) {
		t.Fatalf("retry should recover the failed issue without duplicates: %s (%d create calls)", out, creates.Load())
	}
}

func TestAdminMCPACMMLinearRetry(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
	s, creates, _ := linearHive(t, config.ACMMIssueTrackerWorkSource)
	s.acmmEvalCachedAt = time.Now()
	s.acmmEvalCache = &ACMMEvaluation{RepoResults: []RepoEvaluation{{
		Repo: "repo1", CriteriaResults: []CriterionResult{
			{ID: "acmm:agent-instructions", Name: "Agent instruction file", Level: 2, Recommend: ACMMRecommend},
		},
	}}}
	s.authToken = "secret"
	owner := adminMCPAs(t, s.authenticate(s.roleEnforcement(s.securityHeaders(s.mux))), map[string]string{"Authorization": "Bearer secret"})
	preview := codeScanningMCPCall("write_preview", `{"operation":"acmm.file_issues","args":{"repo":"repo1","criterion_ids":["acmm:agent-instructions"]}}`)
	for _, action := range []string{"created", "reuse"} {
		id := confirmationID(t, owner(preview))
		out := owner(codeScanningMCPCall("write_confirm", `{"confirmation_id":"`+id+`"}`))
		if !strings.Contains(out, `"action":"`+action+`"`) || !strings.Contains(out, `"identifier":"ENG-7"`) ||
			!strings.Contains(out, `"tracker":"linear"`) || creates.Load() != 1 {
			t.Fatalf("want %s of Linear issue, got %s (%d creates)", action, out, creates.Load())
		}
	}
}

func acmmMCPFixture(t *testing.T) (*Server, mcpCaller, mcpCaller, *atomic.Int32) {
	t.Helper()
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
	var creates atomic.Int32
	var correctionCreated atomic.Bool
	var promptsAttempts atomic.Int32
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/repos/myorg/repo1/issues" && r.Method == http.MethodGet:
			if r.URL.Query().Get("state") == "open" {
				issues := `[{"number":17,"state":"open","title":"[ACMM L2] Add Agent instruction file","html_url":"https://github.com/myorg/repo1/issues/17"}`
				if correctionCreated.Load() {
					issues += `,{"number":42,"state":"open","title":"[ACMM L2] Add Correction capture","html_url":"https://github.com/myorg/repo1/issues/42"}`
				}
				_, _ = w.Write([]byte(issues + `]`))
				return
			}
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/repos/myorg/repo1/issues" && r.Method == http.MethodPost:
			creates.Add(1)
			var issue struct {
				Title  string
				Labels []string
			}
			if err := json.NewDecoder(r.Body).Decode(&issue); err != nil {
				t.Error(err)
			}
			switch {
			case strings.Contains(issue.Title, "Prompts catalog"):
				if promptsAttempts.Add(1) == 1 {
					http.Error(w, "create failed", http.StatusUnprocessableEntity)
				} else {
					_, _ = w.Write([]byte(`{"number":43,"html_url":"https://github.com/myorg/repo1/issues/43"}`))
				}
			case strings.Contains(issue.Title, "Correction capture"):
				if !slices.Contains(issue.Labels, "ai-fix-requested") || !slices.Contains(issue.Labels, "origin/dashboard") {
					t.Errorf("created issue labels = %v", issue.Labels)
				}
				correctionCreated.Store(true)
				_, _ = w.Write([]byte(`{"number":42,"html_url":"https://github.com/myorg/repo1/issues/42"}`))
			default:
				t.Errorf("unexpected create: %s", issue.Title)
				http.Error(w, "unexpected create", http.StatusBadRequest)
			}
		case strings.HasPrefix(r.URL.Path, "/repos/myorg/repo1/labels"):
			_, _ = w.Write([]byte(`{"name":"acmm"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gh.Close)

	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.Config.Project.Repos = []string{"repo1", "repo2"}
	deps.GHClient = ghpkg.NewClientForTest(gh.URL, "myorg", deps.Config.Project.Repos, acmmEvalTestLogger())
	s.RegisterAPI(deps)
	s.acmmEvalCachedAt = time.Now()
	s.acmmEvalCache = &ACMMEvaluation{
		LastEvaluatedAt: "2026-12-16T12:00:00Z",
		RepoResults: []RepoEvaluation{
			{Repo: "repo1", CriteriaResults: []CriterionResult{
				{ID: "acmm:agent-instructions", Name: "Agent instruction file", Level: 2, Recommend: ACMMRecommend},
				{ID: "acmm:prompts-catalog", Name: "Prompts catalog", Level: 2, Recommend: ACMMRecommend},
				{ID: "acmm:correction-capture", Name: "Correction capture", Level: 2, Recommend: ACMMRecommend},
				{ID: "acmm:editor-config", Name: "EditorConfig", Level: 2, Recommend: ACMMRecommendSkip, RecommendReason: "Not used here"},
				{ID: "acmm:simple-skills", Name: "Simple skills", Level: 2, Passed: true},
				{ID: "acmm:review-fix-loop", Name: "Review fix loop", Level: 4, Recommend: ACMMRecommend},
			}},
			{Repo: "repo2"},
		},
	}
	s.authToken = "secret"
	h := s.authenticate(s.roleEnforcement(s.securityHeaders(s.mux)))
	owner := adminMCPAs(t, h, map[string]string{"Authorization": "Bearer secret"})
	member := adminMCPAs(t, h, map[string]string{"X-Hive-User": "alice", "X-Hive-Role": config.RoleReadWrite, proxyAuthHeader: "secret"})
	return s, owner, member, &creates
}

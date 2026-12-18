package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/adminmcp"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The ACMM gap-issue preview (GET /api/acmm/issues, the acmm.file_issues
// preview) runs the open-issue matching for every selected criterion, which
// costs up to a few hundred REST calls over the recommended criteria. These
// tests pin the API-budget gate (#25075): a deferred preview makes no GitHub
// calls and reports the deferral reason, and a recovered budget plans again.

// acmmPreviewGHServer serves the open-issue listing of myorg/repo1 and
// records how often it was listed.
type acmmPreviewGHServer struct {
	mu        sync.Mutex
	listCalls int
}

func (f *acmmPreviewGHServer) serve(t *testing.T) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/myorg/repo1/issues" && r.Method == http.MethodGet && r.URL.Query().Get("state") == "open" {
			f.mu.Lock()
			f.listCalls++
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"number":17,"state":"open","title":"[ACMM L2] Add Agent instruction file","html_url":"https://github.com/myorg/repo1/issues/17"}]`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func (f *acmmPreviewGHServer) listings() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listCalls
}

func TestHandleACMMIssuePreview_BudgetGateDefersScan(t *testing.T) {
	for _, mode := range []ghpkg.APIBudgetMode{ghpkg.APIBudgetCritical, ghpkg.APIBudgetConserve} {
		t.Run(mode.String(), func(t *testing.T) {
			f := &acmmPreviewGHServer{}
			ts := f.serve(t)
			t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
			s := NewServer(0, acmmEvalTestLogger())
			deps := testDeps(t)
			deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
			s.RegisterAPI(deps)
			// A fresh evaluation cache: the preview must be gated on its own,
			// not only through the evaluation's staleness path.
			s.acmmEvalCachedAt = time.Now()
			s.acmmEvalCache = &ACMMEvaluation{RepoResults: []RepoEvaluation{{Repo: "repo1", CriteriaResults: []CriterionResult{
				{ID: "acmm:agent-instructions", Name: "Agent instruction file", Level: 2, Recommend: ACMMRecommend},
			}}}}

			pinned := mode
			pinACMMBudgetMode(t, &pinned)
			selection := url.QueryEscape(`{"repo":"repo1","criterion_ids":["acmm:agent-instructions"]}`)

			rec := doOwnerGet(s, "/api/acmm/issues?selection="+selection)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503; body = %s", rec.Code, rec.Body.String())
			}
			var body struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if !strings.Contains(body.Error, "GitHub API budget") || !strings.Contains(body.Error, mode.String()) {
				t.Fatalf("error = %q, want the deferral reason naming the %s budget", body.Error, mode)
			}
			if n := f.listings(); n != 0 {
				t.Fatalf("deferred preview listed the repository's open issues %d time(s), want 0", n)
			}
			pending, err := acmmPreviewStore().List(t.Context())
			if err != nil {
				t.Fatalf("list pending previews: %v", err)
			}
			if len(pending) != 0 {
				t.Fatalf("deferred preview stored %d confirmation(s), want 0", len(pending))
			}

			// Once the budget recovers, the same preview scans and plans.
			pinned = ghpkg.APIBudgetNormal
			rec = doOwnerGet(s, "/api/acmm/issues?selection="+selection)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d after recovery, want 200; body = %s", rec.Code, rec.Body.String())
			}
			var plan adminmcp.ACMMIssueBatch
			if err := json.Unmarshal(rec.Body.Bytes(), &plan); err != nil {
				t.Fatalf("decode plan: %v", err)
			}
			if plan.PreviewID == "" || len(plan.Items) != 1 || plan.Items[0].Action != "reuse" || plan.Items[0].Number != 17 {
				t.Fatalf("recovered preview plan = %+v, want one reuse of issue 17", plan)
			}
			if n := f.listings(); n == 0 {
				t.Fatal("recovered preview made no GitHub calls")
			}
		})
	}
}

// One preview over several criteria lists the repository once: the planning
// context carries a shared open-issue listing (#25075).
func TestHandleACMMIssuePreview_SharesOpenIssueListing(t *testing.T) {
	f := &acmmPreviewGHServer{}
	ts := f.serve(t)
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
	s.RegisterAPI(deps)
	s.acmmEvalCachedAt = time.Now()
	s.acmmEvalCache = &ACMMEvaluation{RepoResults: []RepoEvaluation{{Repo: "repo1", CriteriaResults: []CriterionResult{
		{ID: "acmm:agent-instructions", Name: "Agent instruction file", Level: 2, Recommend: ACMMRecommend},
		{ID: "acmm:prompts-catalog", Name: "Prompts catalog", Level: 2, Recommend: ACMMRecommend},
		{ID: "acmm:correction-capture", Name: "Correction capture", Level: 2, Recommend: ACMMRecommend},
	}}}}

	selection := url.QueryEscape(`{"repo":"repo1","criterion_ids":["acmm:agent-instructions","acmm:prompts-catalog","acmm:correction-capture"]}`)
	rec := doOwnerGet(s, "/api/acmm/issues?selection="+selection)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	var plan adminmcp.ACMMIssueBatch
	if err := json.Unmarshal(rec.Body.Bytes(), &plan); err != nil {
		t.Fatalf("decode plan: %v", err)
	}
	if len(plan.Items) != 3 {
		t.Fatalf("plan has %d item(s), want 3", len(plan.Items))
	}
	if n := f.listings(); n != 1 {
		t.Fatalf("preview listed the repository's open issues %d time(s) for 3 criteria, want 1", n)
	}
}

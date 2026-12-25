package github

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// freezeMock serves the ordinary pr-request mock, except that GET
// /repos/o/r/issues/N answers with issueJSON (so a test controls the
// referenced issue's labels) or with status when it is non-zero, and
// /repos/o/r reports defaultBranch as the repo's default branch.
func freezeMock(t *testing.T, issueJSON, defaultBranch string, status int, created *int) *httptest.Server {
	t.Helper()
	inner := newPRMockServer(t, "", created)
	t.Cleanup(inner.Close)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/repos/o/r") && defaultBranch != "" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"r","full_name":"o/r","default_branch":"`+defaultBranch+`"}`)
			return
		}
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/issues/") && issueJSON != "" {
			if status != 0 {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"message":"boom"}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, issueJSON)
			return
		}
		inner.Config.Handler.ServeHTTP(w, r)
	}))
}

// freezeConfig freezes branch v5 of o/r, the same shape the hive installs
// through SetBranchFreezeFunc in production.
func freezeConfig() *config.Config {
	return &config.Config{
		Project: config.ProjectConfig{
			Org:   "o",
			Repos: []string{"r"},
			RepoPolicies: []config.RepoPolicy{
				{Repo: "o/r", FrozenBranches: []string{"v5"}},
			},
		},
	}
}

func runFreezeRequest(t *testing.T, c *Client, req PRRequest) string {
	t.Helper()
	dir := t.TempDir()
	old := prRequestDirForTest
	prRequestDirForTest = dir
	t.Cleanup(func() { prRequestDirForTest = old })
	reqPath, err := WritePRRequest(dir, req)
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessPRRequestsOnce(context.Background())
	return reqPath
}

// ordinaryIssue is the mock issue without labels; exemptIssue carries the
// security label that admits work on a frozen line.
const (
	ordinaryIssue = `{"number":1,"title":"ordinary issue","body":"implement the requested change","state":"open","labels":[{"name":"kind/bug"}]}`
	exemptIssue   = `{"number":1,"title":"security issue","body":"implement the requested change","state":"open","labels":[{"name":"kind/bug"},{"name":"security"}]}`
)

func TestPRRequestWatcher_FreezeGate(t *testing.T) {
	cases := []struct {
		name         string
		base         string
		defaultBranh string
		issueJSON    string
		issueStatus  int
		freeze       bool
		wantCreate   int
		wantGate     bool
		wantQueued   bool
	}{
		{
			name: "frozen base without an exempt label is refused", base: "v5",
			issueJSON: ordinaryIssue, freeze: true, wantGate: true,
		},
		{
			name: "frozen base with a security-labelled issue opens", base: "v5",
			issueJSON: exemptIssue, freeze: true, wantCreate: 1,
		},
		{
			name: "open base is unaffected", base: "v6",
			issueJSON: ordinaryIssue, freeze: true, wantCreate: 1,
		},
		{
			name: "frozen default branch is refused through an empty base", base: "",
			defaultBranh: "v5", issueJSON: ordinaryIssue, freeze: true, wantGate: true,
		},
		{
			name: "no predicate installed means no freeze", base: "v5",
			issueJSON: ordinaryIssue, wantCreate: 1,
		},
		{
			name: "request naming no issue cannot show an exemption", base: "v5",
			issueJSON: ordinaryIssue, freeze: true, wantGate: true,
		},
		{
			name: "issue lookup failure is retried, not refused", base: "v5",
			issueJSON: ordinaryIssue, issueStatus: http.StatusInternalServerError, freeze: true, wantQueued: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			created := 0
			srv := freezeMock(t, tc.issueJSON, tc.defaultBranh, tc.issueStatus, &created)
			defer srv.Close()
			c := testClient(t, srv.URL)
			if tc.freeze {
				cfg := freezeConfig()
				c.SetBranchFreezeFunc(cfg.BranchFreezeFor)
			}

			req := PRRequest{Repo: "o/r", Head: "scanner/fix-1", Base: tc.base, Title: "[scanner] fix: thing", Body: "Fixes #1", Agent: "scanner"}
			if tc.name == "request naming no issue cannot show an exemption" {
				req.Body = "A fix with no issue reference."
				req.IssueN = nil
			}
			reqPath := runFreezeRequest(t, c, req)

			if created != tc.wantCreate {
				t.Fatalf("PRs created = %d, want %d", created, tc.wantCreate)
			}
			res := readPRResult(t, reqPath)
			gated := strings.Contains(res.Error, "PR "+GateFreeze+" rejected")
			if gated != tc.wantGate {
				t.Fatalf("gate refusal = %v, want %v (result %+v)", gated, tc.wantGate, res)
			}
			if tc.wantGate {
				if _, err := os.Stat(reqPath + ".rejected"); err != nil {
					t.Errorf("refused request not quarantined: %v", err)
				}
				if !strings.Contains(res.Error, "feature-frozen") || !strings.Contains(res.Error, "v5-freeze-exempt") {
					t.Errorf("refusal is not actionable (must name the freeze and the exempt labels): %s", res.Error)
				}
			}
			if tc.wantQueued {
				if res.OK {
					t.Fatalf("failed lookup reported OK: %+v", res)
				}
				if _, err := os.Stat(reqPath); err != nil {
					t.Errorf("request should stay queued for retry: %v", err)
				}
			}
			if tc.wantCreate == 1 && !res.OK {
				t.Fatalf("expected the PR to open, got %+v", res)
			}
		})
	}
}

// The exempt label set must accept the per-branch freeze-exempt label too,
// not just the shared security labels.
func TestPRRequestWatcher_FreezeGateBranchExemptLabel(t *testing.T) {
	created := 0
	srv := freezeMock(t, `{"number":1,"title":"ordinary issue","body":"implement the requested change","state":"open","labels":[{"name":"v5-freeze-exempt"}]}`, "", 0, &created)
	defer srv.Close()
	c := testClient(t, srv.URL)
	cfg := freezeConfig()
	c.SetBranchFreezeFunc(cfg.BranchFreezeFor)

	reqPath := runFreezeRequest(t, c, PRRequest{Repo: "o/r", Head: "scanner/fix-1", Base: "v5", Title: "[scanner] fix: thing", Body: "Fixes #1", Agent: "scanner"})

	if created != 1 {
		t.Fatalf("PRs created = %d, want 1 (the freeze-exempt label admits the fix)", created)
	}
	res := readPRResult(t, reqPath)
	if !res.OK {
		t.Fatalf("expected the PR to open, got %+v", res)
	}
}

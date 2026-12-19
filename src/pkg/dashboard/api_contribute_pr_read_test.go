package dashboard

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

const (
	prReadTestRepo   = "myorg/repo1"
	prReadTestNumber = 7
	prReadTestHead   = "1111111111111111111111111111111111111111"
	prReadOtherHead  = "2222222222222222222222222222222222222222"
)

// prReadTestServer is a hive where login holds both the Clanker reviewer grant
// and the repo-scoped reviewer grant for prReadTestRepo.
func prReadTestServer(t *testing.T, login string) *Server {
	t.Helper()
	s := localClankerTestServer(t)
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: login,
		ContributorID:  "c-" + login,
		TrustTier:      "trusted",
	})
	cfg := s.deps.Config
	cfg.Hub.ClankerAgentRoles = []string{"reviewer"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: login, Role: "reviewer"}}
	cfg.Review.ExternalVerdicts = config.ExternalVerdictsConfig{
		Enabled: true,
		Grants: []config.ExternalVerdictGrant{{
			Login: login,
			Role:  config.ExternalVerdictRoleReviewer,
			Repos: []string{prReadTestRepo},
		}},
	}
	return s
}

// prReadGitHubMock serves the four reads the endpoint makes: the PR, its
// files, the head's check runs and its combined commit status.
func prReadGitHubMock(t *testing.T, head string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/repos/myorg/repo1/pulls/7":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": prReadTestNumber,
				"title":  "Fix the widget",
				"body":   "Adds a regression test and fixes the nil return.",
				"state":  "open",
				"draft":  false,
				"user":   map[string]any{"login": "author-one"},
				"base":   map[string]any{"ref": "main", "sha": "aaaa", "label": "myorg:main"},
				"head":   map[string]any{"ref": "fix-widget", "sha": head, "label": "author-one:fix-widget"},
			})
		case r.URL.Path == "/repos/myorg/repo1/pulls/7/files":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"filename":  "src/widget.go",
				"status":    "modified",
				"additions": 2,
				"deletions": 1,
				"changes":   3,
				"patch":     "@@ -1,3 +1,4 @@\n context\n-return nil\n+return fixed\n+// comment\n",
			}})
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 2,
				"check_runs": []map[string]any{
					{"name": "build", "status": "completed", "conclusion": "success"},
					{"name": "lint", "status": "completed", "conclusion": "failure"},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/status"):
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 0, "statuses": []any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

// attachPRReadGitHubClient points the server's App-authenticated client at the
// mock, exactly as the hive's own App client would reach api.github.com.
func attachPRReadGitHubClient(t *testing.T, s *Server, baseURL string) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
	s.deps.GHClient = ghpkg.NewClientForTest(baseURL, "myorg", []string{"repo1"}, logger)
}

func doPRRead(s *Server, login, query string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/contribute/pr-read?"+query, nil)
	if login != "" {
		req.Header.Set("X-Hive-User", login)
	}
	s.handleContributePRRead(rec, req)
	return rec
}

func decodePRRead(t *testing.T, rec *httptest.ResponseRecorder) prReadResponse {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp prReadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode payload: %v (body %s)", err, rec.Body.String())
	}
	return resp
}

func TestPRReadRefusesUngrantedCaller(t *testing.T) {
	s := prReadTestServer(t, "alice")
	// The role is permitted but the explicit Clanker grant is withdrawn.
	s.deps.Config.Hub.ClankerAgentGrants = nil
	srv, calls := prReadGitHubMock(t, prReadTestHead)
	attachPRReadGitHubClient(t, s, srv.URL)

	rec := doPRRead(s, "alice", "repo="+prReadTestRepo+"&number=7")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for an ungranted caller", rec.Code)
	}
	if calls.Load() != 0 {
		t.Fatal("an ungranted caller must be refused before any GitHub read")
	}
}

func TestPRReadRefusesAnonymousCaller(t *testing.T) {
	s := prReadTestServer(t, "alice")
	rec := doPRRead(s, "", "repo="+prReadTestRepo+"&number=7")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 for an anonymous caller", rec.Code)
	}
}

func TestPRReadRefusesRepoOutsideGrant(t *testing.T) {
	s := prReadTestServer(t, "alice")
	srv, calls := prReadGitHubMock(t, prReadTestHead)
	attachPRReadGitHubClient(t, s, srv.URL)

	rec := doPRRead(s, "alice", "repo=myorg/other&number=7")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for a repo the grant does not name", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "does not name repository") {
		t.Fatalf("refusal %q does not say the grant excludes the repo", rec.Body.String())
	}
	if calls.Load() != 0 {
		t.Fatal("an out-of-grant repo must be refused before any GitHub read")
	}
}

func TestPRReadReturnsDiffHunksAndChecks(t *testing.T) {
	s := prReadTestServer(t, "alice")
	srv, _ := prReadGitHubMock(t, prReadTestHead)
	attachPRReadGitHubClient(t, s, srv.URL)

	resp := decodePRRead(t, doPRRead(s, "alice", "repo="+prReadTestRepo+"&number=7"))
	if resp.Repo != prReadTestRepo || resp.Number != prReadTestNumber {
		t.Fatalf("payload names %s#%d, want %s#%d", resp.Repo, resp.Number, prReadTestRepo, prReadTestNumber)
	}
	if resp.HeadSHA != prReadTestHead || resp.Title != "Fix the widget" || resp.Author != "author-one" || resp.Base != "main" {
		t.Fatalf("PR metadata wrong: %+v", resp)
	}
	if !strings.Contains(resp.Body, "regression test") {
		t.Fatalf("body = %q, want the author's description", resp.Body)
	}
	if len(resp.Files) != 1 {
		t.Fatalf("files = %d, want 1", len(resp.Files))
	}
	if got := resp.Files[0]; got.Filename != "src/widget.go" || !strings.Contains(got.Patch, "+return fixed") {
		t.Fatalf("file %+v does not carry the patch hunk", got)
	}
	if resp.Files[0].PatchMissing {
		t.Fatal("a file with a patch must not be marked patch_missing")
	}
	if resp.Checks.State != "failure" || resp.Checks.Failed != 1 || resp.Checks.Passed != 1 || resp.Checks.Total != 2 {
		t.Fatalf("check summary = %+v, want failure with 1 passed and 1 failed", resp.Checks)
	}
	if len(resp.Checks.Runs) != 2 || resp.Checks.Runs[0].Name != "build" {
		t.Fatalf("check runs = %+v", resp.Checks.Runs)
	}
	if resp.Source != prReadSourceFresh {
		t.Fatalf("source = %q, want %q on the first read", resp.Source, prReadSourceFresh)
	}
}

func TestPRReadServesRepeatFromCache(t *testing.T) {
	s := prReadTestServer(t, "alice")
	srv, calls := prReadGitHubMock(t, prReadTestHead)
	attachPRReadGitHubClient(t, s, srv.URL)

	decodePRRead(t, doPRRead(s, "alice", "repo="+prReadTestRepo+"&number=7"))
	first := calls.Load()
	resp := decodePRRead(t, doPRRead(s, "alice", "repo="+prReadTestRepo+"&number=7"))
	if resp.Source != prReadSourceCache {
		t.Fatalf("source = %q, want %q on the second read", resp.Source, prReadSourceCache)
	}
	if calls.Load() != first {
		t.Fatalf("a cached read made %d more GitHub calls", calls.Load()-first)
	}
}

func TestPRReadHeadMismatchIsReportedNotFatal(t *testing.T) {
	s := prReadTestServer(t, "alice")
	srv, _ := prReadGitHubMock(t, prReadTestHead)
	attachPRReadGitHubClient(t, s, srv.URL)

	// The queue named an older head; the PR has moved since. The answer still
	// describes the current head and says the assignment is stale.
	resp := decodePRRead(t, doPRRead(s, "alice", "repo="+prReadTestRepo+"&number=7&head="+prReadOtherHead))
	if resp.HeadSHA != prReadTestHead {
		t.Fatalf("head_sha = %q, want the current head %q", resp.HeadSHA, prReadTestHead)
	}
	if !resp.HeadMismatch || resp.RequestedHeadSHA != prReadOtherHead {
		t.Fatalf("mismatch not reported: head_mismatch=%v requested=%q", resp.HeadMismatch, resp.RequestedHeadSHA)
	}

	resp = decodePRRead(t, doPRRead(s, "alice", "repo="+prReadTestRepo+"&number=7&head="+prReadTestHead))
	if resp.HeadMismatch {
		t.Fatal("an assignment at the current head must not be flagged as a mismatch")
	}
}

func TestPRReadRejectsMalformedRequest(t *testing.T) {
	s := prReadTestServer(t, "alice")
	for _, query := range []string{
		"number=7",
		"repo=not-a-slug&number=7",
		"repo=" + prReadTestRepo,
		"repo=" + prReadTestRepo + "&number=zero",
	} {
		if rec := doPRRead(s, "alice", query); rec.Code != http.StatusBadRequest {
			t.Fatalf("query %q status = %d, want 400", query, rec.Code)
		}
	}
}

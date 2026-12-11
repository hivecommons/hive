package upstreamwatch

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// commitsMux serves the upstream branch's commit list, the per-commit PR
// association lookup, the per-commit detail fetch, and the fork's default
// branch. prsBySHA maps a commit SHA to the pull-request list JSON.
func commitsMux(t *testing.T, listJSON string, prsBySHA map[string]string) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/upstream/widgets", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"default_branch":"NetHack-5.0"}`)
	})
	mux.HandleFunc("/repos/fork-org/fork-repo", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"default_branch":"main"}`)
	})
	mux.HandleFunc("/repos/upstream/widgets/commits", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, listJSON)
	})
	mux.HandleFunc("/repos/upstream/widgets/commits/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/repos/upstream/widgets/commits/")
		if strings.HasSuffix(rest, "/pulls") {
			sha := strings.TrimSuffix(rest, "/pulls")
			body, ok := prsBySHA[sha]
			if !ok {
				body = `[]`
			}
			writeJSON(w, body)
			return
		}
		writeJSON(w, `{"sha":"`+rest+`","commit":{"message":"fix: detail","committer":{"date":"2026-03-01T00:00:00Z"}},"files":[{"filename":"src/`+rest+`.c"}]}`)
	})
	return mux
}

func commitsSource(t *testing.T, mux *http.ServeMux, sources ...string) *GitHubSource {
	t.Helper()
	return NewGitHubSource(newTestClient(t, mux), "fork-org", "fork-repo", config.UpstreamWatchRepo{
		Upstream: "upstream/widgets",
		Sources:  sources,
	})
}

func TestListBranchCommits_FiltersAndOrders(t *testing.T) {
	list := `[
		{"sha":"ccc3333","html_url":"https://github.com/upstream/widgets/commit/ccc3333","commit":{"message":"fix: fork PR\n\nbody","committer":{"date":"2026-03-03T00:00:00Z"}}},
		{"sha":"bbb2222","html_url":"https://github.com/upstream/widgets/commit/bbb2222","commit":{"message":"fix: other PR","committer":{"date":"2026-03-02T00:00:00Z"}}},
		{"sha":"aaa1111","html_url":"https://github.com/upstream/widgets/commit/aaa1111","commit":{"message":"feat: direct\n\nbody","committer":{"date":"2026-03-01T00:00:00Z"}}}
	]`
	mux := commitsMux(t, list, map[string]string{
		"aaa1111": `[]`,
		"bbb2222": otherPRJSON,
		"ccc3333": forkPRJSON,
	})
	s := commitsSource(t, mux, config.UpstreamSourceCommits, config.UpstreamSourcePRs)
	s.cfg.PRLabels = nil
	listing, err := s.ListBranchCommits(context.Background(), "NetHack-5.0", mustTime(t, "2026-01-01T00:00:00Z"))
	if err != nil {
		t.Fatalf("ListBranchCommits: %v", err)
	}
	if listing.Branch != "NetHack-5.0" {
		t.Errorf("Branch = %q", listing.Branch)
	}
	if len(listing.Commits) != 3 {
		t.Fatalf("commits = %+v", listing.Commits)
	}
	if listing.Commits[0].SHA != "aaa1111" || listing.Commits[1].SHA != "bbb2222" || listing.Commits[2].SHA != "ccc3333" {
		t.Fatalf("order = %+v, want oldest first", listing.Commits)
	}
	direct := listing.Commits[0]
	if direct.Subject != "feat: direct" || len(direct.Files) != 1 || direct.Files[0] != "src/aaa1111.c" || direct.Skip != "" {
		t.Errorf("direct commit = %+v", direct)
	}
	if strings.Contains(listing.Commits[1].Skip, "fork") || !strings.Contains(listing.Commits[1].Skip, "prs source") {
		t.Errorf("other-PR skip = %q", listing.Commits[1].Skip)
	}
	if !strings.Contains(listing.Commits[2].Skip, "watching fork") {
		t.Errorf("fork-PR skip = %q", listing.Commits[2].Skip)
	}
	if len(listing.Commits[1].Files) != 0 || len(listing.Commits[2].Files) != 0 {
		t.Errorf("skipped commits fetched files: %+v", listing.Commits)
	}
}

// With prs disabled a merged pull request's commit is surfaced: nothing else
// watches it. A fork-origin PR still excludes it because the fork has it.
func TestListBranchCommits_PRsDisabledKeepsMergedPRCommits(t *testing.T) {
	list := `[
		{"sha":"bbb2222","commit":{"message":"fix: other PR","committer":{"date":"2026-03-02T00:00:00Z"}}},
		{"sha":"ccc3333","commit":{"message":"fix: fork PR","committer":{"date":"2026-03-03T00:00:00Z"}}}
	]`
	mux := commitsMux(t, list, map[string]string{"bbb2222": otherPRJSON, "ccc3333": forkPRJSON})
	s := commitsSource(t, mux, config.UpstreamSourceCommits)
	listing, err := s.ListBranchCommits(context.Background(), "NetHack-5.0", mustTime(t, "2026-01-01T00:00:00Z"))
	if err != nil {
		t.Fatalf("ListBranchCommits: %v", err)
	}
	if len(listing.Commits) != 2 {
		t.Fatalf("commits = %+v", listing.Commits)
	}
	if listing.Commits[0].Skip != "" {
		t.Errorf("other-PR commit skipped with prs off: %q", listing.Commits[0].Skip)
	}
	if !strings.Contains(listing.Commits[1].Skip, "watching fork") {
		t.Errorf("fork-PR skip = %q", listing.Commits[1].Skip)
	}
}

func TestResolveBranch_DefaultsToUpstreamDefault(t *testing.T) {
	mux := commitsMux(t, `[]`, nil)
	s := commitsSource(t, mux, config.UpstreamSourceCommits)
	branch, err := s.ResolveBranch(context.Background(), "")
	if err != nil {
		t.Fatalf("ResolveBranch: %v", err)
	}
	if branch != "NetHack-5.0" {
		t.Errorf("branch = %q", branch)
	}
	if branch, err := s.ResolveBranch(context.Background(), "NetHack-5.0"); err != nil || branch != "NetHack-5.0" {
		t.Errorf("explicit branch = %q %v", branch, err)
	}
}

func TestGitHubFiler_UpdateAndCloseIssue(t *testing.T) {
	var bodies []map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/fork/widgets/issues/7", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		bodies = append(bodies, body)
		writeJSON(w, `{"number":7,"state":"open"}`)
	})
	f := NewGitHubFiler(newTestClient(t, mux), "fork", "widgets")
	if err := f.UpdateIssue(context.Background(), 7, Issue{Title: "upstream: sync fork/widgets@main", Body: "new commits"}); err != nil {
		t.Fatalf("UpdateIssue: %v", err)
	}
	if err := f.CloseIssue(context.Background(), 7); err != nil {
		t.Fatalf("CloseIssue: %v", err)
	}
	if len(bodies) != 2 {
		t.Fatalf("requests = %v", bodies)
	}
	if bodies[0]["title"] != "upstream: sync fork/widgets@main" || bodies[0]["body"] != "new commits" || bodies[0]["state"] != nil {
		t.Errorf("update body = %v", bodies[0])
	}
	if bodies[1]["state"] != "closed" || bodies[1]["state_reason"] != "completed" {
		t.Errorf("close body = %v", bodies[1])
	}
}

func TestForkContains(t *testing.T) {
	for _, tc := range []struct {
		status string
		want   bool
	}{
		{"ahead", true},
		{"identical", true},
		{"behind", false},
		{"diverged", false},
	} {
		t.Run(tc.status, func(t *testing.T) {
			mux := commitsMux(t, `[]`, nil)
			mux.HandleFunc("/repos/upstream/widgets/compare/aaa1111...fork-org:main", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, `{"status":"`+tc.status+`"}`)
			})
			s := commitsSource(t, mux, config.UpstreamSourceCommits)
			got, err := s.ForkContains(context.Background(), "aaa1111")
			if err != nil {
				t.Fatalf("ForkContains: %v", err)
			}
			if got != tc.want {
				t.Errorf("status %s: got %v, want %v", tc.status, got, tc.want)
			}
		})
	}
}

package upstreamwatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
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

// An empty branch resolves to the upstream's default branch, and commits
// GitHub returns without a SHA are skipped. A commit with no committer date
// falls back to its author date.
func TestListBranchCommitsUsesDefaultBranchAndSkipsEmptyEntries(t *testing.T) {
	list := `[
		null,
		{"sha":""},
		{"sha":"aaa1111","commit":{"message":"fix: author only\n\nbody","author":{"date":"2026-03-05T00:00:00Z"}}}
	]`
	mux := commitsMux(t, list, nil)
	s := commitsSource(t, mux, config.UpstreamSourceCommits)
	listing, err := s.ListBranchCommits(context.Background(), "", mustTime(t, "2026-01-01T00:00:00Z"))
	if err != nil {
		t.Fatalf("ListBranchCommits: %v", err)
	}
	if listing.Branch != "NetHack-5.0" {
		t.Errorf("Branch = %q, want the upstream default", listing.Branch)
	}
	if len(listing.Commits) != 1 || listing.Commits[0].SHA != "aaa1111" {
		t.Fatalf("commits = %+v, want only the valid commit", listing.Commits)
	}
	if got := listing.Commits[0].Timestamp; !got.Equal(mustTime(t, "2026-03-05T00:00:00Z")) {
		t.Errorf("timestamp = %v, want the author date", got)
	}
	if len(listing.Commits[0].Files) != 1 || listing.Commits[0].Files[0] != "src/aaa1111.c" {
		t.Errorf("files = %v", listing.Commits[0].Files)
	}
}

// Every GitHub read on the commit path surfaces its own error rather than
// filing an incomplete range.
func TestListBranchCommitsReportsUpstreamErrors(t *testing.T) {
	list := `[{"sha":"aaa1111","commit":{"message":"fix: direct","committer":{"date":"2026-03-01T00:00:00Z"}}}]`
	t.Run("commit list", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/repos/upstream/widgets/commits", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		})
		s := commitsSource(t, mux, config.UpstreamSourceCommits)
		if _, err := s.ListBranchCommits(context.Background(), "main", mustTime(t, "2026-01-01T00:00:00Z")); err == nil {
			t.Fatal("want the commit listing error")
		}
	})
	t.Run("pull request lookup", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/repos/upstream/widgets/commits", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, list) })
		mux.HandleFunc("/repos/upstream/widgets/commits/aaa1111/pulls", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		})
		s := commitsSource(t, mux, config.UpstreamSourceCommits)
		if _, err := s.ListBranchCommits(context.Background(), "main", mustTime(t, "2026-01-01T00:00:00Z")); err == nil {
			t.Fatal("want the pull request lookup error")
		}
	})
	t.Run("commit detail", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/repos/upstream/widgets/commits", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, list) })
		mux.HandleFunc("/repos/upstream/widgets/commits/aaa1111/pulls", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, `[]`) })
		mux.HandleFunc("/repos/upstream/widgets/commits/aaa1111", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		})
		s := commitsSource(t, mux, config.UpstreamSourceCommits)
		if _, err := s.ListBranchCommits(context.Background(), "main", mustTime(t, "2026-01-01T00:00:00Z")); err == nil {
			t.Fatal("want the commit detail error")
		}
	})
}

// Reaching the page cap is a truncation, never a partial listing: the watch
// must not move its watermark past commits it did not read.
func TestListBranchCommitsTruncatesAtPageLimit(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/upstream/widgets/commits", func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		if page == "" {
			page = "1"
		}
		w.Header().Set("Link", fmt.Sprintf(`<https://api.github.com/repos/upstream/widgets/commits?page=2>; rel="next"`))
		writeJSON(w, `[{"sha":"sha`+page+`","commit":{"message":"fix: page `+page+`","committer":{"date":"2026-03-01T00:00:00Z"}}}]`)
	})
	s := commitsSource(t, mux, config.UpstreamSourceCommits)
	_, err := s.ListBranchCommits(context.Background(), "main", mustTime(t, "2026-01-01T00:00:00Z"))
	var trunc *TruncatedError
	if !errors.As(err, &trunc) || trunc.Kind != KindCommit {
		t.Fatalf("err = %v, want a commit *TruncatedError", err)
	}
}

// A missing compare (404/422) means the fork cannot be shown to carry the
// commit; any other failure is reported. An empty SHA is never a hit.
func TestForkContainsHandlesMissingAndBrokenCompare(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusUnprocessableEntity, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			mux := commitsMux(t, `[]`, nil)
			mux.HandleFunc("/repos/upstream/widgets/compare/", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				writeJSON(w, `{"message":"nope"}`)
			})
			s := commitsSource(t, mux, config.UpstreamSourceCommits)
			got, err := s.ForkContains(context.Background(), "aaa1111")
			if status == http.StatusInternalServerError {
				if err == nil {
					t.Fatal("want the compare error")
				}
				return
			}
			if err != nil || got {
				t.Errorf("ForkContains = %v, %v; want false, nil", got, err)
			}
		})
	}
	mux := commitsMux(t, `[]`, nil)
	s := commitsSource(t, mux, config.UpstreamSourceCommits)
	if got, err := s.ForkContains(context.Background(), "  "); err != nil || got {
		t.Errorf("empty SHA: ForkContains = %v, %v", got, err)
	}
}

// An unmerged or missing pull request association does not skip a commit, and
// nameless files are dropped from the rendered list.
func TestCommitSkipIgnoresUnmergedPRsAndFilesSkipNameless(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/upstream/widgets/commits", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `[{"sha":"aaa1111","commit":{"message":"fix: direct","committer":{"date":"2026-03-01T00:00:00Z"}}}]`)
	})
	mux.HandleFunc("/repos/upstream/widgets/commits/aaa1111/pulls", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `[null,{"number":1,"state":"open","merged_at":null}]`)
	})
	mux.HandleFunc("/repos/upstream/widgets/commits/aaa1111", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"sha":"aaa1111","commit":{"message":"fix: direct"},"files":[null,{"filename":""},{"filename":"src/a.c"}]}`)
	})
	s := commitsSource(t, mux, config.UpstreamSourceCommits)
	listing, err := s.ListBranchCommits(context.Background(), "main", mustTime(t, "2026-01-01T00:00:00Z"))
	if err != nil {
		t.Fatalf("ListBranchCommits: %v", err)
	}
	if len(listing.Commits) != 1 || listing.Commits[0].Skip != "" {
		t.Fatalf("commits = %+v, want the direct commit surfaced", listing.Commits)
	}
	if !reflect.DeepEqual(listing.Commits[0].Files, []string{"src/a.c"}) {
		t.Errorf("files = %v", listing.Commits[0].Files)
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

// Upstream resolves the fork parent once, and each read on that path reports
// its own failure instead of silently returning a zero value.
func TestGitHubSourceResolvesUpstreamAndDefaults(t *testing.T) {
	t.Run("parent", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/repos/fork-org/fork-repo", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, `{"default_branch":"main","parent":{"full_name":"upstream/widgets"}}`)
		})
		s := NewGitHubSource(newTestClient(t, mux), "fork-org", "fork-repo", config.UpstreamWatchRepo{})
		got, err := s.Upstream(context.Background())
		if err != nil || got != "upstream/widgets" {
			t.Fatalf("Upstream = %q, %v", got, err)
		}
	})
	t.Run("parent read fails", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/repos/fork-org/fork-repo", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		})
		s := NewGitHubSource(newTestClient(t, mux), "fork-org", "fork-repo", config.UpstreamWatchRepo{})
		if _, err := s.Upstream(context.Background()); err == nil {
			t.Fatal("want the fork read error")
		}
		if _, err := s.ForkPoint(context.Background()); err == nil {
			t.Fatal("want the fork point error")
		}
	})
	t.Run("upstream default branch missing", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/repos/upstream/widgets", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, `{}`) })
		s := commitsSource(t, mux, config.UpstreamSourceCommits)
		if _, err := s.ResolveBranch(context.Background(), ""); err == nil {
			t.Fatal("want the missing default branch error")
		}
		if _, err := s.ListBranchCommits(context.Background(), "", mustTime(t, "2026-01-01T00:00:00Z")); err == nil {
			t.Fatal("want the missing default branch error from ListBranchCommits")
		}
	})
	t.Run("fork default branch missing", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/repos/upstream/widgets", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, `{"default_branch":"main"}`)
		})
		mux.HandleFunc("/repos/fork-org/fork-repo", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, `{}`) })
		s := commitsSource(t, mux, config.UpstreamSourceCommits)
		if _, err := s.ForkPoint(context.Background()); err == nil {
			t.Fatal("want the fork default branch error")
		}
		if _, err := s.ForkContains(context.Background(), "aaa1111"); err == nil {
			t.Fatal("want the fork default branch error from ForkContains")
		}
	})
}

// A commit issue names the range, bounds its commit and file lists, and
// renders a missing timestamp as unknown.
func TestCommitSyncRenderingBoundsLists(t *testing.T) {
	commits := make([]BranchCommit, 0, maxRenderedCommits+2)
	for i := 0; i < maxRenderedCommits+2; i++ {
		commits = append(commits, BranchCommit{SHA: fmt.Sprintf("%040d", i), Subject: fmt.Sprintf("fix: %d", i)})
	}
	files := make([]string, 0, maxRenderedCommitFiles+2)
	for i := 0; i < maxRenderedCommitFiles+2; i++ {
		files = append(files, fmt.Sprintf("src/f%d.c", i))
	}
	commits[0].Files = files
	commits[len(commits)-1].Timestamp = mustTime(t, "2026-03-05T00:00:00Z")
	body := RenderCommitSyncIssue("up/widgets", "main", commits, "upstream/port").Body
	for _, want := range []string{"unknown", "and 2 more", ", and 2 more", "upstream-ref: up/widgets@main"} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, fmt.Sprintf("fix: %d", maxRenderedCommits+1)) {
		t.Errorf("body rendered a commit past the bound:\n%s", body)
	}
	if got := RenderCommitSyncIssue("up/widgets", "main", nil, "").Body; !strings.Contains(got, "up/widgets@main") {
		t.Errorf("empty range body = %q", got)
	}
	if got := RenderCommitSection("up/widgets", "main", nil); got != "" {
		t.Errorf("empty section = %q", got)
	}
	if got := AppendCommitSection("body", "  "); got != "body" {
		t.Errorf("empty append = %q", got)
	}
	if got := AppendCommitSection("body\n", "section"); got != "body\n\nsection\n" {
		t.Errorf("markerless append = %q", got)
	}
}

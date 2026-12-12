package upstreamwatch

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// releaseCommitsMux serves two releases (v2.0.0 new, v1.0.0 before the
// watermark), a v1.0.0...v2.0.0 compare with the given commits, and a
// commit-to-PR lookup answered from prsBySHA.
func releaseCommitsMux(t *testing.T, commits []map[string]any, prsBySHA map[string]string) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	rels, _ := json.Marshal([]releaseStub{
		{TagName: "v2.0.0", PublishedAt: pStr("2026-03-01T00:00:00Z")},
		{TagName: "v1.0.0", PublishedAt: pStr("2025-06-01T00:00:00Z")},
	})
	mux.HandleFunc("/repos/upstream/widgets/releases", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, string(rels)) })
	cmp, _ := json.Marshal(map[string]any{"total_commits": len(commits), "commits": commits})
	mux.HandleFunc("/repos/upstream/widgets/compare/v1.0.0...v2.0.0", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, string(cmp)) })
	mux.HandleFunc("/repos/upstream/widgets/commits/", func(w http.ResponseWriter, r *http.Request) {
		sha := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/upstream/widgets/commits/"), "/pulls")
		body, ok := prsBySHA[sha]
		if !ok {
			body = `[]`
		}
		writeJSON(w, body)
	})
	return mux
}

func releasesOnlySource(t *testing.T, mux *http.ServeMux) *GitHubSource {
	t.Helper()
	return NewGitHubSource(newTestClient(t, mux), "fork-org", "fork-repo", config.UpstreamWatchRepo{
		Upstream: "upstream/widgets",
		Sources:  []string{config.UpstreamSourceReleases},
	})
}

func commitStub(sha, msg string) map[string]any {
	return map[string]any{"sha": sha, "commit": map[string]any{"message": msg}}
}

const (
	forkPRJSON  = `[{"number":7,"merged_at":"2026-02-01T00:00:00Z","head":{"repo":{"full_name":"Fork-Org/fork-repo"}}}]`
	otherPRJSON = `[{"number":8,"merged_at":"2026-02-02T00:00:00Z","head":{"repo":{"full_name":"someone/fork-repo"}}}]`
	// An open PR from the fork that merely contains the commit is not where
	// the commit came from.
	openForkPRJSON = `[{"number":9,"head":{"repo":{"full_name":"fork-org/fork-repo"}}}]`
)

// A release whose commits include one from a PR with head.repo equal to the
// fork yields a breakdown without that commit (hivecommons/hive#22490).
func TestList_ReleaseDropsForkOriginCommits(t *testing.T) {
	mux := releaseCommitsMux(t, []map[string]any{
		commitStub("aaa111", "fix: fork's own change\n\nbody"),
		commitStub("bbb222", "feat: upstream change"),
		commitStub("ccc333", "chore: direct push"),
		commitStub("ddd444", "fix: open fork branch contains it"),
	}, map[string]string{"aaa111": forkPRJSON, "bbb222": otherPRJSON, "ddd444": openForkPRJSON})

	items, err := releasesOnlySource(t, mux).List(context.Background(), mustTime(t, "2026-01-01T00:00:00Z"))
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(items) != 1 || items[0].Ref != "release:v2.0.0" {
		t.Fatalf("items = %+v", items)
	}
	rel := items[0]
	var shas []string
	for _, c := range rel.Commits {
		shas = append(shas, c.SHA)
	}
	if got := strings.Join(shas, ","); got != "bbb222,ccc333,ddd444" {
		t.Fatalf("commits = %s, want bbb222,ccc333,ddd444 (aaa111 came from the fork)", got)
	}
	if rel.Commits[0].Subject != "feat: upstream change" {
		t.Errorf("subject = %q", rel.Commits[0].Subject)
	}
	if rel.ForkOriginCommits != 1 || rel.CommitsTruncated || rel.AllForkOrigin() {
		t.Errorf("fork-origin = %d truncated = %v all = %v", rel.ForkOriginCommits, rel.CommitsTruncated, rel.AllForkOrigin())
	}

	body := RenderIssue("upstream/widgets", rel, Judgement{Class: ClassFeature, Difficulty: DifficultyModerate}, "").Body
	for _, want := range []string{"### Commits to port (3)", "- `bbb222` feat: upstream change", "1 commit was left out as fork-origin"} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "aaa111") {
		t.Errorf("body lists the fork-origin commit:\n%s", body)
	}
}

func TestList_ReleaseAllForkOriginIsNotApplicable(t *testing.T) {
	mux := releaseCommitsMux(t, []map[string]any{
		commitStub("aaa111", "fix: one"),
		commitStub("eee555", "fix: two"),
	}, map[string]string{"aaa111": forkPRJSON, "eee555": forkPRJSON})

	items, err := releasesOnlySource(t, mux).List(context.Background(), mustTime(t, "2026-01-01T00:00:00Z"))
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(items) != 1 || !items[0].AllForkOrigin() || items[0].ForkOriginCommits != 2 {
		t.Fatalf("items = %+v, want one all-fork-origin release", items)
	}
	j, err := Judge(context.Background(), &fakeContents{}, items[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	if j.Applicable || !strings.Contains(j.Reason, "fork's own upstream pull requests") {
		t.Fatalf("judgement = %+v, want not applicable", j)
	}
}

func TestList_ReleaseCommitLookupFailureKeepsReleaseWithoutList(t *testing.T) {
	mux := releaseCommitsMux(t, []map[string]any{commitStub("aaa111", "fix: one")}, nil)
	// Replace the commit-to-PR lookup with a failing one.
	failing := http.NewServeMux()
	failing.HandleFunc("/repos/upstream/widgets/commits/", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	failing.Handle("/", mux)

	items, err := releasesOnlySource(t, failing).List(context.Background(), mustTime(t, "2026-01-01T00:00:00Z"))
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(items) != 1 || items[0].Commits != nil || items[0].ForkOriginCommits != 0 || items[0].AllForkOrigin() {
		t.Fatalf("items = %+v, want the release with no commit list", items)
	}
	body := RenderIssue("upstream/widgets", items[0], Judgement{}, "").Body
	if strings.Contains(body, "Commits to port") {
		t.Errorf("body renders a commit list it does not have:\n%s", body)
	}
}

func TestItemAllForkOrigin(t *testing.T) {
	tests := []struct {
		name string
		item Item
		want bool
	}{
		{"pr", Item{Kind: KindPR, ForkOriginCommits: 1}, false},
		{"unknown list", Item{Kind: KindRelease}, false},
		{"empty release", Item{Kind: KindRelease, Commits: []ReleaseCommit{}}, false},
		{"all fork", Item{Kind: KindRelease, Commits: []ReleaseCommit{}, ForkOriginCommits: 2}, true},
		{"some left", Item{Kind: KindRelease, Commits: []ReleaseCommit{{SHA: "a"}}, ForkOriginCommits: 2}, false},
		{"truncated", Item{Kind: KindRelease, Commits: []ReleaseCommit{}, ForkOriginCommits: 2, CommitsTruncated: true}, false},
	}
	for _, tc := range tests {
		if got := tc.item.AllForkOrigin(); got != tc.want {
			t.Errorf("%s: AllForkOrigin = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// GitHub lists releases in tag-creation order, so the previous release must
// come from publish time, not list position (hivecommons/hive#23220).
func TestList_ReleasePreviousTagFollowsPublishTime(t *testing.T) {
	mux := http.NewServeMux()
	rels, _ := json.Marshal([]releaseStub{
		{TagName: "v0.10.1", PublishedAt: pStr("2026-12-11T23:08:00Z")},
		{TagName: "v0.9.5", PublishedAt: pStr("2026-12-11T17:23:00Z")},
		{TagName: "v0.10.0", PublishedAt: pStr("2026-12-11T22:19:00Z")},
		{TagName: "v0.8.1", PublishedAt: pStr("2026-12-09T12:00:00Z")},
	})
	mux.HandleFunc("/repos/upstream/widgets/releases", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, string(rels)) })
	var compares []string
	mux.HandleFunc("/repos/upstream/widgets/compare/", func(w http.ResponseWriter, r *http.Request) {
		compares = append(compares, strings.TrimPrefix(r.URL.Path, "/repos/upstream/widgets/compare/"))
		writeJSON(w, `{"total_commits":0,"commits":[]}`)
	})

	if _, err := releasesOnlySource(t, mux).List(context.Background(), mustTime(t, "2026-12-10T00:00:00Z")); err != nil {
		t.Fatalf("List: %v", err)
	}
	sort.Strings(compares)
	want := "v0.8.1...v0.9.5,v0.9.5...v0.10.0,v0.10.0...v0.10.1"
	sort.Strings(compares)
	got := strings.Join(compares, ",")
	wantList := strings.Split(want, ",")
	sort.Strings(wantList)
	if got != strings.Join(wantList, ",") {
		t.Fatalf("compares = %s, want %s", got, strings.Join(wantList, ","))
	}
}

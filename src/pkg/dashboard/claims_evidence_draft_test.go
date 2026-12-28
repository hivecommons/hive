package dashboard

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// A draft pull request does not lift the no-evidence rule, but a commit the
// holder pushed to it restarts the window like any other commit
// (hivecommons/hive#26962). GitHub puts no event on the issue's timeline
// for such a push, so the timeline is empty in every case here.
func TestClaimEvidence_CommitOnTheIssuesDraft(t *testing.T) {
	const head = "c4b404b4698bbc448d0d3a980b767f5b03be3666"
	window := config.DefaultClaimNoEvidenceRelease
	for _, tc := range []struct {
		name      string
		prAuthor  string
		committer string
		age       time.Duration
		status    int
		released  int
	}{
		{name: "holder pushed to their own draft", prAuthor: "worker", committer: "Worker", age: 20 * time.Minute, status: http.StatusOK},
		{name: "holder pushed to a draft they took over", prAuthor: "earlier-worker", committer: "worker", age: 20 * time.Minute, status: http.StatusOK},
		{name: "commit could not be read", prAuthor: "worker", status: http.StatusInternalServerError},
		{name: "someone else pushed", prAuthor: "worker", committer: "bystander", age: 20 * time.Minute, status: http.StatusOK, released: 1},
		{name: "holder's commit is older than the window", prAuthor: "worker", committer: "worker", age: window + 30*time.Second, status: http.StatusOK, released: 1},
		{name: "commit no longer exists", prAuthor: "worker", status: http.StatusNotFound, released: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t0 := time.Now()
			now := t0.Add(window + time.Minute)
			hub, s, _, _ := evidenceHub(t, 26833, t0, now)
			stubItemActivity(hub)
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/myorg/repo1/commits/"+head {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				if tc.status != http.StatusOK {
					fmt.Fprint(w, `{"message":"no commit"}`)
					return
				}
				at := now.Add(-tc.age).UTC().Format(time.RFC3339)
				fmt.Fprintf(w, `{"sha":%q,"author":{"login":%q},"committer":{"login":%q},"commit":{"committer":{"date":%q}}}`,
					head, tc.committer, tc.committer, at)
			}))
			t.Cleanup(api.Close)
			s.deps.GHClient = ghpkg.NewClientForTest(api.URL, "myorg", []string{"repo1"}, s.logger)
			s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
				if repo != "myorg/repo1" || number != 26833 {
					return ghpkg.IssueClaim{}, false
				}
				return ghpkg.IssueClaim{Repo: repo, Issue: number, PRRepo: repo, PRNumber: 7, PRState: "open",
					PRAuthor: tc.prAuthor, PRHead: head, NeverMerges: true}, true
			}
			if n := hub.releaseEvidencelessClaims(now); n != tc.released {
				t.Errorf("%s: released %d claims, want %d", tc.name, n, tc.released)
			}
		})
	}
}

// A push to a branch with no pull request leaves nothing on the issue either
// (hivecommons/hive#27695): the claim lapsed while its holder still worked.
func TestClaimEvidence_PushedBranchWithoutAPullRequest(t *testing.T) {
	window := config.DefaultClaimNoEvidenceRelease
	for _, tc := range []struct {
		name, ref, actor string
		age              time.Duration
		status, released int
	}{
		{name: "holder pushed", ref: "fix/27620-row", actor: "Worker", age: 5 * time.Minute, status: http.StatusOK},
		{name: "pushed with the hive's token", ref: "fix/27620-row", actor: "hive-test[bot]", age: 5 * time.Minute, status: http.StatusOK},
		{name: "pushes could not be read", status: http.StatusInternalServerError},
		{name: "another issue's branch", ref: "fix/27621-row", actor: "worker", age: 5 * time.Minute, status: http.StatusOK, released: 1},
		{name: "someone else pushed", ref: "fix/27620-row", actor: "bystander", age: 5 * time.Minute, status: http.StatusOK, released: 1},
		{name: "the push is older than the window", ref: "fix/27620-row", actor: "worker", age: window + 30*time.Second, status: http.StatusOK, released: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t0 := time.Now()
			now := t0.Add(window + time.Minute)
			hub, s, _, _ := evidenceHub(t, 27620, t0, now)
			stubItemActivity(hub)
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/myorg/repo1/activity" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				if tc.status != http.StatusOK {
					fmt.Fprint(w, `{"message":"unavailable"}`)
					return
				}
				fmt.Fprintf(w, `[{"ref":%q,"activity_type":"push","timestamp":%q,"actor":{"login":%q}}]`,
					"refs/heads/"+tc.ref, now.Add(-tc.age).UTC().Format(time.RFC3339), tc.actor)
			}))
			t.Cleanup(api.Close)
			s.deps.GHClient = ghpkg.NewClientForTest(api.URL, "myorg", []string{"repo1"}, s.logger)
			s.deps.GHClient.SetAppBotLogin("hive-test[bot]")
			if n := hub.releaseEvidencelessClaims(now); n != tc.released {
				t.Errorf("released %d claims, want %d", n, tc.released)
			}
		})
	}
}

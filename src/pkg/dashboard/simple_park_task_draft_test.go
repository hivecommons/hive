package dashboard

import (
	"context"
	"slices"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#27581: a worker opened draft #27582, its turn ended and the
// next one failed. The hive then wrote that two workers had left the issue
// without a pull request. An open draft of a hive task is where the work and
// its questions are; the issue asks only once that draft is gone.
func TestAnIssueWithAHiveTasksDraftIsNotParked(t *testing.T) {
	draft := ghpkg.RepoWorkPR{Repo: "repo1", Number: 8, Draft: true, Bucket: "draft", HiveAttributed: true}
	person := draft
	person.HiveAttributed = false
	other := draft
	other.Number = 9
	asking := draft
	asking.Labels = []string{"needs-human"}
	for _, tc := range []struct {
		name string
		prs  []any
		asks bool
	}{
		{name: "a hive task's draft", prs: []any{draft}},
		{name: "a hive task's draft that asks a person itself", prs: []any{asking}},
		{name: "a person's own draft", prs: []any{person}, asks: true},
		{name: "a draft for something else", prs: []any{other}, asks: true},
		{name: "the draft is closed", asks: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &stallFallbackGH{}
			s, hub, it := issueFindingServer(t, fake)
			s.deps.IssueClaimed = func(_ string, number int) (ghpkg.IssueClaim, bool) {
				return ghpkg.IssueClaim{Repo: it.Repo, Issue: number, PRRepo: it.Repo, PRNumber: 8,
					PRState: ghpkg.PRStateOpen, NeverMerges: true}, true
			}
			s.deps.OpenPRLinkingIssue = func(string, int, []string) (ghpkg.OpenPRLink, bool) {
				return ghpkg.OpenPRLink{}, false
			}
			status := statusWith(it.Repo, map[string]any{"number": float64(it.Number), "title": "x"})
			status.Repos[0].NonActionablePrs = tc.prs
			s.UpdateStatus(status)
			now := time.Now()
			hub.simpleBookVanishedTurn("myorg/repo1#7", now)
			hub.simpleBookVanishedTurn("myorg/repo1#7", now)
			s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, now)

			var want []string
			if tc.asks {
				want = []string{"labels", "comment"}
			}
			if got := fake.record(); !slices.Equal(got, want) {
				t.Fatalf("writes = %v, want %v", got, want)
			}
		})
	}
}

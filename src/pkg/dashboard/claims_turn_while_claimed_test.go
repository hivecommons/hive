package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26985: while a worker holds an issue, the live-claim filter
// moves it out of the actionable list. Six workers in a row left it with
// nothing, and the count of turns looked only in that list.
func TestATurnOnAClaimedIssueIsCounted(t *testing.T) {
	const issue = 24491
	window := config.DefaultClaimNoEvidenceRelease
	for _, tc := range []struct {
		bucket string
		want   int
	}{
		{cardBucketClaimed, 1},
		{cardBucketInProgress, 1},
		{repoWorkBucketClaimedByPR, 0}, // an open pull request is not a turn without one
	} {
		t.Run(tc.bucket, func(t *testing.T) {
			t0 := time.Now()
			now := t0.Add(window + time.Minute)
			hub, s, _, _ := evidenceHub(t, issue, t0, now)
			stubItemActivity(hub)
			simpleMode(s, true)
			hub.stageStore = stagelabels.NewStore("", nil)
			s.stageStore = hub.stageStore
			hub.stageStore.Observe(stagelabels.Key("myorg/repo1", issue), stagelabels.Claimed, "")
			s.statusMu.Lock()
			s.status = &StatusPayload{Repos: []FrontendRepo{{
				Name: "repo1", Full: "myorg/repo1",
				NonActionableIssues: []any{ghpkg.RepoWorkIssue{Repo: "repo1", Number: issue, Bucket: tc.bucket}},
			}}}
			s.statusMu.Unlock()
			if n := hub.releaseEvidencelessClaims(now); n != 1 {
				t.Fatalf("released %d claims, want 1", n)
			}
			rec, _ := hub.stageStore.Get(stagelabels.Key("myorg/repo1", issue))
			if got := rec.ReworkRequeue.Count; got != tc.want {
				t.Fatalf("a quiet worker's turn on an issue listed as %s counted %d times, want %d", tc.bucket, got, tc.want)
			}
		})
	}
}

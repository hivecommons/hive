package dashboard

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#26818: the second worker opened the pull request and marked
// it ready. A minute later the hive wrote that two workers had left the issue
// without one, and its needs-human then kept that pull request from merging.
func TestAnIssueWithAnOpenPullRequestIsNotParked(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		ledger, neverMerges, forge bool
		asks                       bool
	}{
		// The incident: the ledger recorded the pull request while it still had
		// its work-in-progress label, the live listing already sees it as ready.
		{name: "ready on the forge, still a draft in the ledger", ledger: true, neverMerges: true, forge: true},
		{name: "open in the ledger", ledger: true},
		{name: "only a draft", ledger: true, neverMerges: true, asks: true},
		{name: "no pull request", asks: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &stallFallbackGH{}
			s, hub, it := issueFindingServer(t, fake)
			var open atomic.Bool
			open.Store(true)
			s.deps.IssueClaimed = func(_ string, number int) (ghpkg.IssueClaim, bool) {
				return ghpkg.IssueClaim{Repo: it.Repo, Issue: number, PRRepo: it.Repo, PRNumber: 8,
					PRState: ghpkg.PRStateOpen, NeverMerges: tc.neverMerges}, tc.ledger && open.Load()
			}
			s.deps.OpenPRLinkingIssue = func(_ string, number int, _ []string) (ghpkg.OpenPRLink, bool) {
				return ghpkg.OpenPRLink{Repo: it.Repo, Issue: number, PRRepo: it.Repo, PRNumber: 8}, tc.forge && open.Load()
			}
			s.UpdateStatus(statusWith(it.Repo, map[string]any{"number": float64(it.Number), "title": "x"}))
			now := time.Now()
			hub.simpleBookVanishedTurn("myorg/repo1#7", now)
			hub.simpleBookVanishedTurn("myorg/repo1#7", now)
			sweep := func() []string {
				s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, now)
				return fake.record()
			}

			ask := []string{"labels", "comment"}
			got := sweep()
			if tc.asks {
				if !slices.Equal(got, ask) {
					t.Fatalf("writes = %v, want the needs-human label and one comment", got)
				}
				return
			}
			if len(got) != 0 {
				t.Fatalf("writes while an open pull request closes the issue = %v, want none", got)
			}

			// It closed without merging: now the two turns are a loop.
			open.Store(false)
			if got := sweep(); !slices.Equal(got, ask) {
				t.Fatalf("writes once the pull request closed = %v, want the needs-human label and one comment", got)
			}
		})
	}
}

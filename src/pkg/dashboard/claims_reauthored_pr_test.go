package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The hive gave up on its own pull request, closed it and promised a fresh one
// for the issue. The claim held for the closed pull request must end, or the
// issue is offered to nobody until the claim runs out a day later. A pull
// request that closed for any other reason still keeps its claim.
func TestClaims_AgentClaimReleasedWhenHiveGaveUpOnItsPR(t *testing.T) {
	hub, s, l := claimsHub(t)
	hub.stageStore = stagelabels.NewStore("", time.Now)
	prs := map[int]int{1: 764, 2: 770} // issue -> its open pull request
	open := true
	s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
		pr, ok := prs[number]
		if repo != "repo1" || !ok || !open {
			return ghpkg.IssueClaim{}, false
		}
		return ghpkg.IssueClaim{Repo: "repo1", Issue: number, PRRepo: "repo1", PRNumber: pr,
			PRAuthor: "hive[bot]", PRState: ghpkg.PRStateOpen, Closing: true}, true
	}
	for issue := range prs {
		if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: issue, Holder: "scanner-5", HolderID: "scanner-5", Kind: claims.KindAgent}); err != nil {
			t.Fatal(err)
		}
	}
	key := stagelabels.Key("myorg/repo1", 764)
	hub.stageStore.Observe(key, stagelabels.Fixing, stagelabels.ReauthoringReason(1))
	hub.stageStore.MarkReauthored(key, 1, "deadbeef", 7, time.Now())

	if n := hub.sweepPRHeldClaims(); n != 0 {
		t.Fatalf("sweep released %d claims while both pull requests are open, want 0", n)
	}

	open = false
	if n := hub.sweepPRHeldClaims(); n != 1 {
		t.Fatalf("sweep released %d claims after the hive gave up on a held pull request, want 1", n)
	}
	if c, ok := l.Lookup("myorg/repo1", 1); ok {
		t.Fatalf("claim %+v survived the hive giving up on its pull request", c)
	}
	if _, ok := l.Lookup("myorg/repo1", 2); !ok {
		t.Fatal("a pull request that closed for another reason released its claim")
	}
}

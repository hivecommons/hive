package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/delegatedecision"
)

// A claim outlives the pull request it was kept for. The row must not say
// there never was one.
func TestNextStepClaimWhyAfterItsPullRequestEnded(t *testing.T) {
	it := nextStepIssue(func(it *StageTrackerItem) {
		it.Stage, it.Claimant = 20, &StageTrackerClaimant{Kind: claimantKindClanker, Login: "dana", Since: nextStepAgo(24 * time.Hour), Source: claimantSourceClaimLedger}
	})
	step := stageTrackerNextStepStuck(it, time.Now(), nextStepClaimStallTest)
	if step == nil {
		t.Fatal("a claim held for 24 h with no open pull request must ask")
	}
	if want := "dana's worker has held this for 24 h and has no open pull request"; step.Why != want {
		t.Errorf("why = %q, want %q", step.Why, want)
	}
}

// "Let hive decide" reads the pull request a claim was kept for. In the mock,
// #9 is an open pull request and #42 is closed.
func TestNextStepDecideClaimKeptForAPullRequest(t *testing.T) {
	const worker, holderID = "dana", "c-dana#one"
	for _, tc := range []struct {
		name       string
		pr         int
		stageSince time.Duration // how long the row has read as claimed
		rule       string
		says       string
		free       bool // the claim is gone afterwards
	}{
		{"still open", 9, 72 * time.Hour, delegatedecision.CannotDecideRule(nextStepClaim),
			"The hive cannot decide this: it waits for pull request #9; finish or close that pull request.", false},
		{"closed long ago", 42, 72 * time.Hour, delegatedecision.RuleStaleClaim,
			"Claim released: dana's worker held this for 24 h and has no open pull request, so another worker may take it.", true},
		{"closed just now", 42, 10 * time.Minute, delegatedecision.CannotDecideRule(nextStepClaim),
			"The hive cannot decide this: pull request #42 is no longer open, and dana's worker may still be working; give it time, or close the issue.", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newDelegatedServer(t, &repoItemDecisionMock{fixedIssueClosedBy: 41})
			upstreamOfTheOneRule(srv) // with the rule on, the hive releases this claim itself and refuses the click
			l, err := claims.New("", claims.Policy{}, claims.Hooks{})
			if err != nil {
				t.Fatal(err)
			}
			for ago := 24 * time.Hour; ago >= 0; ago -= 30 * time.Minute {
				l.SetNow(func() time.Time { return time.Now().Add(-ago) })
				if _, err := l.Claim(claims.Request{Repo: "testorg/testrepo", Issue: 7, Holder: worker, HolderID: holderID, Kind: claims.KindContributor, TTL: time.Hour}); err != nil {
					t.Fatal(err)
				}
			}
			l.SetNow(time.Now)
			if _, ok := l.HoldForPR(holderID, claims.Key("testorg/testrepo", 7), "testorg/testrepo", tc.pr); !ok {
				t.Fatal("the claim was not kept for the pull request")
			}
			srv.deps.IssueClaims = l
			resp := StageTrackerResponse{Items: []StageTrackerItem{nextStepIssue(func(it *StageTrackerItem) {
				it.Stage, it.StageSince = 20, nextStepAgo(tc.stageSince)
				it.Claimant = &StageTrackerClaimant{Kind: claimantKindClanker, Login: worker, Since: nextStepAgo(24 * time.Hour), Source: claimantSourceClaimLedger}
			})}}
			srv.stageTrackerApplyConsistency(&resp)
			srv.stageTrackerCacheMu.Lock()
			srv.stageTrackerCache.items, srv.stageTrackerCache.generatedAt = resp.Items, time.Now()
			srv.stageTrackerCacheMu.Unlock()

			job := decodeDelegatedJob(t, postDelegated(t, srv, 7, "writer", `{"type":"issue"}`, nil))
			if job.Decision == nil || job.Result == nil {
				t.Fatalf("job = %+v, want a decision and a result", job)
			}
			if job.Result.Outcome != tc.says {
				t.Errorf("outcome = %q, want %q", job.Result.Outcome, tc.says)
			}
			if job.Decision.Rule != tc.rule {
				t.Errorf("rule = %q, want %q", job.Decision.Rule, tc.rule)
			}
			if _, held := l.Lookup("testorg/testrepo", 7); held == tc.free {
				t.Errorf("claim held = %v, want %v", held, !tc.free)
			}
		})
	}
}

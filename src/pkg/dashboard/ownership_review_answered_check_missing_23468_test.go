package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#23468: projectbluefin/media-writer#477's owner approved
// the head, answering the review's requires_human question, while the
// tracker already waited on required-check-missing:actionlint (the PR
// reports it as "actionlint / actionlint" through its entry workflow). The
// dashboard row kept saying "the review asks a person"; it must name the
// missing check, and the rename, instead.
func TestReviewAnsweredMissingRequiredCheck23468(t *testing.T) {
	const head = "16449ff4deadbeef"
	pr := withHead12329(hivePR11565("stage/050-review-pending"), head)
	asked := verdict12377(pr, head, review.VerdictRequiresHuman) // recorded now-2h

	approved := func(p github.PullRequest, commit string, at time.Time) github.PullRequest {
		p.Protection = &github.ProtectionFacts{
			RequiredChecksKnown:          true,
			MissingRequiredChecks:        []string{"actionlint"},
			LatestHumanReviewState:       github.ReviewDecisionApproved,
			LatestHumanReviewBy:          "Danathar",
			LatestHumanReviewSubmittedAt: at,
			LatestHumanReviewCommit:      commit,
		}
		p.CIActivity = &github.PRCIActivity{Head: head, Checks: []github.PRActivityCheck{
			{Name: "actionlint / actionlint", State: "completed", Conclusion: "success", Head: head},
			{Name: "pr / windows-ci-required", State: "completed", Conclusion: "success", Head: head},
		}}
		return p
	}
	answerAt := ownershipNow11565.Add(-time.Hour)

	for _, tc := range []struct {
		name     string
		pr       github.PullRequest
		env      ownershipEnv
		code     string
		band     string
		contains []string
		notHas   []string
	}{
		{
			name: "owner approval on the head, renamed required check",
			pr:   approved(pr, head, answerAt),
			env:  ownershipEnv11565(6),
			code: OwnershipReasonReviewAnsweredCheckMissing, band: cardBandTurnOther,
			contains: []string{"@Danathar's approval answered Hive's review on this head", "required check actionlint not reported", "this PR renames required check `actionlint` as `actionlint / actionlint`", "On pull requests", "if this repo uses a merge queue", "no single set of required contexts need match both events", "A repo admin must reconcile branch protection"},
			notHas:   []string{"needs a human decision"},
		},
		{
			name: "approval on an earlier head still asks a person",
			pr:   approved(pr, "older-head", answerAt),
			env:  ownershipEnv11565(6),
			code: OwnershipReasonReviewRequiresHuman, band: cardBandDecide,
		},
		{
			name: "approval of unknown commit still asks a person",
			pr:   approved(pr, "", answerAt),
			env:  ownershipEnv11565(6),
			code: OwnershipReasonReviewRequiresHuman, band: cardBandDecide,
		},
		{
			name: "approval with no submitted time still asks a person",
			pr:   approved(pr, head, time.Time{}),
			env:  ownershipEnv11565(6),
			code: OwnershipReasonReviewRequiresHuman, band: cardBandDecide,
		},
		{
			name: "approval with a standing change request still asks a person",
			pr: func(p github.PullRequest) github.PullRequest {
				p = approved(p, head, answerAt)
				p.Protection.ChangesRequestedBy = []string{"someone-else"}
				return p
			}(pr),
			env:  ownershipEnv11565(6),
			code: OwnershipReasonReviewRequiresHuman, band: cardBandDecide,
		},
		{
			name: "approval before the verdict still asks a person",
			pr:   approved(pr, head, asked.RecordedAt.Add(-time.Minute)),
			env:  ownershipEnv11565(6),
			code: OwnershipReasonReviewRequiresHuman, band: cardBandDecide,
		},
		{
			name: "no approval still asks a person",
			pr: func(p github.PullRequest) github.PullRequest {
				p.Protection = &github.ProtectionFacts{RequiredChecksKnown: true, MissingRequiredChecks: []string{"actionlint"}}
				return p
			}(pr),
			env:  ownershipEnv11565(6),
			code: OwnershipReasonReviewRequiresHuman, band: cardBandDecide,
		},
		{
			name: "approval but no missing check keeps the answered wording",
			pr: func(p github.PullRequest) github.PullRequest {
				p.Protection = &github.ProtectionFacts{
					RequiredChecksKnown:          true,
					LatestHumanReviewState:       github.ReviewDecisionApproved,
					LatestHumanReviewBy:          "Danathar",
					LatestHumanReviewSubmittedAt: answerAt,
					LatestHumanReviewCommit:      head,
				}
				return p
			}(pr),
			env:  ownershipEnv11565(6),
			code: OwnershipReasonReviewRequiresHuman, band: cardBandDecide,
		},
		{
			name: "missing check with no renamed report names it plainly",
			pr: func(p github.PullRequest) github.PullRequest {
				q := approved(p, head, answerAt)
				q.CIActivity = &github.PRCIActivity{Head: head, Checks: []github.PRActivityCheck{
					{Name: "pr / windows-ci-required", State: "completed", Conclusion: "success", Head: head},
				}}
				return q
			}(pr),
			env:      ownershipEnv11565(6),
			code:     OwnershipReasonReviewAnsweredCheckMissing,
			band:     cardBandTurnOther,
			contains: []string{"required check actionlint not reported on this head", "A repo admin must find out why it has not run"},
			notHas:   []string{"renames required check", "needs a human decision"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := tc.env
			env.reviewVerdicts = []review.Aggregate{asked}
			got := decidePROwnership(tc.pr, false, env)
			if !got.YourTurn || got.ReasonCode != tc.code {
				t.Fatalf("got %+v, want your turn with code %q", got, tc.code)
			}
			for _, want := range tc.contains {
				if !strings.Contains(got.Reason, want) {
					t.Fatalf("reason = %q, want it to contain %q", got.Reason, want)
				}
			}
			for _, unwanted := range tc.notHas {
				if strings.Contains(got.Reason, unwanted) {
					t.Fatalf("reason = %q, must not contain %q", got.Reason, unwanted)
				}
			}
			band := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: tc.pr, ownership: &got}, cardTestInputs(nil))
			if band.Key != tc.band || band.ReasonCode != "ownership:"+tc.code {
				t.Fatalf("card band = %q (%s), want %q (ownership:%s)", band.Key, band.ReasonCode, tc.band, tc.code)
			}
		})
	}

	t.Run("recorded decision approve with a missing check", func(t *testing.T) {
		p := approved(pr, "", time.Time{})
		p.Protection.LatestHumanReviewState = ""
		req := decisionAnswer(pr, head, review.HumanChangeRequestKindApprove, answerAt)
		env := answeredEnv(t, []review.Aggregate{asked}, review.DispatchState{}, req)
		got := decidePROwnership(p, false, env)
		if got.ReasonCode != OwnershipReasonReviewAnsweredCheckMissing {
			t.Fatalf("got %+v, want %q: a recorded /hive decision approve answers the question too", got, OwnershipReasonReviewAnsweredCheckMissing)
		}
		if !strings.Contains(got.Reason, "@Danathar's /hive decision approve answered Hive's review on this head") {
			t.Fatalf("reason = %q, want it to name the recorded approval", got.Reason)
		}
		if !strings.Contains(got.Reason, "the review hold lifts on a GitHub Approve review or a /hive approve reply") {
			t.Fatalf("reason = %q, want it to keep the hold-lifting instruction a decision approve does not satisfy", got.Reason)
		}
	})
}

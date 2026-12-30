package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#28611: on projectbluefin/documentation#2070 the review asked
// a person, the maintainer the stage pass accepts (Danathar) posted a GitHub
// Approve on that head, and the hive moved the PR to the pre-merge soak. The
// ownership pass still said "Hive's review needs a human decision" and kept
// the row your turn, because only a `/hive decision` answered it. The
// accepted approver's GitHub approval on the head, after the verdict, now
// answers it; a new push, a later verdict, a change request, an approval by
// anybody else, or a hold that is not a requires_human one still asks.
func TestReviewAnsweredByGitHubApproval28611(t *testing.T) {
	const head = "f04c0c9bdeadbeef"
	pr := withHead12329(hivePR11565("stage/050-review-pending"), head)
	asked := verdict12377(pr, head, review.VerdictRequiresHuman)
	answerAt := ownershipNow11565.Add(-time.Hour)
	approved := func(by, commit string, at time.Time) github.PullRequest {
		p := pr
		p.Protection = &github.ProtectionFacts{
			LatestHumanReviewState:       github.ReviewDecisionApproved,
			LatestHumanReviewBy:          by,
			LatestHumanReviewSubmittedAt: at,
			LatestHumanReviewCommit:      commit,
		}
		return p
	}
	accepts := func(login string) ownershipEnv {
		env := ownershipEnv11565(6)
		env.stageApprover = func(github.PullRequest) string { return login }
		return env
	}

	for _, tc := range []struct {
		name     string
		pr       github.PullRequest
		env      ownershipEnv
		verdicts []review.Aggregate
		yourTurn bool
	}{
		{name: "the accepted approver's approval on the head answers", pr: approved("Danathar", head, answerAt), env: accepts("Danathar")},
		{name: "login case does not matter", pr: approved("danathar", head, answerAt), env: accepts("@Danathar")},
		{name: "approval on an older head asks again", pr: approved("Danathar", "older-head", answerAt), env: accepts("Danathar"), yourTurn: true},
		{name: "approval of unknown commit asks", pr: approved("Danathar", "", answerAt), env: accepts("Danathar"), yourTurn: true},
		{name: "approval before the verdict asks", pr: approved("Danathar", head, asked.FirstRecorded().Add(-time.Minute)), env: accepts("Danathar"), yourTurn: true},
		{name: "approval with no time asks", pr: approved("Danathar", head, time.Time{}), env: accepts("Danathar"), yourTurn: true},
		{name: "an approval the stage pass did not accept asks", pr: approved("someone", head, answerAt), env: accepts("Danathar"), yourTurn: true},
		{name: "no accepted approver asks", pr: approved("Danathar", head, answerAt), env: accepts(""), yourTurn: true},
		{name: "no stage reader asks", pr: approved("Danathar", head, answerAt), env: ownershipEnv11565(6), yourTurn: true},
		{
			name: "a standing change request asks",
			pr: func() github.PullRequest {
				p := approved("Danathar", head, answerAt)
				p.Protection.ChangesRequestedBy = []string{"other"}
				return p
			}(),
			env: accepts("Danathar"), yourTurn: true,
		},
		{
			name: "a changes-requested review is never an answer",
			pr: func() github.PullRequest {
				p := approved("Danathar", head, answerAt)
				p.Protection.LatestHumanReviewState = github.ReviewDecisionChangesRequested
				return p
			}(),
			env: accepts("Danathar"), yourTurn: true,
		},
		{
			name: "a later verdict that asks again asks",
			pr:   approved("Danathar", head, answerAt),
			env:  accepts("Danathar"),
			verdicts: func() []review.Aggregate {
				later := asked
				later.FirstRecordedAt = answerAt.Add(time.Minute)
				later.RecordedAt = later.FirstRecordedAt
				return []review.Aggregate{later}
			}(),
			yourTurn: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := tc.env
			env.reviewVerdicts = tc.verdicts
			if env.reviewVerdicts == nil {
				env.reviewVerdicts = []review.Aggregate{asked}
			}
			got := decidePROwnership(tc.pr, false, env)
			if tc.yourTurn {
				if !got.YourTurn || got.ReasonCode != OwnershipReasonReviewRequiresHuman {
					t.Fatalf("got %+v, want your turn with %q", got, OwnershipReasonReviewRequiresHuman)
				}
				return
			}
			if got.YourTurn || !got.WaitingElsewhere {
				t.Fatalf("got %+v, want waiting elsewhere: the approval answered the review", got)
			}
			if !strings.Contains(got.Reason, "approved this head on GitHub") || strings.Contains(got.Reason, "needs a human decision") {
				t.Fatalf("reason = %q", got.Reason)
			}
		})
	}
}

// hivecommons/hive#28620 review: the answered wait says the hive merges the
// pull request once its checks, soak and holds are clear, which is false
// wherever no Hive lane merges. A hand-merge verdict (auto-merge off, a hive
// below the autonomy level that merges, a breaking change, a human merge)
// and an author no merge lane admits still ask for the hand merge instead of
// waiting on a merge that will not happen; where the hive does merge, the
// wait stands.
func TestReviewAnsweredHandMergeStillAsks28620(t *testing.T) {
	const head = "f04c0c9bdeadbeef"
	pr := withHead12329(hivePR11565("stage/095-pre-merge-soak"), head)
	pr.Protection = &github.ProtectionFacts{
		LatestHumanReviewState:       github.ReviewDecisionApproved,
		LatestHumanReviewBy:          "Danathar",
		LatestHumanReviewSubmittedAt: ownershipNow11565.Add(-time.Hour),
		LatestHumanReviewCommit:      head,
	}
	env := ownershipEnv11565(6)
	env.stageApprover = func(github.PullRequest) string { return "Danathar" }
	env.reviewVerdicts = []review.Aggregate{verdict12377(pr, head, review.VerdictRequiresHuman)}
	decide := func(pr github.PullRequest, verdict *github.MergeVerdict) Ownership {
		return decidePROwnershipGated(pr, verdict, false, config.DashboardIssueBandsConfig{}, env)
	}

	if got := decide(pr, nil); got.YourTurn || !got.WaitingElsewhere || !strings.Contains(got.Reason, "approved this head on GitHub") {
		t.Fatalf("got %+v, want the answered wait: where the hive merges, the wait stands", got)
	}
	handMerge := &github.MergeVerdict{State: github.MergeVerdictOutstanding,
		Reason: "auto-merge is off for this repo — a person merges it", HandMerge: true}
	if got := decide(pr, handMerge); !got.YourTurn || got.ReasonCode != OwnershipReasonHandMerge || !strings.Contains(got.Reason, "Hive will not merge this PR") {
		t.Fatalf("got %+v, want your turn asking for the hand merge a hand-merge verdict names", got)
	}
	// An eligible verdict on an author no merge lane admits is a hand merge
	// too (prNeedsHandMerge), not a wait on the hive.
	env.mergeLaneTakesAuthor = func(string, string) bool { return false }
	person := pr
	person.HiveAgent, person.Author = "", "alice"
	eligible := &github.MergeVerdict{State: github.MergeVerdictEligible, Reason: "the sweep would merge this now"}
	if got := decide(person, eligible); !got.YourTurn || got.ReasonCode != OwnershipReasonHandMerge {
		t.Fatalf("got %+v, want your turn asking for the hand merge an unadmitted author needs", got)
	}
}

// githubApprovalAnswers is the one rule the tracker row and the ownership
// pass share (hivecommons/hive#28611).
func TestGitHubApprovalAnswers28611(t *testing.T) {
	const head = "f04c0c9bdeadbeef"
	since := time.Date(2026, 12, 30, 13, 29, 1, 0, time.UTC)
	at := time.Date(2026, 12, 30, 13, 35, 43, 0, time.UTC)
	f := func(mut func(*github.ProtectionFacts)) *github.ProtectionFacts {
		p := &github.ProtectionFacts{LatestHumanReviewState: github.ReviewDecisionApproved, LatestHumanReviewBy: "Danathar", LatestHumanReviewSubmittedAt: at, LatestHumanReviewCommit: "f04c0c9b"}
		if mut != nil {
			mut(p)
		}
		return p
	}
	if by, ok := githubApprovalAnswers(f(nil), head, since, "Danathar"); !ok || by != "Danathar" {
		t.Fatalf("an abbreviated commit of the head, after the verdict, by the accepted approver: got %q %v", by, ok)
	}
	if _, ok := githubApprovalAnswers(f(nil), head, time.Time{}, "Danathar"); !ok {
		t.Fatal("an untimed question is answered by an approval on the head")
	}
	for name, tc := range map[string]struct {
		facts    *github.ProtectionFacts
		head     string
		since    time.Time
		accepted string
	}{
		"no facts":                {nil, head, since, "Danathar"},
		"no head":                 {f(nil), "", since, "Danathar"},
		"nobody accepted":         {f(nil), head, since, ""},
		"another approver":        {f(nil), head, since, "octocat"},
		"another head":            {f(nil), "0123456789abcdef", since, "Danathar"},
		"unknown commit":          {f(func(p *github.ProtectionFacts) { p.LatestHumanReviewCommit = "" }), head, since, "Danathar"},
		"before the ask":          {f(nil), head, at.Add(time.Second), "Danathar"},
		"same instant":            {f(nil), head, at, "Danathar"},
		"no submitted time":       {f(func(p *github.ProtectionFacts) { p.LatestHumanReviewSubmittedAt = time.Time{} }), head, since, "Danathar"},
		"changes requested":       {f(func(p *github.ProtectionFacts) { p.LatestHumanReviewState = github.ReviewDecisionChangesRequested }), head, since, "Danathar"},
		"a change request stands": {f(func(p *github.ProtectionFacts) { p.ChangesRequestedBy = []string{"other"} }), head, since, "Danathar"},
	} {
		if by, ok := githubApprovalAnswers(tc.facts, tc.head, tc.since, tc.accepted); ok {
			t.Errorf("%s: answered by %q, want no answer", name, by)
		}
	}
}

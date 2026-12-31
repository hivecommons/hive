package github

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A maintainer's `/hive decision approve` on an adopted contributor PR at
// 074 that the hive was not asking about was dropped in silence: the PR is
// not at 085 or 070 and no verdict asks a person, so the sweep skipped it.
// A trusted maintainer now gets one reply saying nothing was recorded and
// what works instead; anyone else still gets silence.

func notAskedPR(commenter string) unparkWireIssue {
	pr := parkedPR(41, "contributor", []string{stagelabels.AdoptedByHive.Label(), "role/contributor", "author/clanker"}, humanComment(70, commenter, "/hive decision approve"))
	pr.CommentCount = 1
	pr.UpdatedAt = unparkNow()
	return pr
}

func TestSweepIssueUnparkCommandsDecisionNotAskedRepliesOnce(t *testing.T) {
	pr := notAskedPR("danathar")
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"danathar": "admin"})
	store := review.NewHumanChangeRequests("")
	opts := IssueUnparkSweepOptions{
		HumanChangeRequests: store,
		TrustedMerger:       trustedMergerSet("danathar"),
		PRDecisionAsked:     newAskedVerdicts(map[int]string{}).fn,
	}

	result, err := c.SweepIssueUnparkCommands(context.Background(), opts)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if result.Replies != 1 || len(result.PRDecisions) != 0 || store.Len() != 0 {
		t.Fatalf("result = %+v store=%d, want one reply and nothing recorded", result, store.Len())
	}
	if len(rec.posted[41]) != 1 {
		t.Fatalf("posted = %v, want one reply", rec.posted[41])
	}
	reply := rec.posted[41][0]
	for _, want := range []string{
		fmt.Sprintf("%s%d -->", unparkReplyMarkerPrefix, 70),
		"Nothing was recorded: the hive is not asking a decision on this PR's current head",
		"`" + stagelabels.AdoptedByHive.Label() + "`",
		"`" + PRNeedsDecisionStageLabel + "`",
		"GitHub review), or reply `/hive approve`",
		"The hive adopted this PR in place",
	} {
		if !strings.Contains(reply, want) {
			t.Fatalf("reply lacks %q:\n%s", want, reply)
		}
	}
	if strings.Contains(reply, "Approval recorded by") || strings.Contains(reply, prDecisionHeadMarker) {
		t.Fatalf("reply reads as a recorded decision, which the restart path would rebuild:\n%s", reply)
	}
	if len(rec.added[41]) != 0 || len(rec.removed[41]) != 0 {
		t.Fatalf("labels touched: added %v removed %v", rec.added[41], rec.removed[41])
	}

	// The reply is on the thread now: the next pass posts nothing.
	issues := []unparkWireIssue{pr}
	issues[0].Comments = append(issues[0].Comments, unparkWireComment{ID: 9001, Body: reply, User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkNow(), UpdatedAt: unparkNow()})
	issues[0].CommentCount = 2
	c2, rec2 := newUnparkPRClient(t, issues, map[string]string{"danathar": "admin"})
	result2, err := c2.SweepIssueUnparkCommands(context.Background(), opts)
	if err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if result2.Replies != 0 || len(rec2.posted[41]) != 0 {
		t.Fatalf("second sweep replied again: %+v posted=%v", result2, rec2.posted[41])
	}
}

// The decision path's bar, unchanged: no reply to a commenter outside the
// merger trust, to a merger without write access, or to a bot.
func TestSweepIssueUnparkCommandsDecisionNotAskedSilentForUntrusted(t *testing.T) {
	cases := []struct {
		name        string
		commenter   string
		permissions map[string]string
		trusted     []string
	}{
		{name: "not a trusted merger", commenter: "drive-by", permissions: map[string]string{"drive-by": "admin"}, trusted: []string{"danathar"}},
		{name: "trusted merger without write access", commenter: "danathar", permissions: map[string]string{"danathar": "read"}, trusted: []string{"danathar"}},
		{name: "a bot", commenter: "helper[bot]", permissions: map[string]string{"helper[bot]": "admin"}, trusted: []string{"helper[bot]"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := newUnparkPRClient(t, []unparkWireIssue{notAskedPR(tc.commenter)}, tc.permissions)
			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
				HumanChangeRequests: review.NewHumanChangeRequests(""),
				TrustedMerger:       trustedMergerSet(tc.trusted...),
				PRDecisionAsked:     newAskedVerdicts(map[int]string{}).fn,
			})
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if result.Replies != 0 || len(rec.posted[41]) != 0 {
				t.Fatalf("replied to %s: %+v posted=%v", tc.commenter, result, rec.posted[41])
			}
		})
	}
}

// A decision the sweep already recorded from this comment (its
// acknowledgement failed to post, or it was routed another way) is not
// told "nothing was recorded" once the PR has left 085 and nothing asks.
func TestSweepIssueUnparkCommandsDecisionNotAskedSkipsRecordedComment(t *testing.T) {
	c, rec := newUnparkPRClient(t, []unparkWireIssue{notAskedPR("danathar")}, map[string]string{"danathar": "admin"})
	store := review.NewHumanChangeRequests("")
	if err := store.Record(review.HumanChangeRequest{Repo: "org/repo", Number: 41, HeadSHA: liveDecisionHead, Source: review.HumanChangeRequestSourceDecision, SourceID: 70, Actor: "danathar", Body: "approve", Kind: review.HumanChangeRequestKindApprove}); err != nil {
		t.Fatal(err)
	}
	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		HumanChangeRequests: store,
		TrustedMerger:       trustedMergerSet("danathar"),
		PRDecisionAsked:     newAskedVerdicts(map[int]string{}).fn,
	})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if result.Replies != 0 || len(rec.posted[41]) != 0 {
		t.Fatalf("replied to a recorded decision: %+v posted=%v", result, rec.posted[41])
	}
}

// A hive with no reviewer reads no verdicts (PRDecisionAsked nil): the
// reply names only the stage labels that admit a decision.
func TestSweepIssueUnparkCommandsDecisionNotAskedWithoutReviewer(t *testing.T) {
	c, rec := newUnparkPRClient(t, []unparkWireIssue{notAskedPR("danathar")}, map[string]string{"danathar": "admin"})
	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		HumanChangeRequests: review.NewHumanChangeRequests(""),
		TrustedMerger:       trustedMergerSet("danathar"),
	})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if result.Replies != 1 || len(rec.posted[41]) != 1 {
		t.Fatalf("result = %+v posted=%v, want one reply", result, rec.posted[41])
	}
	if reply := rec.posted[41][0]; strings.Contains(reply, "review swarm's verdict") || !strings.Contains(reply, "`"+stagelabels.Fixing.Label()+"`; post it again then") {
		t.Fatalf("reply names a verdict this hive never reads:\n%s", reply)
	}
}

// hivecommons/hive#29138: a maintainer's `/hive note` was answered with
// "nothing was recorded" on a PR the hive had approved and asked nothing on
// (hivecommons/quorum-companion#610), so nobody was given the work.
func TestSweepIssueUnparkCommandsNoteIsTakenOnAnyOpenPR(t *testing.T) {
	const note = "Add the changelog entry the review asks for."
	for _, tc := range []struct {
		name, author string
		labels       []string
		self         bool
		asked        map[int]string
	}{
		{name: "a person's PR with no stage label", author: "someone", labels: []string{"size/S"}},
		{name: "a question asked on an older head", author: "someone", asked: map[int]string{41: "1111111111111111111111111111111111111111"}},
		{name: "a clanker's PR", author: "contributor", labels: []string{stagelabels.Reviewed.Label(), "author/clanker"}},
		{name: "the hive's own PR", author: "hive[bot]", labels: []string{stagelabels.Reviewed.Label(), "author/hive"}, self: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := parkedPR(41, tc.author, tc.labels, humanComment(70, "danathar", "/hive note "+note))
			pr.CommentCount = 1
			pr.UpdatedAt = unparkNow()
			c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"danathar": "admin"})
			store := review.NewHumanChangeRequests("")
			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
				HumanChangeRequests: store,
				TrustedMerger:       trustedMergerSet("danathar"),
				PRDecisionAsked:     newAskedVerdicts(tc.asked).fn,
			})
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			req, ok := store.For("org/repo", 41, liveDecisionHead)
			if !ok || req.IsApproval() || req.Body != note || req.Actor != "danathar" || len(result.PRDecisions) != 1 {
				t.Fatalf("recorded = %+v, %v; result = %+v; want the note as a change request", req, ok, result)
			}
			facts := prDecisionFacts(t, c)
			if len(facts) != 1 || !facts[0].Instruction || facts[0].SelfAuthored != tc.self {
				t.Fatalf("stage facts = %+v, want one instruction (self-authored %v)", facts, tc.self)
			}
			if posted := strings.Join(rec.posted[41], "\n"); len(rec.posted[41]) != 1 || strings.Contains(posted, "Nothing was recorded") || !strings.Contains(posted, "recorded by @danathar") {
				t.Fatalf("posted = %v, want one acknowledgement", rec.posted[41])
			}
		})
	}
}

// A note that reads as an approval still needs an open question.
func TestSweepIssueUnparkCommandsApprovingNoteNeedsAQuestion(t *testing.T) {
	pr := notAskedPR("danathar")
	pr.Comments = []unparkWireComment{humanComment(70, "danathar", "/hive note approve")}
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"danathar": "admin"})
	store := review.NewHumanChangeRequests("")
	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("danathar")}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if store.Len() != 0 || len(rec.posted[41]) != 1 || !strings.Contains(rec.posted[41][0], "Nothing was recorded") {
		t.Fatalf("store=%d posted=%v, want nothing recorded", store.Len(), rec.posted[41])
	}
}

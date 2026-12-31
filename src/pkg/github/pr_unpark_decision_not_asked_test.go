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

// hivecommons/hive#29138, the live case on hivecommons/quorum-companion#610:
// a maintainer's `/hive note <instruction>` on a PR the hive is not asking
// about was answered "nothing was recorded", so no worker was given the
// task and the PR waited for hours. A direction is now work to hand out on
// any open PR: the decision path records it against the live head and the
// normal rework and takeover rules apply. Only the approval keeps the
// not-asked reply above, and only for a trusted merger with write access.

func notAskedDirectionPR(author string, labels []string) unparkWireIssue {
	pr := parkedPR(41, author, labels, humanComment(70, "clubanderson", "/hive note "+liveDecisionText))
	pr.CommentCount = 1
	pr.UpdatedAt = unparkNow()
	return pr
}

func TestSweepIssueUnparkCommandsNoteNotAskedOnHivePRRecordsWork(t *testing.T) {
	pr := notAskedDirectionPR("hive[bot]", []string{"author/hive"})
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"clubanderson": "admin"})
	store := review.NewHumanChangeRequests("")
	opts := IssueUnparkSweepOptions{
		HumanChangeRequests: store,
		TrustedMerger:       trustedMergerSet("clubanderson"),
		PRDecisionAsked:     newAskedVerdicts(map[int]string{}).fn,
	}

	result, err := c.SweepIssueUnparkCommands(context.Background(), opts)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.PRDecisions) != 1 {
		t.Fatalf("result = %+v, want one PR decision", result)
	}
	ev := result.PRDecisions[0]
	if ev.Number != 41 || ev.Actor != "clubanderson" || ev.HeadSHA != liveDecisionHead || ev.Decision != liveDecisionText || ev.Mode != string(prDecisionChangesRequested) {
		t.Fatalf("event = %+v", ev)
	}
	req, ok := store.For("org/repo", 41, liveDecisionHead)
	if !ok || req.Body != liveDecisionText || req.Kind != review.HumanChangeRequestKindChanges || req.SourceID != 70 || req.Actor != "clubanderson" {
		t.Fatalf("recorded request = %+v, %v", req, ok)
	}
	if len(rec.posted[41]) != 1 {
		t.Fatalf("posted = %v, want one reply", rec.posted[41])
	}
	reply := rec.posted[41][0]
	for _, want := range []string{
		unparkReplyMarkerPrefix + "70 -->",
		"Decision recorded by @clubanderson",
		"changes requested",
		"following your instruction verbatim",
	} {
		if !strings.Contains(reply, want) {
			t.Fatalf("reply missing %q:\n%s", want, reply)
		}
	}
	if strings.Contains(reply, "Nothing was recorded: the hive is not asking") {
		t.Fatalf("reply still drops the note:\n%s", reply)
	}
	// The second sweep answers nothing: the reply marker makes the comment
	// answered and the record stands.
	issues := []unparkWireIssue{pr}
	issues[0].Comments = append(issues[0].Comments, unparkWireComment{ID: 9001, Body: reply, User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkNow(), UpdatedAt: unparkNow()})
	issues[0].CommentCount = 2
	c2, rec2 := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})
	result2, err := c2.SweepIssueUnparkCommands(context.Background(), opts)
	if err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if len(result2.PRDecisions) != 0 || len(rec2.posted[41]) != 0 || store.Len() != 1 {
		t.Fatalf("second sweep repeated: %+v posted=%v store=%d", result2, rec2.posted[41], store.Len())
	}
}

// The incident's own shape: a contributor's clanker PR the hive was not
// asking about, so the recorded direction routes to the contributor's hive
// (hivecommons/hive#15159), not the hive's own author agent.
func TestSweepIssueUnparkCommandsNoteNotAskedOnClankerPRRoutesContributor(t *testing.T) {
	pr := notAskedDirectionPR("hanthor", []string{"author/clanker"})
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"clubanderson": "admin"})
	store := review.NewHumanChangeRequests("")

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		HumanChangeRequests: store,
		TrustedMerger:       trustedMergerSet("clubanderson"),
		PRDecisionAsked:     newAskedVerdicts(map[int]string{}).fn,
	})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.PRDecisions) != 1 {
		t.Fatalf("result = %+v, want one PR decision", result)
	}
	if result.PRDecisions[0].ToContributor != "hanthor" {
		t.Fatalf("event = %+v, want the direction routed to the contributor", result.PRDecisions[0])
	}
	req, ok := store.For("org/repo", 41, liveDecisionHead)
	if !ok || req.Body != liveDecisionText || req.Kind != review.HumanChangeRequestKindChanges {
		t.Fatalf("recorded request = %+v, %v", req, ok)
	}
	reply := rec.posted[41][0]
	for _, want := range []string{"Direction recorded by @clubanderson", "@hanthor's hive", "instruction below verbatim"} {
		if !strings.Contains(reply, want) {
			t.Fatalf("reply missing %q:\n%s", want, reply)
		}
	}
}

// The decision path's bar, unchanged for a direction: a commenter outside
// the merger trust, or one without write access, gets silence and no record.
func TestSweepIssueUnparkCommandsNoteNotAskedSilentForUntrusted(t *testing.T) {
	cases := []struct {
		name        string
		commenter   string
		permissions map[string]string
		trusted     []string
	}{
		{name: "not a trusted merger", commenter: "drive-by", permissions: map[string]string{"drive-by": "admin"}, trusted: []string{"clubanderson"}},
		{name: "trusted merger without write access", commenter: "clubanderson", permissions: map[string]string{"clubanderson": "read"}, trusted: []string{"clubanderson"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pr := parkedPR(41, "hive[bot]", []string{"author/hive"}, humanComment(70, tc.commenter, "/hive note "+liveDecisionText))
			pr.CommentCount = 1
			pr.UpdatedAt = unparkNow()
			c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, tc.permissions)
			store := review.NewHumanChangeRequests("")
			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
				HumanChangeRequests: store,
				TrustedMerger:       trustedMergerSet(tc.trusted...),
				PRDecisionAsked:     newAskedVerdicts(map[int]string{}).fn,
			})
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if len(result.PRDecisions) != 0 || result.Replies != 0 || len(rec.posted[41]) != 0 || store.Len() != 0 {
				t.Fatalf("acted on %s's note: %+v posted=%v store=%d", tc.commenter, result, rec.posted[41], store.Len())
			}
		})
	}
}

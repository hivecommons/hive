package github

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26482 (seen on buzzsaw#322): the owner answered the
// reviewer's question in a plain comment, and nothing recognised it — only a
// `/hive decision` reply counts, and the PR sweep posted no hint, so the
// tracker showed the same question as open for hours. A plain comment from
// someone who may answer, posted after the question, now gets ONE reply
// naming the exact form the hive reads; nothing is recorded from it.

// A PR parked at 085 whose open question is answered in prose gets one
// reply naming the command form, once, and nothing recorded.
func TestSweepIssueUnparkCommandsPlainCommentOnParkedPRGetsCommandFormReply(t *testing.T) {
	pr := parkedPR(41, "danathar", []string{PRNeedsDecisionStageLabel}, humanComment(70, "clubanderson", "Yes, go ahead — land it before the freeze."))
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"clubanderson": "admin"})
	store := review.NewHumanChangeRequests("")

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		HumanChangeRequests: store,
		TrustedMerger:       trustedMergerSet("clubanderson"),
	})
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
		unparkReplyMarkerPrefix + "70 -->",
		"A plain comment is not read as the answer",
		"`/hive decision approve <why>`",
	} {
		if !strings.Contains(reply, want) {
			t.Fatalf("reply missing %q:\n%s", want, reply)
		}
	}
	// The hive does not author this PR, so the reply does not offer the
	// send-back form (an adopted PR is not looked up here, to spare the fetch).
	if strings.Contains(reply, "<your instructions>") {
		t.Fatalf("reply offers the send-back form on a PR the hive does not own:\n%s", reply)
	}

	// The marker answers the comment: the next pass posts nothing.
	issues := []unparkWireIssue{pr}
	issues[0].Comments = append(issues[0].Comments, unparkWireComment{ID: 9001, Body: reply, User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkNow(), UpdatedAt: unparkNow()})
	c2, rec2 := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})
	result2, err := c2.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("clubanderson")})
	if err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if result2.Replies != 0 || len(rec2.posted[41]) != 0 || store.Len() != 0 {
		t.Fatalf("second sweep repeated: %+v posted=%v store=%d", result2, rec2.posted[41], store.Len())
	}
}

// On the asked path (no 085 label; the review verdict asks about the head),
// only a plain comment posted after the question gets the reply; one posted
// before it stays silent, and a later `/hive decision` still wins over an
// earlier plain comment.
func TestSweepIssueUnparkCommandsPlainCommentOnAskedQuestion(t *testing.T) {
	now := time.Now().UTC()
	perms := map[string]string{"clubanderson": "admin"}
	trusted := trustedMergerSet("clubanderson")
	store := review.NewHumanChangeRequests("")

	// After the question: one reply naming the form.
	asked := newAskedVerdicts(map[int]string{41: liveDecisionHead})
	pr := parkedPR(41, "danathar", []string{stagelabels.ReturnedToContributor.Label()}, commentAt(70, "clubanderson", "Option A please", now.Add(-30*time.Minute)))
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, perms)
	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trusted, PRDecisionAsked: asked.fn})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if result.Replies != 1 || len(result.PRDecisions) != 0 || store.Len() != 0 {
		t.Fatalf("result = %+v store=%d, want one reply and nothing recorded", result, store.Len())
	}
	if len(rec.posted[41]) != 1 || !strings.Contains(rec.posted[41][0], "asked on head `e653b6d`") {
		t.Fatalf("posted = %v, want one reply naming the asked head", rec.posted[41])
	}

	// Before the question: silence.
	early := parkedPR(42, "danathar", []string{stagelabels.ReturnedToContributor.Label()}, commentAt(80, "clubanderson", "Option A please", now.Add(-90*time.Minute)))
	asked.heads[42] = liveDecisionHead
	asked.at[42] = now.Add(-time.Hour)
	c2, rec2 := newUnparkPRClient(t, []unparkWireIssue{early}, perms)
	result2, err := c2.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trusted, PRDecisionAsked: asked.fn})
	if err != nil {
		t.Fatalf("early sweep: %v", err)
	}
	if result2.Replies != 0 || len(rec2.posted[42]) != 0 {
		t.Fatalf("a comment from before the question got a reply: %+v posted=%v", result2, rec2.posted[42])
	}

	// A command posted after the plain comment is still the candidate: the
	// decision is recorded and no hint is posted.
	withCommand := parkedPR(43, "danathar", []string{stagelabels.ReturnedToContributor.Label()},
		commentAt(81, "clubanderson", "Option A please", now.Add(-30*time.Minute)),
		commentAt(82, "clubanderson", "/hive decision approve", now.Add(-10*time.Minute)))
	asked.heads[43] = liveDecisionHead
	c3, rec3 := newUnparkPRClient(t, []unparkWireIssue{withCommand}, perms)
	result3, err := c3.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trusted, PRDecisionAsked: asked.fn})
	if err != nil {
		t.Fatalf("command sweep: %v", err)
	}
	if len(result3.PRDecisions) != 1 || result3.Replies != 0 || store.Len() != 1 {
		t.Fatalf("command sweep: %+v store=%d, want the decision recorded with no hint", result3, store.Len())
	}
	if reply := strings.Join(rec3.posted[43], "\n"); strings.Contains(reply, "A plain comment is not read") {
		t.Fatalf("hint posted beside a recorded decision:\n%s", reply)
	}
}

// The reply is only for someone who may answer: a plain comment from a
// person without write access on the repository gets nothing, as before.
func TestSweepIssueUnparkCommandsPlainCommentWithoutWriteAccessIsSilent(t *testing.T) {
	pr := parkedPR(41, "danathar", []string{PRNeedsDecisionStageLabel}, humanComment(70, "stranger", "I think we should go with option A here."))
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"stranger": "read"})
	store := review.NewHumanChangeRequests("")

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		HumanChangeRequests: store,
		TrustedMerger:       trustedMergerSet("clubanderson", "stranger"),
	})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if result.Replies != 0 || len(rec.posted[41]) != 0 || store.Len() != 0 {
		t.Fatalf("result = %+v posted=%v, want silence for a commenter without write access", result, rec.posted[41])
	}
}

// The send-back form is offered only where the hive records it, and the
// wording does not claim a review question when none was asked.
func TestRenderPRPlainDecisionCommentReplyForms(t *testing.T) {
	own := renderPRPlainDecisionCommentReply("", true)
	if !strings.Contains(own, "`/hive decision <your instructions>`") || strings.Contains(own, "review question") {
		t.Fatalf("own PR reply = %s", own)
	}
	other := renderPRPlainDecisionCommentReply(liveDecisionHead, false)
	if strings.Contains(other, "<your instructions>") || !strings.Contains(other, "review question") {
		t.Fatalf("contributor PR reply = %s", other)
	}
}

// A PR re-staged to 070 for its rebase with the question still open (the
// sweep's asked path is not computed there; the reply looks it up) still gets the plain-comment reply.
func TestSweepIssueUnparkCommandsPlainCommentOnFixingPRGetsReply(t *testing.T) {
	pr := parkedPR(42, "hive[bot]", []string{stagelabels.Fixing.Label(), "author/hive"}, humanComment(71, "clubanderson", "Yes, go ahead."))
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"clubanderson": "admin"})
	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		HumanChangeRequests: review.NewHumanChangeRequests(""),
		TrustedMerger:       trustedMergerSet("clubanderson"),
		PRDecisionAsked:     newAskedVerdicts(map[int]string{42: liveDecisionHead}).fn,
	})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if result.Replies != 1 || len(rec.posted[42]) != 1 {
		t.Fatalf("result = %+v posted = %v, want one reply", result, rec.posted[42])
	}
	if !strings.Contains(rec.posted[42][0], "asked on head `e653b6d`") {
		t.Fatalf("posted = %v, want the reply to name the asked head", rec.posted[42])
	}
}

// An ordinary fixing PR (no open question) stays silent on a plain comment.
func TestSweepIssueUnparkCommandsPlainCommentOnOrdinaryFixingPRIsSilent(t *testing.T) {
	pr := parkedPR(43, "hive[bot]", []string{stagelabels.Fixing.Label(), "author/hive"}, humanComment(72, "clubanderson", "Looks fine to me."))
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"clubanderson": "admin"})
	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		HumanChangeRequests: review.NewHumanChangeRequests(""),
		TrustedMerger:       trustedMergerSet("clubanderson"),
		PRDecisionAsked:     newAskedVerdicts(map[int]string{}).fn,
	})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if result.Replies != 0 || len(rec.posted[43]) != 0 {
		t.Fatalf("result = %+v posted = %v, want silence", result, rec.posted[43])
	}
}

// A fixing PR whose question was already answered stays silent too: the 070
// gate is the open question itself, and a recorded decision closes it, so the
// reply stops firing from the pass that recorded the answer.
func TestSweepIssueUnparkCommandsPlainCommentOnFixingPRWithAnsweredQuestionIsSilent(t *testing.T) {
	store := review.NewHumanChangeRequests("")
	if err := store.Record(review.HumanChangeRequest{
		Repo:     "org/repo",
		Number:   44,
		HeadSHA:  liveDecisionHead,
		Source:   review.HumanChangeRequestSourceDecision,
		SourceID: 91,
		Actor:    "clubanderson",
		Body:     "/hive decision approve",
		Kind:     review.HumanChangeRequestKindApprove,
	}); err != nil {
		t.Fatalf("record: %v", err)
	}
	pr := parkedPR(44, "hive[bot]", []string{stagelabels.Fixing.Label(), "author/hive"}, humanComment(73, "clubanderson", "Yes, go ahead."))
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"clubanderson": "admin"})
	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		HumanChangeRequests: store,
		TrustedMerger:       trustedMergerSet("clubanderson"),
		PRDecisionAsked:     newAskedVerdicts(map[int]string{44: liveDecisionHead}).fn,
	})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if result.Replies != 0 || len(rec.posted[44]) != 0 {
		t.Fatalf("result = %+v posted = %v, want silence once the question is answered", result, rec.posted[44])
	}
}

// hivecommons/hive#26899 (seen on #26245): once the newest eligible plain
// comment has its marker reply, the sweep must stop there. It used to
// `continue` past the answered comment and pick the next older plain one,
// so every sweep posted one more identical reply, walking backwards through
// the PR's progress notes and notifying every subscriber each time.
func TestSweepIssueUnparkCommandsPlainCommentReplyStopsAtAnsweredNewest(t *testing.T) {
	pr := parkedPR(45, "danathar", []string{PRNeedsDecisionStageLabel},
		humanComment(60, "clubanderson", "Option A sounds right to me."),
		humanComment(61, "clubanderson", "To be clear, option A, before the freeze."))
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"clubanderson": "admin"})
	store := review.NewHumanChangeRequests("")

	// First sweep: one reply, on the newest eligible plain comment.
	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		HumanChangeRequests: store,
		TrustedMerger:       trustedMergerSet("clubanderson"),
	})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if result.Replies != 1 || len(rec.posted[45]) != 1 || store.Len() != 0 {
		t.Fatalf("result = %+v posted = %v store=%d, want one reply and nothing recorded", result, rec.posted[45], store.Len())
	}
	reply := rec.posted[45][0]
	if !strings.Contains(reply, unparkReplyMarkerPrefix+"61 -->") {
		t.Fatalf("reply does not answer the newest comment:\n%s", reply)
	}

	// Second sweep with the marker reply in the thread: the newest
	// eligible plain comment is answered, so the sweep stops instead of
	// walking back to the older one.
	issues := []unparkWireIssue{pr}
	issues[0].Comments = append(issues[0].Comments, unparkWireComment{ID: 9001, Body: reply, User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkNow(), UpdatedAt: unparkNow()})
	c2, rec2 := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})
	result2, err := c2.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("clubanderson")})
	if err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if result2.Replies != 0 || len(rec2.posted[45]) != 0 || store.Len() != 0 {
		t.Fatalf("second sweep walked back to an older comment: %+v posted=%v store=%d", result2, rec2.posted[45], store.Len())
	}

	// Third sweep with a plain comment newer than the marker reply: the
	// loop runs newest-first, so the newer comment is reached (and gets
	// its own reply) before the answered one can stop the walk — the
	// older comment 60 never gets one.
	issues[0].Comments = append(issues[0].Comments, humanComment(62, "clubanderson", "Still option A, before Friday."))
	c3, rec3 := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})
	result3, err := c3.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("clubanderson")})
	if err != nil {
		t.Fatalf("third sweep: %v", err)
	}
	if result3.Replies != 1 || len(rec3.posted[45]) != 1 || store.Len() != 0 {
		t.Fatalf("third sweep = %+v posted = %v store=%d, want one reply on the newer comment", result3, rec3.posted[45], store.Len())
	}
	if !strings.Contains(rec3.posted[45][0], unparkReplyMarkerPrefix+"62 -->") {
		t.Fatalf("third-sweep reply does not answer the newer comment:\n%s", rec3.posted[45][0])
	}
}

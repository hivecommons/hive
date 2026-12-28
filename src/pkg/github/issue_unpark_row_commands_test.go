package github

import (
	"context"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#27697: the comment commands match the dashboard's five
// row actions. `/hive note <text>` parses as `/hive decision <text>` (the
// row action "send back with a note"); `/hive close` and `/hive hold` are
// their own kinds.

func TestParseUnparkCommandRowActions(t *testing.T) {
	note, ok := parseUnparkCommand("/hive note drop the retry loop")
	if !ok || note.Kind != unparkCommandDecision || note.Decision != "drop the retry loop" {
		t.Fatalf("parse /hive note = %+v, %v; want a decision carrying the text", note, ok)
	}
	multiline, ok := parseUnparkCommand("/hive note drop the retry loop\n\nand add the regression test")
	if !ok || multiline.Kind != unparkCommandDecision || !strings.Contains(multiline.DecisionText(), "and add the regression test") {
		t.Fatalf("parse multiline /hive note = %+v, %v; want the lines after the command kept", multiline, ok)
	}
	if _, ok := parseUnparkCommand("/hive note"); ok {
		t.Fatal("a note with no text is not a command")
	}
	closeCmd, ok := parseUnparkCommand("/hive close superseded by the refactor")
	if !ok || closeCmd.Kind != unparkCommandClose || closeCmd.Decision != "superseded by the refactor" {
		t.Fatalf("parse /hive close = %+v, %v", closeCmd, ok)
	}
	bareClose, ok := parseUnparkCommand("/HIVE Close\nthanks")
	if !ok || bareClose.Kind != unparkCommandClose || bareClose.Decision != "" {
		t.Fatalf("parse bare /hive close = %+v, %v", bareClose, ok)
	}
	hold, ok := parseUnparkCommand("/hive hold until the audit is done")
	if !ok || hold.Kind != unparkCommandHold || hold.Decision != "until the audit is done" {
		t.Fatalf("parse /hive hold = %+v, %v", hold, ok)
	}
	bareHold, ok := parseUnparkCommand("/hive hold")
	if !ok || bareHold.Kind != unparkCommandHold || bareHold.Decision != "" {
		t.Fatalf("parse bare /hive hold = %+v, %v", bareHold, ok)
	}
}

// `/hive close` on a parked issue is the `/fixed` close with its own
// wording: park labels off, closed as completed, one reply.
func TestSweepIssueUnparkCommandsHiveCloseClosesParkedIssue(t *testing.T) {
	issue := parkedIssue(471, humanComment(51, "maintainer", "/hive close superseded by the refactor in #12"))
	issue.Labels = []wireLabel{{Name: "needs-human"}, {Name: NeedsDecisionStageLabel}, {Name: "hold"}, {Name: "kind/bug"}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})

	var audited []IssueUnparkEvent
	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		ClosedAudit: func(ev IssueUnparkEvent) { audited = append(audited, ev) },
	})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.Unparked) != 0 {
		t.Fatalf("/hive close is a close, not an un-park: %+v", result.Unparked)
	}
	if len(result.Closed) != 1 || result.Closed[0].Number != 471 || result.Closed[0].Actor != "maintainer" || result.Closed[0].Decision != "superseded by the refactor in #12" {
		t.Fatalf("closed = %+v", result.Closed)
	}
	if len(audited) != 1 || audited[0].Number != 471 {
		t.Fatalf("closed audit = %+v, want one event for #471", audited)
	}
	if got := strings.Join(rec.patched[471], ","); got != string(IssueStateReasonCompleted) {
		t.Fatalf("patched state_reason = %v, want completed", rec.patched[471])
	}
	removed := strings.Join(rec.removed[471], ",")
	for _, want := range []string{"needs-human", NeedsDecisionStageLabel} {
		if !strings.Contains(removed, want) {
			t.Errorf("removed = %v, want %s off", rec.removed[471], want)
		}
	}
	if strings.Contains(removed, "hold") {
		t.Fatalf("hold must never be removed, got %v", rec.removed[471])
	}
	var acks int
	for _, body := range rec.posted[471] {
		if strings.Contains(body, "Closed as completed: @maintainer closed it with `/hive close`") {
			acks++
			if !strings.Contains(body, "superseded by the refactor in #12") || !strings.Contains(body, "`hold` label is left exactly as it was") {
				t.Errorf("ack = %q, want the note and the hold caveat", body)
			}
		}
	}
	if acks != 1 {
		t.Fatalf("want exactly one acknowledgement, got %v", rec.posted[471])
	}
}

// `/hive hold` on a parked issue applies the hive's hold label and changes
// nothing else: the park stays, no label comes off, one reply.
func TestSweepIssueUnparkCommandsHoldParkedIssue(t *testing.T) {
	issue := parkedIssue(472, humanComment(52, "maintainer", "/hive hold until the audit is done"))
	issue.Labels = []wireLabel{{Name: "needs-human"}, {Name: NeedsDecisionStageLabel}, {Name: "kind/bug"}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.Unparked) != 0 || len(result.Closed) != 0 {
		t.Fatalf("/hive hold holds, it does not un-park or close: %+v", result)
	}
	if result.Replies != 1 {
		t.Fatalf("replies = %d, want the one hold reply", result.Replies)
	}
	if added := strings.Join(rec.added[472], ","); added != "hold" {
		t.Fatalf("added = %v, want the hold label", rec.added[472])
	}
	if len(rec.removed[472]) != 0 || len(rec.patched[472]) != 0 {
		t.Fatalf("a hold changes nothing else: removed=%v patched=%v", rec.removed[472], rec.patched[472])
	}
	var holdReply string
	for _, body := range rec.posted[472] {
		if strings.Contains(body, unparkReplyMarkerPrefix+"52 -->") {
			holdReply = body
		}
	}
	if holdReply == "" {
		t.Fatalf("no hold reply among %v", rec.posted[472])
	}
	for _, want := range []string{"Held: @maintainer", "until the audit is done", "`hold` is applied", "left exactly as they were"} {
		if !strings.Contains(holdReply, want) {
			t.Fatalf("hold reply missing %q:\n%s", want, holdReply)
		}
	}

	// Second sweep: the reply marker makes the command answered; the hold
	// is not applied twice and no second hold reply is posted (a fresh
	// notice may be, the issue's comment list moved under it).
	issue.Comments = append(issue.Comments, unparkWireComment{ID: 9002, Body: holdReply, User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkNow(), UpdatedAt: unparkNow()})
	server2, rec2 := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	c2 := newTestClient(t, server2, "org", []string{"repo"})
	result2, err := c2.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if result2.Replies != 0 || len(rec2.added[472]) != 0 {
		t.Fatalf("second sweep repeated the hold: %+v added=%v", result2, rec2.added[472])
	}
	for _, body := range rec2.posted[472] {
		if strings.Contains(body, "Held: @maintainer") {
			t.Fatalf("second sweep repeated the hold reply: %s", body)
		}
	}
}

// `/hive hold` on an issue that is not parked is the override the hive
// advertises when it takes an engineering decision itself: the hold label
// goes on there too.
func TestSweepIssueUnparkCommandsHoldOnNotParkedIssue(t *testing.T) {
	issue := parkedIssue(473, humanComment(53, "maintainer", "/hive hold"))
	issue.CommentCount = 1
	issue.Labels = []wireLabel{{Name: "kind/bug"}, {Name: stagelabels.Actionable.Label()}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if result.Replies != 1 || len(result.Unparked) != 0 || len(result.Closed) != 0 {
		t.Fatalf("result = %+v, want one hold reply and nothing else", result)
	}
	if added := strings.Join(rec.added[473], ","); added != "hold" {
		t.Fatalf("added = %v, want the hold label", rec.added[473])
	}
	if len(rec.removed[473]) != 0 || len(rec.patched[473]) != 0 {
		t.Fatalf("a hold changes nothing else: removed=%v patched=%v", rec.removed[473], rec.patched[473])
	}
}

// A drive-by comment without write access holds nothing.
func TestSweepIssueUnparkCommandsHoldGates(t *testing.T) {
	issue := parkedIssue(474, humanComment(54, "drive-by", "/hive hold"))
	issue.CommentCount = 1
	issue.Labels = []wireLabel{{Name: "kind/bug"}, {Name: stagelabels.Actionable.Label()}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"drive-by": "read"})
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if result.Replies != 0 || len(result.Unparked) != 0 || len(result.Closed) != 0 {
		t.Fatalf("nothing should act: %+v", result)
	}
	if len(rec.added[474]) != 0 || len(rec.removed[474]) != 0 || len(rec.posted[474]) != 0 {
		t.Fatalf("no writes, got added=%v removed=%v posted=%v", rec.added[474], rec.removed[474], rec.posted[474])
	}
}

// `/hive hold` on a PR is answered before the merger-trust gate: a hold
// stops the lanes, it does not decide anything, so it works even on a hive
// that configured no TrustedMerger.
func TestSweepIssueUnparkCommandsPRHold(t *testing.T) {
	pr := hiveParkedPR(humanComment(4243, "clubanderson", "/hive hold waiting on legal"))
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"clubanderson": "admin"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if result.Replies != 1 || len(result.PRDecisions) != 0 {
		t.Fatalf("result = %+v, want one hold reply", result)
	}
	if added := strings.Join(rec.added[liveDecisionPR], ","); added != "hold" {
		t.Fatalf("added = %v, want the hold label", rec.added[liveDecisionPR])
	}
	if len(rec.removed[liveDecisionPR]) != 0 {
		t.Fatalf("a hold removes nothing, got %v", rec.removed[liveDecisionPR])
	}
	reply := rec.posted[liveDecisionPR][0]
	for _, want := range []string{unparkReplyMarkerPrefix + "4243 -->", "Held: @clubanderson", "waiting on legal"} {
		if !strings.Contains(reply, want) {
			t.Fatalf("hold reply missing %q:\n%s", want, reply)
		}
	}
}

// `/hive close` on a PR parked for a decision closes the pull request, on
// the same merger trust the other PR commands need.
func TestSweepIssueUnparkCommandsPRClose(t *testing.T) {
	pr := hiveParkedPR(humanComment(4244, "clubanderson", "/hive close superseded by #13000"))
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"clubanderson": "admin"})

	var audited []IssueUnparkEvent
	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		TrustedMerger: trustedMergerSet("clubanderson"),
		ClosedAudit:   func(ev IssueUnparkEvent) { audited = append(audited, ev) },
	})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.Closed) != 1 || result.Closed[0].Number != liveDecisionPR || result.Closed[0].Actor != "clubanderson" {
		t.Fatalf("closed = %+v", result.Closed)
	}
	if len(audited) != 1 || audited[0].Number != liveDecisionPR {
		t.Fatalf("closed audit = %+v", audited)
	}
	if len(rec.patched[liveDecisionPR]) != 1 {
		t.Fatalf("patched = %v, want the one close write", rec.patched[liveDecisionPR])
	}
	reply := rec.posted[liveDecisionPR][0]
	for _, want := range []string{unparkReplyMarkerPrefix + "4244 -->", "Closed: @clubanderson closed this pull request with `/hive close`", "superseded by #13000"} {
		if !strings.Contains(reply, want) {
			t.Fatalf("close reply missing %q:\n%s", want, reply)
		}
	}
}

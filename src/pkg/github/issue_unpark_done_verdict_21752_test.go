package github

import (
	"context"
	"strings"
	"testing"
	"time"
)

// An accepted `/hive decision` that sends a parked issue back to work also
// takes off the hive's done-verdict labels, which the contributor queue skips
// (hivecommons/hive#21752).
func TestSweepIssueUnparkDecisionClearsDoneVerdictLabels(t *testing.T) {
	issue := parkedIssue(31, humanComment(310, "maintainer", "/hive decision it still fails, so keep working on the redirect"))
	issue.Labels = append(issue.Labels, wireLabel{Name: AlreadyDoneLabel}, wireLabel{Name: LikelyDoneLabel})
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.Unparked) != 1 {
		t.Fatalf("expected issue 31 un-parked, got %+v", result.Unparked)
	}
	removed := rec.removed[31]
	for _, want := range []string{AlreadyDoneLabel, LikelyDoneLabel} {
		if !labelPresent(removed, want) {
			t.Fatalf("expected %s removed, got %v", want, removed)
		}
	}
	if labelPresent(removed, "hold") {
		t.Fatalf("hold must never be removed, got %v", removed)
	}
	// Without this the claim pass adds likely-done straight back.
	if !labelPresent(rec.added[31], VerifiedOpenLabel) {
		t.Fatalf("expected %s added, got %v", VerifiedOpenLabel, rec.added[31])
	}
}

func TestSweepLabelDrivenDecisionRecordsVerifiedOpen(t *testing.T) {
	issue := laIssue(35, "needs-decision", LikelyDoneLabel)
	issue.Comments = []unparkWireComment{humanComment(350, laWriter, "/hive decision keep working on the redirect")}
	c, rec := laServer(t, []unparkWireIssue{issue})
	rec.timelines[35] = []unparkWireTimelineEvent{
		labeledAt(1, laHive, "needs-decision", laBase),
		labeledAt(2, laHive, LikelyDoneLabel, laBase.Add(time.Minute)),
	}
	laSweep(t, c, true, laPolicyFn(laPolicy(), true))
	if !labelPresent(rec.removed[35], LikelyDoneLabel) || !labelPresent(rec.added[35], VerifiedOpenLabel) {
		t.Fatalf("removed = %v, added = %v", rec.removed[35], rec.added[35])
	}
}

// On a label-driven repo a done label a person applied stays, like a park
// label.
func TestSweepLabelDrivenDecisionKeepsPersonsDoneVerdictLabel(t *testing.T) {
	issue := laIssue(36, "needs-decision", AlreadyDoneLabel)
	issue.Comments = []unparkWireComment{humanComment(360, laWriter, "/hive decision keep working on the redirect")}
	c, rec := laServer(t, []unparkWireIssue{issue})
	rec.timelines[36] = []unparkWireTimelineEvent{
		labeledAt(1, laHive, "needs-decision", laBase),
		labeledAt(2, laWriter, AlreadyDoneLabel, laBase.Add(time.Minute)),
	}
	laSweep(t, c, true, laPolicyFn(laPolicy(), true))
	if labelPresent(rec.removed[36], AlreadyDoneLabel) {
		t.Fatalf("a person's label must be kept, removed = %v", rec.removed[36])
	}
	if len(rec.posted[36]) != 1 || !strings.Contains(rec.posted[36][0], "Left in place: `"+AlreadyDoneLabel+"`") {
		t.Fatalf("reply must list the kept label, got %v", rec.posted[36])
	}
}

// A complete verdict older than an accepted command must not close the issue
// now that it carries hive/verified-open. The hive's acceptance reply is the
// record, so a prose `Decision:` counts too.
func TestVerifyCloseIgnoresVerdictBeforeAcceptedDecision(t *testing.T) {
	c, _ := laServer(t, nil)
	verdict := IssueEvent{Event: "commented", Actor: laHive, Body: "<!-- hive:verification verdict=complete prs=19172 -->"}
	marker := unparkReplyMarkerPrefix + "1 -->\n"
	for name, reply := range map[string]string{
		"sweep":        renderUnparkAcceptedReplyKeeping(laWriter, "keep working", nil, false, unparkNeedsHumanOutcome{}),
		"label-driven": renderUnparkLabelDrivenAcceptedReply(laWriter, "keep working", nil, nil, "", nil, false),
		// A decision on an issue whose park the hive lifted (#23115).
		"lifted-decision": renderLiftedParkDecisionReply(laWriter, "keep working", ""),
	} {
		events := []IssueEvent{
			verdict,
			{Event: "commented", Actor: laWriter, Body: "Decision: keep working on the redirect"},
			{Event: "commented", Actor: laHive, ActorIsBot: true, Body: marker + reply},
		}
		var f verifyCloseFacts
		c.verifyCloseTimelineFacts(events, "org/repo", &f)
		if !f.NoVerdict || len(f.PRs) != 0 {
			t.Fatalf("%s: expected the earlier verdict dropped, got %+v", name, f)
		}
		f = verifyCloseFacts{}
		c.verifyCloseTimelineFacts(append(events, verdict), "org/repo", &f)
		if f.NoVerdict || f.LatestVerdict != VerificationVerdictComplete || len(f.PRs) != 1 {
			t.Fatalf("%s: expected the later verdict to count, got %+v", name, f)
		}
	}
}

// A command the hive did not accept, a pasted acceptance reply, and the hive's
// other replies leave the verdict standing.
func TestVerifyCloseKeepsVerdictWithoutAcceptance(t *testing.T) {
	c, _ := laServer(t, nil)
	marker := unparkReplyMarkerPrefix + "1 -->\n"
	accepted := marker + renderUnparkAcceptedReplyKeeping(laReader, "keep working", nil, false, unparkNeedsHumanOutcome{})
	for name, ev := range map[string]IssueEvent{
		"unauthorized command": {Actor: laReader, Body: "/hive decision keep working"},
		"unauthorized approve": {Actor: laReader, Body: "/hive approve"},
		"pasted reply":         {Actor: laReader, Body: accepted},
		"label-driven refusal": {Actor: laHive, Body: marker + renderUnparkLabelDrivenReply(nil)},
		"prose hint":           {Actor: laHive, Body: marker + unparkProseHintReply},
	} {
		ev.Event = "commented"
		var f verifyCloseFacts
		c.verifyCloseTimelineFacts([]IssueEvent{
			{Event: "commented", Actor: laHive, Body: "<!-- hive:verification verdict=complete prs=19172 -->"},
			ev,
		}, "org/repo", &f)
		if f.NoVerdict || len(f.PRs) != 1 {
			t.Fatalf("%s: expected the verdict kept, got %+v", name, f)
		}
	}
}

func TestSweepLabelDrivenDecisionClearsDoneVerdictLabels(t *testing.T) {
	issue := laIssue(32, "needs-decision", AlreadyDoneLabel)
	issue.Comments = []unparkWireComment{humanComment(320, laWriter, "/hive decision keep working on the redirect")}
	c, rec := laServer(t, []unparkWireIssue{issue})
	rec.timelines[32] = []unparkWireTimelineEvent{
		labeledAt(1, laHive, "needs-decision", laBase),
		labeledAt(2, laHive, AlreadyDoneLabel, laBase.Add(time.Minute)),
	}
	result := laSweep(t, c, true, laPolicyFn(laPolicy(), true))
	if len(result.Unparked) != 1 {
		t.Fatalf("expected un-park, got %+v", result.Unparked)
	}
	if got := strings.Join(rec.removed[32], ","); got != "needs-decision,"+AlreadyDoneLabel {
		t.Fatalf("removed = %q, want needs-decision and %s", got, AlreadyDoneLabel)
	}
	if len(rec.posted[32]) != 1 || !strings.Contains(rec.posted[32][0], "`"+AlreadyDoneLabel+"`") {
		t.Fatalf("reply must list %s among the removed labels, got %v", AlreadyDoneLabel, rec.posted[32])
	}
}

// A custom hub.contribute_already_done_label comes off on both unpark paths.
func TestSweepIssueUnparkDecisionClearsConfiguredAlreadyDoneLabel(t *testing.T) {
	const custom = "triage/done"
	issue := parkedIssue(33, humanComment(330, "maintainer", "/hive decision keep working on the redirect"))
	issue.Labels = append(issue.Labels, wireLabel{Name: custom})
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetAlreadyDoneLabelFunc(func() string { return custom })

	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if !labelPresent(rec.removed[33], custom) {
		t.Fatalf("expected %s removed, got %v", custom, rec.removed[33])
	}
}

func TestSweepLabelDrivenDecisionClearsConfiguredAlreadyDoneLabel(t *testing.T) {
	const custom = "triage-done"
	issue := laIssue(34, "needs-decision", custom)
	issue.Comments = []unparkWireComment{humanComment(340, laWriter, "/hive decision keep working on the redirect")}
	c, rec := laServer(t, []unparkWireIssue{issue})
	c.SetAlreadyDoneLabelFunc(func() string { return custom })
	rec.timelines[34] = []unparkWireTimelineEvent{
		labeledAt(1, laHive, "needs-decision", laBase),
		labeledAt(2, laHive, custom, laBase.Add(time.Minute)),
	}
	laSweep(t, c, true, laPolicyFn(laPolicy(), true))
	if got := strings.Join(rec.removed[34], ","); got != "needs-decision,"+custom {
		t.Fatalf("removed = %q, want needs-decision and %s", got, custom)
	}
}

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

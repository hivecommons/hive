package github

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func noWorkTestLabels(issue unparkWireIssue) []string {
	labels := make([]string, 0, len(issue.Labels))
	for _, label := range issue.Labels {
		labels = append(labels, label.Name)
	}
	return labels
}

func TestNoWorkDecisionKeepsIssueOpenAndOutOfContributorWork(t *testing.T) {
	issue := parkedIssue(217460, humanComment(21, "maintainer", "/hive decision no-work The owner will close the RFC."))
	issue.State = "open"
	issue.Labels = []wireLabel{{Name: issueNeedsHumanLabel}, {Name: NeedsDecisionStageLabel}, {Name: HumanAckLabel}, {Name: "kind/feature"}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	rec.liveListing, rec.postAuthor = true, "hive[bot]"
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetAppBotLogin("hive[bot]")

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Unparked) != 0 {
		t.Fatalf("no-work decision must not un-park the issue: %+v", result.Unparked)
	}
	got := rec.snapshot(issue.Number)
	labels := noWorkTestLabels(got)
	if got.State != "open" || !labelPresent(labels, "hold/no-agent-work") {
		t.Fatalf("issue must remain open with the no-work hold: state=%q labels=%v", got.State, labels)
	}
	for _, unwanted := range []string{HumanAckLabel, issueNeedsHumanLabel, NeedsDecisionStageLabel, stagelabels.Actionable.Label()} {
		if labelPresent(labels, unwanted) {
			t.Errorf("no-work decision left %q: %v", unwanted, labels)
		}
	}
	if !strings.Contains(strings.Join(rec.posted[issue.Number], "\n"), "The owner will close the RFC.") {
		t.Fatalf("reply must record the decision and its rationale: %v", rec.posted[issue.Number])
	}
	if gate := IssueAssignLabelGate(labels, "", nil, nil, ""); !gate.Held {
		t.Fatalf("live contributor assignment gate must reject the no-work hold: %+v", gate)
	}

	if err := c.StageFacts().ClaimReleased(context.Background(), c.IssueStageRef("org/repo", issue.Number), "worker"); err != nil {
		t.Fatal(err)
	}
	labels = noWorkTestLabels(rec.snapshot(issue.Number))
	if labelPresent(labels, stagelabels.Actionable.Label()) || !labelPresent(labels, "hold/no-agent-work") {
		t.Fatalf("a later claim release must not re-stage held work as actionable: %v", labels)
	}
}

func TestNoWorkDecisionRetriesReplyAfterParkingLabelsAreGone(t *testing.T) {
	issue := parkedIssue(217461, humanComment(22, "maintainer", "/hive decision no-work This is a human-only action."))
	issue.Labels = []wireLabel{{Name: NeedsDecisionStageLabel}, {Name: HumanAckLabel}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	rec.liveListing, rec.postAuthor, rec.failReplies = true, "hive[bot]", 1
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetAppBotLogin("hive[bot]")
	opts := IssueUnparkSweepOptions{}

	if _, err := c.SweepIssueUnparkCommands(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	labels := noWorkTestLabels(rec.snapshot(issue.Number))
	if !labelPresent(labels, "hold/no-agent-work") || hasIssueParkingLabel(labels) {
		t.Fatalf("first pass must leave only the durable hold for retry, got %v", labels)
	}
	for i := 0; i < 2; i++ {
		if _, err := c.SweepIssueUnparkCommands(context.Background(), opts); err != nil {
			t.Fatal(err)
		}
	}
	replies := 0
	for _, body := range rec.posted[issue.Number] {
		if strings.Contains(body, unparkReplyMarkerPrefix+"22 -->") {
			replies++
			if !strings.Contains(body, "human-only action") {
				t.Fatalf("retry lost the decision rationale: %q", body)
			}
		}
	}
	if replies != 1 {
		t.Fatalf("want exactly one eventual command reply, got %d: %v", replies, rec.posted[issue.Number])
	}
}

func TestNoWorkDecisionRequiresAnEligibleMaintainerAndRationale(t *testing.T) {
	edited := humanComment(31, "maintainer", "/hive decision no-work owner action")
	edited.CreatedAt = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	cases := []struct {
		name        string
		comment     unparkWireComment
		permissions map[string]string
		wantHint    bool
	}{
		{"reader", humanComment(30, "reader", "/hive decision no-work owner action"), map[string]string{"reader": "read"}, false},
		{"edited", edited, map[string]string{"maintainer": "write"}, false},
		{"bot", humanComment(32, "other[bot]", "/hive decision no-work owner action"), map[string]string{"other[bot]": "admin"}, false},
		{"missing rationale", humanComment(33, "maintainer", "/hive decision no-work"), map[string]string{"maintainer": "write"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issue := parkedIssue(217462, tc.comment)
			server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, tc.permissions)
			c := newTestClient(t, server, "org", []string{"repo"})
			if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
				t.Fatal(err)
			}
			if len(rec.added[issue.Number]) != 0 || len(rec.removed[issue.Number]) != 0 {
				t.Fatalf("ineligible or incomplete command changed labels: added=%v removed=%v", rec.added[issue.Number], rec.removed[issue.Number])
			}
			replied := strings.Contains(strings.Join(rec.posted[issue.Number], "\n"), unparkReplyMarkerPrefix)
			if replied != tc.wantHint {
				t.Fatalf("command reply=%t, want %t: %v", replied, tc.wantHint, rec.posted[issue.Number])
			}
		})
	}
}

func TestNoWorkDecisionRespectsLabelDrivenOwnership(t *testing.T) {
	for _, policyEnabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "without-label-approval", true: "with-label-approval"}[policyEnabled], func(t *testing.T) {
			issue := laIssue(217463, "needs-human", NeedsDecisionStageLabel, "triage/accepted")
			issue.Comments = []unparkWireComment{humanComment(41, laWriter, "/hive decision no-work The owner will close it.")}
			c, rec := laServer(t, []unparkWireIssue{issue})
			rec.timelines[issue.Number] = []unparkWireTimelineEvent{labeledAt(1, laWriter, "triage/accepted", laBase)}
			result := laSweep(t, c, true, laPolicyFn(laPolicy(), policyEnabled))
			if len(result.Unparked) != 0 || len(rec.added[issue.Number]) != 0 || len(rec.removed[issue.Number]) != 0 {
				t.Fatalf("label-driven decision must leave owned labels alone: result=%+v added=%v removed=%v", result, rec.added[issue.Number], rec.removed[issue.Number])
			}
			reply := strings.Join(rec.posted[issue.Number], "\n")
			if !strings.Contains(reply, "label-driven") || !strings.Contains(reply, "hold/no-agent-work") || !strings.Contains(reply, HumanAckLabel) {
				t.Fatalf("expected manual no-work label guidance, got %q", reply)
			}
		})
	}
}

func TestNoWorkHoldRequiresExplicitRemovalBeforeOtherDirections(t *testing.T) {
	issue := parkedIssue(217464, humanComment(42, "maintainer", "/hive decision proceed with code changes"))
	issue.Labels = []wireLabel{{Name: "hold/no-agent-work"}, {Name: issueNeedsHumanLabel}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})
	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(rec.added[issue.Number]) != 0 || len(rec.removed[issue.Number]) != 0 {
		t.Fatalf("a new direction must not silently release the hold: added=%v removed=%v", rec.added[issue.Number], rec.removed[issue.Number])
	}
	reply := strings.Join(rec.posted[issue.Number], "\n")
	if !strings.Contains(reply, "remove") || !strings.Contains(reply, "hold/no-agent-work") {
		t.Fatalf("reply must explain how to release the hold: %q", reply)
	}
	if _, err := c.RecordOperatorIssueDecision(context.Background(), "org/repo", issue.Number, "maintainer", "proceed"); !errors.Is(err, ErrIssueNoWorkHeld) {
		t.Fatalf("dashboard direction on held issue: %v", err)
	}
	if _, err := c.RecordOperatorIssueModelReply(context.Background(), "org/repo", issue.Number, "maintainer", "approve", "", nil); !errors.Is(err, ErrIssueNoWorkHeld) {
		t.Fatalf("dashboard workflow reply on held issue: %v", err)
	}
}

func TestRemovingNoWorkHoldAllowsReconsideration(t *testing.T) {
	issue := parkedIssue(217468, humanComment(45, "maintainer", "/hive decision no-work Owner action."))
	issue.State = "open"
	issue.Labels = []wireLabel{{Name: issueNeedsHumanLabel}, {Name: NeedsDecisionStageLabel}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	rec.liveListing, rec.postAuthor = true, "hive[bot]"
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetAppBotLogin("hive[bot]")
	ctx := context.Background()

	if _, err := c.SweepIssueUnparkCommands(ctx, IssueUnparkSweepOptions{}); err != nil {
		t.Fatal(err)
	}
	if gate := IssueAssignLabelGate(noWorkTestLabels(rec.snapshot(issue.Number)), "", nil, nil, ""); !gate.Held {
		t.Fatalf("no-work decision must hold the issue before release: %+v", gate)
	}
	if err := c.removeIssueLabel(ctx, "org", "repo", issue.Number, NoAgentWorkHoldLabel); err != nil {
		t.Fatal(err)
	}
	if err := c.StageFacts().ClaimReleased(ctx, c.IssueStageRef("org/repo", issue.Number), "worker"); err != nil {
		t.Fatal(err)
	}
	labels := noWorkTestLabels(rec.snapshot(issue.Number))
	if gate := IssueAssignLabelGate(labels, "", nil, nil, ""); gate.Held || gate.Reason != "" {
		t.Fatalf("removing the hold must permit normal assignment: %+v", gate)
	}
	if !labelPresent(labels, stagelabels.Actionable.Label()) {
		t.Fatalf("released issue must be reconsidered as actionable: %v", labels)
	}
}

func TestNoWorkDecisionPreservesAnExistingHumanHold(t *testing.T) {
	issue := parkedIssue(217466, humanComment(43, "maintainer", "/hive decision no-work Owner will close."))
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})
	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatal(err)
	}
	labels := noWorkTestLabels(rec.snapshot(issue.Number))
	if !labelPresent(labels, "hold") || !labelPresent(labels, "hold/no-agent-work") {
		t.Fatalf("both the human hold and no-work hold must remain: %v", labels)
	}
	if labelPresent(rec.removed[issue.Number], "hold") {
		t.Fatalf("human-owned hold was removed: %v", rec.removed[issue.Number])
	}
}

func TestIssueNoWorkFormWinsOverAWorkflowDecisionVerb(t *testing.T) {
	issue := parkedIssue(217467, humanComment(44, "maintainer", "/hive decision no-work Owner action."))
	server, _ := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})
	comments, err := c.listIssueComments(context.Background(), "org", "repo", issue.Number)
	if err != nil {
		t.Fatal(err)
	}
	_, cmd, err := c.eligibleUnparkCommand(context.Background(), "org", "repo", comments, nil, time.Now().Add(-time.Hour), false, []string{"decision"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if reason, ok := cmd.noWorkReason(); !ok || reason != "Owner action." {
		t.Fatalf("issue no-work command was interpreted as a model verb: %+v", cmd)
	}
	_, cmd, err = c.eligibleUnparkCommand(context.Background(), "org", "repo", comments, nil, time.Now().Add(-time.Hour), false, []string{"decision"}, false)
	if err != nil || cmd.Kind != unparkCommandModelReply {
		t.Fatalf("PR-side parsing must still prefer the model verb: cmd=%+v err=%v", cmd, err)
	}
}

func TestDashboardNoWorkTextCannotAccidentallyUnpark(t *testing.T) {
	issue := parkedIssue(217465)
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, nil)
	c := newTestClient(t, server, "org", []string{"repo"})
	if _, err := c.RecordOperatorIssueDecision(context.Background(), "org/repo", issue.Number, "maintainer", "no-work The owner will close it."); err == nil {
		t.Fatal("dashboard directions must not silently turn the no-work form into approval")
	}
	if len(rec.added[issue.Number])+len(rec.removed[issue.Number])+len(rec.posted[issue.Number]) != 0 {
		t.Fatalf("refused dashboard direction changed the issue: added=%v removed=%v posted=%v", rec.added[issue.Number], rec.removed[issue.Number], rec.posted[issue.Number])
	}
}

func TestNoWorkDecisionOnPullRequestRemainsAChangeRequest(t *testing.T) {
	text := "no-work Explain why this PR should not be changed."
	c, rec := newUnparkPRClient(t, []unparkWireIssue{hiveParkedPR(humanComment(51, "maintainer", "/hive decision "+text))}, map[string]string{"maintainer": "write"})
	store := review.NewHumanChangeRequests("")
	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		HumanChangeRequests: store,
		TrustedMerger:       trustedMergerSet("maintainer"),
	})
	if err != nil {
		t.Fatal(err)
	}
	req, ok := store.For("org/repo", liveDecisionPR, liveDecisionHead)
	if len(result.PRDecisions) != 1 || !ok || req.Body != text {
		t.Fatalf("PR decision changed meaning: result=%+v request=%+v ok=%t", result, req, ok)
	}
	if labelPresent(rec.added[liveDecisionPR], "hold/no-agent-work") {
		t.Fatalf("issue-only hold was added to a PR: %v", rec.added[liveDecisionPR])
	}
}

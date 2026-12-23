package github

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// dedupeTrackerTestBody is the dedupe agent's action-required checklist shape:
// the marker, the verdict line, and more than one task line.
const dedupeTrackerTestBody = "<!-- hive:dedupe-checklist repo=o/r -->\n" +
	"Decision required: yes\n\n" +
	"- [ ] #1 close as superseded by #4\n" +
	"- [ ] #2 close as superseded by #5\n" +
	"- [ ] PR #3 add `Fixes #6` to its body\n"

// A dedupe tracker (agent/dedupe + the exact `[dedupe] triage:` opener + a
// multi-item checklist body) is filed as a standing tracker, never parked on
// a person: no needs-decision, no needs-human, the advisory tracker label, and
// it derives no stage (not 045).
func TestIssueCreateLabels_DedupeTrackerFiledAsTracker(t *testing.T) {
	c := &Client{}
	title := dedupeTrackerTitlePrefix + " duplicate and overlapping open issues/PRs to consolidate"
	labels, _, d := c.issueCreateLabels(context.Background(), IssueRequest{
		Repo: "o/r", Title: title, Body: dedupeTrackerTestBody,
		Labels: []string{"agent/dedupe"}, Agent: "dedupe", NeedsDecision: true,
	}, dedupeTrackerTestBody)
	if d.Active {
		t.Fatalf("dedupe tracker took a decision downgrade: %+v", d)
	}
	if hasLabelFold(labels, NeedsDecisionStageLabel) || hasLabelFold(labels, c.needsDecisionLabel()) {
		t.Errorf("dedupe tracker still carries a decision park: %v", labels)
	}
	if hasIssueNeedsHumanLabel(labels) {
		t.Errorf("dedupe tracker carries needs-human: %v", labels)
	}
	if !hasLabelFold(labels, dedupeAdvisoryLabelName) {
		t.Errorf("dedupe tracker missing the %s tracker label: %v", dedupeAdvisoryLabelName, labels)
	}

	derived := derivableIssueStage(t, title, labels)
	if derived != stagelabels.Excluded {
		t.Errorf("dedupe tracker derives stage %v, want the excluded stage (a tracker is not work)", derived)
	}
}

// A dedupe item under the same title and lane that carries ONE task line is a
// single actionable change, not a rolling tracker: it must classify normally
// and keep the decision park it asked for, so a real fix tracked by dedupe is
// not buried.
func TestIssueCreateLabels_DedupeSingleFixNotBuried(t *testing.T) {
	c := &Client{}
	// Deterministic parking: none of this change's logic reads the decision
	// policy, and "escalate" keeps a written --needs-decision park in place.
	c.SetAgentIssueDecisionPolicy("escalate")
	body := "<!-- hive:dedupe-checklist repo=o/r -->\nDecision required: yes\n\n- [ ] #12 close as superseded by #34\n"
	title := dedupeTrackerTitlePrefix + " duplicate and overlapping open issues/PRs to consolidate"
	labels, _, _ := c.issueCreateLabels(context.Background(), IssueRequest{
		Repo: "o/r", Title: title, Body: body,
		Labels: []string{"agent/dedupe"}, Agent: "dedupe", NeedsDecision: true,
	}, body)
	if hasLabelFold(labels, dedupeAdvisoryLabelName) {
		t.Errorf("single actionable dedupe item was buried as a tracker: %v", labels)
	}
	if !hasLabelFold(labels, c.needsDecisionLabel()) {
		t.Errorf("single actionable dedupe item lost its requested decision park: %v", labels)
	}
}

// A workflow-failure / startup-patrol alert filed by scanner, operations or
// ci-maintainer is filed at stage/010-actionable in the operations lane, never
// stage/045-needs-decision.
func TestIssueCreateLabels_WorkflowFailureFiledActionableOperations(t *testing.T) {
	for _, tc := range []struct {
		title string
		agent string
	}{
		{"Workflow failure: docker.yml on main", "operations"},
		{"Startup Failure Patrol: nightly", "scanner"},
		{"[ci-maintainer] Workflow failure: coverage-hourly.yml", "ci-maintainer"},
	} {
		t.Run(tc.title, func(t *testing.T) {
			c := &Client{}
			labels, _, _ := c.issueCreateLabels(context.Background(), IssueRequest{
				Repo: "o/r", Title: tc.title, Body: "the workflow failed",
				Labels: []string{"agent/" + tc.agent}, Agent: tc.agent, NeedsDecision: true,
			}, "the workflow failed")
			if hasLabelFold(labels, c.needsDecisionLabel()) || hasIssueNeedsHumanLabel(labels) {
				t.Errorf("operations alert still carries a park label: %v", labels)
			}
			if !hasLabelFold(labels, stagelabels.Actionable.Label()) {
				t.Errorf("operations alert missing %s: %v", stagelabels.Actionable.Label(), labels)
			}
			if !hasLabelFold(labels, operationsLaneLabelName) {
				t.Errorf("operations alert missing the %s lane: %v", operationsLaneLabelName, labels)
			}
			if got := derivableIssueStage(t, tc.title, labels); got != stagelabels.Actionable {
				t.Errorf("operations alert derives stage %v, want actionable", got)
			}
		})
	}
}

// The operations-alert classification survives a later needs-human park: the
// alert stays 010-actionable and never transitions to 045.
func TestOperationalAlertSuppressesLaterNeedsDecisionPark(t *testing.T) {
	title := "Workflow failure: docker.yml on main"
	labels := []string{"agent/operations", operationNeedsHumanForTest}
	// The enumeration filters a needs-human issue out of the actionable set;
	// the deriver still returns 010 for the operations alert.
	got := derivableIssueStageWithBucket(t, title, labels, "filtered", operationNeedsHumanForTest)
	if got != stagelabels.Actionable {
		t.Errorf("parked operations alert derives %v, want actionable (010)", got)
	}
}

// A dedupe tracker that later wears needs-human stays a standing tracker:
// bucket hive_advisory, the excluded stage, never 045.
func TestDedupeTrackerSuppressesLaterNeedsHumanPark(t *testing.T) {
	title := dedupeTrackerTitlePrefix + " duplicate and overlapping open issues/PRs to consolidate"
	labels := []string{"agent/dedupe", dedupeAdvisoryLabelName, operationNeedsHumanForTest}
	got := derivableIssueStageWithBucket(t, title, labels, "filtered", operationNeedsHumanForTest)
	if got == stagelabels.IssueNeedsDecision {
		t.Fatalf("dedupe tracker derived 045: %v", got)
	}
	if got != stagelabels.Excluded {
		t.Errorf("dedupe tracker derives %v, want the excluded stage", got)
	}
}

// A workflow-failure title from a lane outside the operations family keeps
// its old classification: this change touches only the two known noise
// classes.
func TestIssueCreateLabels_NonOperatingLaneWorkflowTitleUnchanged(t *testing.T) {
	c := &Client{}
	labels, _, _ := c.issueCreateLabels(context.Background(), IssueRequest{
		Repo: "o/r", Title: "Workflow failure: docker.yml on main", Body: "x",
		Labels: []string{"agent/architect"}, Agent: "architect", NeedsDecision: true,
	}, "x")
	if !hasLabelFold(labels, c.needsDecisionLabel()) {
		t.Errorf("a non-operations lane's workflow title lost its requested park: %v", labels)
	}
}

// operationNeedsHumanForTest is the default needs-human label, spelled once.
const operationNeedsHumanForTest = "needs-human"

// derivableIssueStage derives the stage an enumerated issue would settle at,
// from the issue's title and labels alone.
func derivableIssueStage(t *testing.T, title string, labels []string) stagelabels.Stage {
	t.Helper()
	return derivableIssueStageWithBucket(t, title, labels, "", "")
}

func derivableIssueStageWithBucket(t *testing.T, title string, labels []string, bucket, reason string) stagelabels.Stage {
	t.Helper()
	in := IssueStageInput{Repo: "o/r", Number: 1, Title: title, Labels: labels, Bucket: bucket, Reason: reason, AuthorTrusted: true}
	return stageengine.DeriveIssue(issueFactsFrom(in, nil)).Stage
}

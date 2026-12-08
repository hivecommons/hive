package github

import (
	"context"
	"strings"
	"testing"
)

// A hive-filed issue whose Summary block asks a maintainer or owner to
// decide, confirm or accept is created parked, as if --needs-decision had
// been passed, so it never starts in the contributor queue
// (hivecommons/hive#21747).
func TestIssueRequestWatcher_SummaryDecisionAskParksWithoutFlag(t *testing.T) {
	for _, need := range []string{
		"The artwork owner confirms Common may ship these logos.",
		"A maintainer accepts the shared recipe set design.",
		"A maintainer decides which recipe layout wins.",
	} {
		t.Run(need, func(t *testing.T) {
			body := "**Summary:** Ship the logos.\n\n**What I need from you:** " + need + "\n\n---\n\n### Evidence\nsee plan"
			labels := runNeedsDecisionCreate(t, needsDecisionFilter{label: "owner-call"}, IssueRequest{
				Repo: "o/r", Title: "[architect] Ship logos", Body: body,
				Labels: []string{"agent/architect"}, Agent: "architect",
			})
			if !hasLabelFold(labels, "owner-call") {
				t.Errorf("Summary decision ask not parked on the configured label; create labels = %v", labels)
			}
		})
	}
}

// An explicitly configured "resolve" policy lifts a park that comes only
// from the Summary wording: with no --needs-decision and no risk category,
// the issue stays out of the decision park (hivecommons/hive#22304).
func TestIssueRequestWatcher_SummaryDecisionAskHeuristicOnlyDowngradedByResolve(t *testing.T) {
	body := "**Summary:** Ship the recipes.\n\n**What I need from you:** A maintainer should confirm the direction before work starts.\n\n---\n\n### Evidence\nsee the plan"
	labels := runNeedsDecisionCreateWithPolicy(t, needsDecisionFilter{label: "owner-call"}, "resolve", IssueRequest{
		Repo: "o/r", Title: "[architect] Ship recipes", Body: body,
		Labels: []string{"agent/architect"}, Agent: "architect",
	})
	if hasLabelFold(labels, "owner-call") || hasLabelFold(labels, NeedsDecisionStageLabel) {
		t.Errorf("heuristic-only Summary park not lifted under resolve; create labels = %v", labels)
	}
}

// "escalate" and an unset policy keep the #21747 park for the same
// heuristic-only Summary ask.
func TestIssueRequestWatcher_SummaryDecisionAskHeuristicOnlyParksUnlessResolve(t *testing.T) {
	body := "**Summary:** Ship the recipes.\n\n**What I need from you:** A maintainer should confirm the direction before work starts.\n\n---\n\n### Evidence\nsee the plan"
	for _, policy := range []string{"escalate", ""} {
		t.Run("policy="+policy, func(t *testing.T) {
			labels := runNeedsDecisionCreateWithPolicy(t, needsDecisionFilter{label: "owner-call"}, policy, IssueRequest{
				Repo: "o/r", Title: "[architect] Ship recipes", Body: body,
				Labels: []string{"agent/architect"}, Agent: "architect",
			})
			if !hasLabelFold(labels, "owner-call") {
				t.Errorf("Summary decision ask not parked on the configured label; create labels = %v", labels)
			}
			if hasLabelFold(labels, "stage/010-actionable") {
				t.Errorf("Summary-derived park was downgraded; create labels = %v", labels)
			}
		})
	}
}

// Under "resolve" a heuristic-only Summary ask that names a risk category
// still parks.
func TestIssueRequestWatcher_SummaryDecisionAskRiskStillParksUnderResolve(t *testing.T) {
	body := "**Summary:** Rotate the deploy key.\n\n**What I need from you:** A maintainer must confirm the credential rotation.\n\nRisk: security\n\n---\n\n### Evidence\nsee the plan"
	labels := runNeedsDecisionCreateWithPolicy(t, needsDecisionFilter{label: "owner-call"}, "resolve", IssueRequest{
		Repo: "o/r", Title: "[architect] Rotate deploy key", Body: body,
		Labels: []string{"agent/architect"}, Agent: "architect",
	})
	if !hasLabelFold(labels, "owner-call") {
		t.Errorf("risk Summary decision ask not parked under resolve; create labels = %v", labels)
	}
}

// With --needs-decision the "resolve" policy does not downgrade a
// Summary-derived park: an explicit decision request still parks.
func TestIssueRequestWatcher_SummaryDecisionAskWithFlagNotDowngraded(t *testing.T) {
	body := "**Summary:** Ship the recipes.\n\n**What I need from you:** A maintainer accepts the shared recipe set design.\n\n---\n\n### Evidence\nsee the scope section of the plan"
	labels := runNeedsDecisionCreateWithPolicy(t, needsDecisionFilter{label: "owner-call"}, "resolve", IssueRequest{
		Repo: "o/r", Title: "[architect] Ship recipes", Body: body,
		Labels: []string{"agent/architect"}, Agent: "architect", NeedsDecision: true,
	})
	if !hasLabelFold(labels, "owner-call") {
		t.Errorf("Summary decision ask not parked on the configured label; create labels = %v", labels)
	}
	if hasLabelFold(labels, "stage/010-actionable") {
		t.Errorf("Summary-derived park was downgraded; create labels = %v", labels)
	}
}

// Ordinary "What I need from you" lines, and decision words outside the
// Summary block, leave the issue actionable.
func TestIssueRequestWatcher_SummaryNonDecisionAskStaysActionable(t *testing.T) {
	for _, body := range []string{
		"**Summary:** Fix X.\n\n**What I need from you:** Nothing.",
		"**Summary:** Fix X.\n\n**What I need from you:** Review the PR when it lands.",
		"**Summary:** Fix X.\n\n**What I need from you:** Nothing.\n\n---\n\nA maintainer decides later whether to backport.",
	} {
		labels := runNeedsDecisionCreate(t, needsDecisionFilter{label: "owner-call"}, IssueRequest{
			Repo: "o/r", Title: "[architect] Fix the parser", Body: body,
			Labels: []string{"agent/architect"}, Agent: "architect",
		})
		if hasLabelFold(labels, "owner-call") || hasLabelFold(labels, NeedsDecisionStageLabel) {
			t.Errorf("non-decision Summary parked; body %q, create labels = %v", body, labels)
		}
	}
}

func TestSummaryAsksMaintainerDecision(t *testing.T) {
	cases := map[string]bool{
		"**What I need from you:** A maintainer decides between A and B.":  true,
		"What I need from you: the repo owner to confirm the license.":     true,
		"**What I need from you:**\n\nMaintainers accept the design.":      true,
		"**What I need from you:** nothing":                                false,
		"**What I need from you:** review the PR":                          false,
		"**What I need from you:** decide nothing; the fix is mechanical.": false,
		"A maintainer decides between A and B.":                            false,
	}
	for body, want := range cases {
		if got := summaryAsksMaintainerDecision(body); got != want {
			t.Errorf("summaryAsksMaintainerDecision(%q) = %v, want %v", body, got, want)
		}
	}
}

// A Summary park lifted by "resolve" is recorded like any downgrade: the
// Decision-taken note goes in the body and d.Active drives the audit.
func TestIssueCreateLabels_SummaryParkLiftedRecordsDecisionTaken(t *testing.T) {
	c := &Client{}
	c.SetAgentIssueDecisionPolicy("resolve")
	body := "**Summary:** Ship the recipes.\n\n**What I need from you:** A maintainer should confirm the direction before work starts.\n\n---\n\n### Evidence\nsee the plan"
	labels, createBody, d := c.issueCreateLabels(context.Background(), IssueRequest{
		Repo: "o/r", Title: "[architect] Ship recipes", Body: body,
		Labels: []string{"agent/architect"}, Agent: "architect",
	}, body)
	if !d.Active || d.Question == "" || d.Note == "" {
		t.Fatalf("lifted Summary park returned no active downgrade: %+v", d)
	}
	if !strings.Contains(createBody, "Decision taken by hive:") {
		t.Errorf("lifted Summary park body lacks the Decision-taken note: %q", createBody)
	}
	if hasLabelFold(labels, NeedsDecisionStageLabel) {
		t.Errorf("lifted Summary park still carries the park label: %v", labels)
	}
}

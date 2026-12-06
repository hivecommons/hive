package github

import "testing"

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

// Under the default "resolve" policy a Summary-derived park is not
// downgraded, even when the body carries a non-risk engineering term.
func TestIssueRequestWatcher_SummaryDecisionAskNotDowngradedByResolve(t *testing.T) {
	body := "**Summary:** Ship the recipes.\n\n**What I need from you:** A maintainer accepts the shared recipe set design.\n\n---\n\n### Evidence\nsee the scope section of the plan"
	labels := runNeedsDecisionCreateWithPolicy(t, needsDecisionFilter{label: "owner-call"}, "resolve", IssueRequest{
		Repo: "o/r", Title: "[architect] Ship recipes", Body: body,
		Labels: []string{"agent/architect"}, Agent: "architect",
	})
	if !hasLabelFold(labels, "owner-call") {
		t.Errorf("Summary decision ask not parked on the configured label; create labels = %v", labels)
	}
	if hasLabelFold(labels, "stage/010-actionable") {
		t.Errorf("Summary-derived park was downgraded; create labels = %v", labels)
	}
}

// Passing --needs-decision as well does not let the "resolve" policy
// downgrade a Summary-derived park.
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

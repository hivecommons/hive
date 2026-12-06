package github

import (
	"context"
	"testing"
)

// `/hive approve` answers the decision the hive's `decision-needed` gate label
// says is owed, so the label comes off with `needs-human`; a plain `hold` stays
// (hivecommons/hive#21771).
func TestSweepIssueUnparkApproveClearsDecisionNeeded(t *testing.T) {
	issue := parkedIssue(41, humanComment(410, "maintainer", "/hive approve"))
	issue.Labels = []wireLabel{{Name: "needs-human"}, {Name: DefaultDecisionNeededLabel}, {Name: "hold"}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.Unparked) != 1 {
		t.Fatalf("expected issue 41 un-parked, got %+v", result.Unparked)
	}
	removed := rec.removed[41]
	for _, want := range []string{"needs-human", DefaultDecisionNeededLabel} {
		if !labelPresent(removed, want) {
			t.Fatalf("expected %s removed, got %v", want, removed)
		}
	}
	if labelPresent(removed, "hold") {
		t.Fatalf("hold must never be removed, got %v", removed)
	}
}

func TestSweepIssueUnparkApproveClearsConfiguredDecisionNeeded(t *testing.T) {
	const custom = "needs-owner-call"
	SetHiveGateLabelNames("", custom)
	t.Cleanup(func() { SetHiveGateLabelNames("", "") })
	issue := parkedIssue(42, humanComment(420, "maintainer", "/hive approve"))
	issue.Labels = []wireLabel{{Name: "needs-human"}, {Name: custom}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})

	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if !labelPresent(rec.removed[42], custom) {
		t.Fatalf("expected %s removed, got %v", custom, rec.removed[42])
	}
}

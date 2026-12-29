package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
)

// projectbluefin/ps-printer-app#403: an agent stamped the red head as
// infrastructure, GitHub answered the hive's re-run with a 403, and the reaper
// then sent the same agent the same fix every hour. The hive must send no fix
// kick and ask a person to re-run the jobs instead. Each pass runs the steps
// in the eval cycle's order.
func TestTransientRerunForbiddenAsksAPersonNotAFixer(t *testing.T) {
	_, clock := newTestEscalationStore(t)
	cfg := escalationTestConfig()
	client, fake := newEscalationSweepClient(t)
	rerunner := &fakeTransientRerunner{out: github.TransientCIRerunOutcome{Settled: true, Skipped: "rerun-forbidden"}}
	kicker := &fakeKicker{}
	pr := transientRedPR()
	recordRedStaleness(cfg, actionableWith(pr))
	*clock = clock.Add(escalation.RedPRStaleAfter + time.Minute)

	for range 3 {
		if len(fake.labels) > 0 {
			pr.Labels = []string{escalation.NeedsHumanLabel}
		}
		actionable := actionableWith(pr)
		recordRedStaleness(cfg, actionable)
		escalated := runEscalationSweep(context.Background(), cfg, client, actionable, nil, nil, discardLogger())
		reran := rerunTransientTriagedPRs(context.Background(), cfg, rerunner, actionable, escalated, nil, discardLogger())
		reapStuckRedPRs(cfg, actionable, reaperSkipAfterRerun(escalated, reran), kicker, nil, discardLogger())
		*clock = clock.Add(escalation.MaxReEngageCooldown + time.Minute)
	}

	if len(kicker.kicks) != 0 {
		t.Errorf("head whose re-run GitHub forbids got %d fix kicks, want 0", len(kicker.kicks))
	}
	if len(rerunner.calls) != 1 {
		t.Errorf("re-run attempts = %d, want 1", len(rerunner.calls))
	}
	if len(fake.comments) != 1 || len(fake.labels) != 1 || fake.labels[0] != escalation.NeedsHumanLabel {
		t.Fatalf("comments = %d, labels = %v; want one comment and needs-human", len(fake.comments), fake.labels)
	}
	for _, want := range []string{"re-run the failed checks", "GitHub does not allow its App to do that", "**Failing checks:** test"} {
		if !strings.Contains(fake.comments[0], want) {
			t.Errorf("comment missing %q in:\n%s", want, fake.comments[0])
		}
	}
	if strings.Contains(fake.comments[0], "distinct fix attempts**") {
		t.Errorf("comment claims fix attempts were spent:\n%s", fake.comments[0])
	}
}

// hivecommons/hive#28257: a re-run the hive asked of the repository's own
// workflow, or could not ask for yet, draws no fix kick and no question to a
// person. A person is asked once the re-run is reported as forbidden.
func TestRequestedTransientRerunAsksNobodyUntilItIsForbidden(t *testing.T) {
	_, clock := newTestEscalationStore(t)
	cfg := escalationTestConfig()
	client, fake := newEscalationSweepClient(t)
	rerunner := &fakeTransientRerunner{}
	kicker := &fakeKicker{}
	audits := 0
	audit := func(string, int, string) { audits++ }
	actionable := actionableWith(transientRedPR())
	recordRedStaleness(cfg, actionable)
	*clock = clock.Add(escalation.RedPRStaleAfter + time.Minute)
	pass := func(out github.TransientCIRerunOutcome) {
		rerunner.out = out
		recordRedStaleness(cfg, actionable)
		escalated := runEscalationSweep(context.Background(), cfg, client, actionable, nil, nil, discardLogger())
		reran := rerunTransientTriagedPRs(context.Background(), cfg, rerunner, actionable, escalated, audit, discardLogger())
		reapStuckRedPRs(cfg, actionable, reaperSkipAfterRerun(escalated, reran), kicker, nil, discardLogger())
		*clock = clock.Add(escalation.MaxReEngageCooldown + time.Minute)
	}
	requested := github.TransientCIRerunOutcome{Settled: true, Requested: true, RunIDs: []int64{42}}
	pass(github.TransientCIRerunOutcome{Skipped: github.RerunSkippedRequestRetry})
	pass(requested)
	pass(requested)
	if len(kicker.kicks) != 0 || len(fake.comments) != 0 || len(fake.labels) != 0 {
		t.Fatalf("kicks = %d, comments = %d, labels = %v while the re-run is being asked for; want none", len(kicker.kicks), len(fake.comments), fake.labels)
	}
	if len(rerunner.calls) != 3 || audits != 1 {
		t.Fatalf("calls = %d, audits = %d; want a call per pass and one audit line", len(rerunner.calls), audits)
	}
	forbidden := github.TransientCIRerunOutcome{Settled: true, Skipped: escalation.TransientRerunForbidden}
	pass(forbidden)
	pass(forbidden)
	if len(kicker.kicks) != 0 || len(fake.comments) != 1 || !strings.Contains(fake.comments[0], "ci-rerun-request.yml") {
		t.Fatalf("kicks = %d, comments = %q; want one question that says the workflow did not help", len(kicker.kicks), fake.comments)
	}
}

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

package github

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The incident of hivecommons/hive#26808, seen on hivecommons/forager#391.
// The un-park sweep listed the issue at stage/010-actionable with
// needs-human. Before it handled the /hive decision, the issue stage pass
// wrote stage/045-needs-decision. The decision must still take 045 off:
// the label is itself a park, so no later pass removes it.
func TestUnparkLiftsAParkTheStagePassJustWrote(t *testing.T) {
	const number = 26391
	listed := parkedIssue(number, humanComment(8034, "maintainer", "/hive decision implement this issue as written"))
	listed.Labels = []wireLabel{{Name: "enhancement"}, {Name: issueNeedsHumanLabel}, {Name: stagelabels.Actionable.Label()}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{listed}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})

	// Since the list was read: the stage pass swapped 010 for 045.
	live := listed
	live.Labels = []wireLabel{{Name: "enhancement"}, {Name: issueNeedsHumanLabel}, {Name: NeedsDecisionStageLabel}}
	rec.register(live)
	c.noteStageRevision(c.IssueStageRef("org/repo", number), stagelabels.IssueNeedsDecision, time.Now())

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil || len(result.Unparked) != 1 {
		t.Fatalf("sweep = %+v, %v, want one un-parked issue", result, err)
	}
	now := unparkLabelsNow(t, c, number)
	if !issueHasLabel(now, HumanAckLabel) || issueHasLabel(now, issueNeedsHumanLabel) {
		t.Fatalf("labels after the decision = %v, want %s on and %s off", now, HumanAckLabel, issueNeedsHumanLabel)
	}
	if got := stagelabels.StageLabels(now); len(got) != 1 || got[0] != stagelabels.Actionable.Label() {
		t.Fatalf("stage labels after the decision = %v, want [%s]", got, stagelabels.Actionable.Label())
	}
}

// unparkProbeSink is revisionProbeSink that also records the un-parks.
type unparkProbeSink struct {
	revisionProbeSink
	unparked []stageengine.Ref
}

func (s *unparkProbeSink) Unparked(_ context.Context, ref stageengine.Ref, _ string) error {
	s.unparked = append(s.unparked, ref)
	return nil
}

// Only an un-park of a park the reconciler just wrote passes the hold. An
// un-park of any other fresh stage, and any other fact, is still dropped
// (hivecommons/hive#25097).
func TestStageRevision_OnlyAnUnparkPassesAFreshPark(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 24, 13, 26, 17, 0, time.UTC)
	ref := revisionTestRef()
	c := &Client{}
	probe := &unparkProbeSink{}
	gated := revisionGatedFactSink{c: c, inner: probe, now: func() time.Time { return now.Add(5 * time.Second) }}

	c.noteStageRevision(ref, stagelabels.Actionable, now)
	if err := gated.Unparked(ctx, ref, "maintainer"); err != nil {
		t.Fatal(err)
	}
	if len(probe.unparked) != 0 {
		t.Fatalf("un-parks after a fresh 010 = %d, want 0", len(probe.unparked))
	}

	c.noteStageRevision(ref, stagelabels.IssueNeedsDecision, now)
	if err := gated.ClaimReleased(ctx, ref, "worker"); err != nil {
		t.Fatal(err)
	}
	if len(probe.released) != 0 {
		t.Fatalf("claim releases after a fresh 045 = %d, want 0", len(probe.released))
	}
	if err := gated.Unparked(ctx, ref, "maintainer"); err != nil {
		t.Fatal(err)
	}
	if len(probe.unparked) != 1 {
		t.Fatalf("un-parks after a fresh 045 = %d, want 1", len(probe.unparked))
	}
}

package github

import (
	"bytes"
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// revisionProbeSink records every fact that reaches it.
type revisionProbeSink struct {
	claimed  []stageengine.Ref
	released []stageengine.Ref
}

func (s *revisionProbeSink) Claimed(_ context.Context, ref stageengine.Ref, _ stageengine.ClaimFact) error {
	s.claimed = append(s.claimed, ref)
	return nil
}

func (s *revisionProbeSink) ClaimReleased(_ context.Context, ref stageengine.Ref, _ string) error {
	s.released = append(s.released, ref)
	return nil
}

func (s *revisionProbeSink) InProgress(context.Context, stageengine.Ref, string, time.Time) error {
	return nil
}

func (s *revisionProbeSink) CoveredBy(context.Context, stageengine.Ref, stageengine.Ref) error {
	return nil
}

func (s *revisionProbeSink) AddressedBy(context.Context, stageengine.Ref, stageengine.Ref) error {
	return nil
}

func (s *revisionProbeSink) Uncovered(context.Context, stageengine.Ref, stageengine.Ref) error {
	return nil
}

func (s *revisionProbeSink) Parked(context.Context, stageengine.Ref, string) error { return nil }

func (s *revisionProbeSink) ReparkedOnNewDecision(context.Context, stageengine.Ref, string) error {
	return nil
}

func (s *revisionProbeSink) Unparked(context.Context, stageengine.Ref, string) error { return nil }

func (s *revisionProbeSink) Closed(context.Context, stageengine.Ref) error { return nil }

func (s *revisionProbeSink) PRDecided(context.Context, stageengine.Ref, stageengine.PRDecisionFact) (stageengine.Transition, error) {
	return stageengine.Transition{}, nil
}

func revisionTestRef() stageengine.Ref {
	return stageengine.Ref{Owner: "acme", Repo: "widgets", Number: 7, Kind: stagelabels.IssueItem}
}

// (v) A stage fact derived from a snapshot the issue reconciler has just
// overtaken is dropped, so the automatic writer cannot put a stage back on an
// item the reconciler settled (hivecommons/hive#25097).
func TestStageRevision_LabelerDoesNotOverwriteSameCycleReconciliation(t *testing.T) {
	resetStageRevisionReports()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	ref := revisionTestRef()
	c := &Client{}
	var buf bytes.Buffer
	c.logger = slog.New(slog.NewTextHandler(&buf, nil))
	probe := &revisionProbeSink{}
	gated := revisionGatedFactSink{c: c, inner: probe, now: func() time.Time { return now.Add(30 * time.Second) }}

	c.noteStageRevision(ref, stagelabels.Actionable, now)
	if err := gated.ClaimReleased(context.Background(), ref, "clubanderson"); err != nil {
		t.Fatalf("dropping a same-cycle fact must not fail: %v", err)
	}
	if len(probe.released) != 0 {
		t.Fatalf("the fact reached the engine: %v", probe.released)
	}
	if n := bytes.Count(buf.Bytes(), []byte("acme/widgets#7")); n != 1 {
		t.Fatalf("held fact logged %d times, want once: %s", n, buf.String())
	}

	// A different item is unaffected.
	other := ref
	other.Number = 8
	if err := gated.Claimed(context.Background(), other, stageengine.ClaimFact{Holder: "scanner"}); err != nil {
		t.Fatal(err)
	}
	if len(probe.claimed) != 1 || probe.claimed[0].Number != 8 {
		t.Fatalf("another item's fact was dropped: %v", probe.claimed)
	}
}

// The hold is a window, not a latch: once the revision has settled the next
// fact goes through, and the ledger stays bounded.
func TestStageRevision_WindowExpires(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	ref := revisionTestRef()
	c := &Client{}
	c.noteStageRevision(ref, stagelabels.Actionable, now)

	if stage, held := c.stageRevisionHeld(ref, now.Add(30*time.Second)); !held || stage != stagelabels.Actionable {
		t.Fatalf("revision not held inside the window: stage=%v held=%v", stage, held)
	}
	if _, held := c.stageRevisionHeld(ref, now.Add(stageRevisionHoldWindow)); held {
		t.Fatal("revision still held at the end of the window")
	}
	if _, held := c.stageRevisionHeld(ref, now.Add(-time.Minute)); held {
		t.Fatal("a revision must not hold facts from before it")
	}

	// A stageless revision (a standing meta issue) is still a revision: a
	// later 010 from a claim fact is exactly the bounce #25097 reported.
	c.noteStageRevision(ref, stagelabels.None, now.Add(time.Second))
	if stage, held := c.stageRevisionHeld(ref, now.Add(2*time.Second)); !held || stage != stagelabels.None {
		t.Fatalf("a stageless revision must hold: stage=%v held=%v", stage, held)
	}
	// Clearing the ledger is what a caller does between cycles.
	c.resetStageRevisions()
	if _, held := c.stageRevisionHeld(ref, now.Add(time.Second)); held {
		t.Fatal("reset did not clear the ledger")
	}
}

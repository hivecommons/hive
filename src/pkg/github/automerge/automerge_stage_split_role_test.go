package automerge

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26847, 2026-12-25 00:51Z: the contributor lane notes the
// author's role when it admits the author and records its result about a
// second later. A stage pass of the other sweep driver drained the tracker
// in between: it took the role, and the lane's result came one pass later
// without it. The pull request wears no role label, so the author read as
// untrusted and the trusted-author lane's weak 090 replaced the stage.
func TestStageKeepsRoleNotedBeforeADrain(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 25, 0, 12, 0, 0, time.UTC)}
	e, _, store := newStageEngine(t, apiURLOf(t, api), clock)
	const number = 26847
	approve := ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"}
	record := func(lane, reason string) {
		e.recordStage(lane, "acme/widget", "acme", "widget", nudgePR(number, "e7b3bb9a"), reason, false, nil)
	}
	pass := func() stagelabels.Stage {
		t.Helper()
		if _, err := e.ApplyStageLabels(context.Background()); err != nil {
			t.Fatal(err)
		}
		rec, ok := store.Get(stageKey("acme", "widget", number))
		if !ok {
			t.Fatal("no stage record")
		}
		return rec.Stage
	}

	// A whole evaluation in one pass: the pull request waits for a refresh slot.
	record(stageLaneTrusted, "untrusted-author-role")
	e.noteStageRole("acme", "widget", number, stagelabels.RoleTrusted)
	e.noteStageVerdict("acme", "widget", number, approve)
	record(stageLaneContributor, basePreparationSlotsInUse)
	if got := pass(); got != stagelabels.ReviewPending {
		t.Fatalf("settled at %v, want %v", got, stagelabels.ReviewPending)
	}

	// A release starts. The other driver's pass drains the tracker after the
	// lane noted the role and before it recorded its result.
	clock.advance(20 * time.Minute)
	record(stageLaneTrusted, "untrusted-author-role")
	e.noteStageRole("acme", "widget", number, stagelabels.RoleTrusted)
	if got := pass(); got != stagelabels.ReviewPending {
		t.Fatalf("the pass between the role and the result moved the stage to %v", got)
	}
	record(stageLaneContributor, releaseInProgressStatusContext)
	record(stageLaneTrusted, "untrusted-author-role")
	e.noteStageVerdict("acme", "widget", number, approve)
	if got := pass(); got != stagelabels.ReviewPending {
		t.Logf("stage after the split evaluation: %v", got)
		t.Fatal("an admitted author's pull request lost its stage because a drain took the role before the lane's result")
	}
}

// The carried role is used once, and a later lower tier cancels it, so it
// cannot outlast a demotion.
func TestCarriedStageRoleDoesNotOutlastADemotion(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 25, 0, 12, 0, 0, time.UTC)}
	e, tracker, _ := newStageEngine(t, apiURLOf(t, api), clock)
	const number = 7
	roleAfterRecord := func() stagelabels.Role {
		t.Helper()
		e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", nudgePR(number, "aaa"), releaseInProgressStatusContext, false, nil)
		lists := tracker.drain()
		if len(lists) != 1 || len(lists[0]) != 1 {
			t.Fatalf("drained %d lists, want one observation", len(lists))
		}
		return lists[0][0].Detail.Role
	}

	e.noteStageRole("acme", "widget", number, stagelabels.RoleTrusted)
	tracker.drain()
	e.noteStageRole("acme", "widget", number, stagelabels.RoleContributor)
	tracker.drain()
	if got := roleAfterRecord(); got == stagelabels.RoleTrusted {
		t.Fatal("the role noted before the demotion came back")
	}

	e.noteStageRole("acme", "widget", number, stagelabels.RoleTrusted)
	tracker.drain()
	roleAfterRecord()
	if got := roleAfterRecord(); got != stagelabels.RoleNone {
		t.Fatalf("role %q used for a second record, want it used once", got)
	}
}

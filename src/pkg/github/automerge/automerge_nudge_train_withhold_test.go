package automerge

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26263: a merge-train member waiting its turn whose only
// problem is its base is not handed out as rework. The contributor nudge is
// the fix queue's entry point, so withholding it here keeps the member off
// the author's relay queue too; a member with a problem of its own, a
// conflicting PR in no train, and a hive with the policy switched off all
// keep today's nudge.

func trainWithholdHarness(t *testing.T, online bool) (*adoptHarness, func()) {
	t.Helper()
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "queued"}, withholdPolicy())
	if online {
		h.sink.presence = &ContributorPresence{Registered: true, Online: true}
	} else {
		h.sink.presence = &ContributorPresence{Registered: true}
	}
	return h, done
}

// seatTrainMember records the train's ejection of PR 7 at head: it held a
// seat behind a front and left the train because it conflicted with the
// base on this head — a base problem, not one of its own.
func seatTrainMember(h *adoptHarness, head string) {
	key := stageKey("acme", "widget", 7)
	store := h.e.stageStoreOrShared()
	store.ObserveHead(key, head, stagelabels.AwaitingMergeAdmission, "merge-train:queued-behind#6:2/3:0/0:widget.go")
	store.NoteTrainEjected(key, head, "conflicting", h.clock.at)
}

func TestNudgeWithheldForWaitingTrainMember(t *testing.T) {
	for _, tc := range []struct {
		name   string
		online bool
	}{
		{"relay online", true},
		{"relay offline", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, done := trainWithholdHarness(t, tc.online)
			defer done()
			seatTrainMember(h, "aaa")
			h.observe(adoptPR(7, "aaa"), "conflicting")
			if got := nudgeComments(h.api); len(got) != 0 {
				t.Fatalf("nudge posted for a waiting merge-train member: %v", got)
			}
			if len(h.sink.nudges) != 0 {
				t.Fatalf("fix task queued for a waiting merge-train member: %+v", h.sink.nudges)
			}
		})
	}
}

func TestNudgeKeptOutsideTheTrainWithhold(t *testing.T) {
	cases := []struct {
		name   string
		reason string
		seeded func(h *adoptHarness)
		policy func() MergeTrainPolicy
	}{
		{
			name:   "a conflicting PR in no train is offered exactly as today",
			reason: "conflicting",
			seeded: func(h *adoptHarness) {},
		},
		{
			name:   "a member with a failing check of its own is still offered",
			reason: "required-check-failing:unit",
			seeded: func(h *adoptHarness) { seatTrainMember(h, "aaa") },
		},
		{
			name:   "a member a reviewer asked changes on is still offered",
			reason: contributorLaneReasonChangesRequested,
			seeded: func(h *adoptHarness) { seatTrainMember(h, "aaa") },
		},
		{
			name:   "an ejection on another head is stale",
			reason: "conflicting",
			seeded: func(h *adoptHarness) {
				key := stageKey("acme", "widget", 7)
				store := h.e.stageStoreOrShared()
				store.ObserveHead(key, "zzz", stagelabels.AwaitingMergeAdmission, "merge-train:queued-behind#6:2/3:0/0:widget.go")
				store.NoteTrainEjected(key, "zzz", "conflicting", h.clock.at)
			},
		},
		{
			name:   "the policy switched off restores today's nudge",
			reason: "conflicting",
			seeded: func(h *adoptHarness) { seatTrainMember(h, "aaa") },
			policy: func() MergeTrainPolicy { return MergeTrainPolicy{Enabled: true, MaxRebaseAttempts: 2} },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, done := trainWithholdHarness(t, true)
			defer done()
			if tc.policy != nil {
				h.e.mergeTrainPolicy = tc.policy
			}
			tc.seeded(h)
			h.observe(adoptPR(7, "aaa"), tc.reason)
			if got := nudgeComments(h.api); len(got) != 1 {
				t.Fatalf("nudge comments = %d, want 1 (the nudge must fire outside the withhold); comments=%v", len(got), h.api.comments)
			}
			if len(h.sink.nudges) != 1 {
				t.Fatalf("fix tasks = %d, want 1: %+v", len(h.sink.nudges), h.sink.nudges)
			}
		})
	}
}

// The train's ejection clears when the member re-seats, so the withhold
// lapses with it: once no train fact remains on the record, the PR is back
// on today's path.
func TestNudgeWithholdLapsesWhenTheMemberReseats(t *testing.T) {
	h, done := trainWithholdHarness(t, true)
	defer done()
	seatTrainMember(h, "aaa")
	store := h.e.stageStoreOrShared()
	key := stageKey("acme", "widget", 7)
	store.ClearTrainEjected(key)
	// No seat either: the record carries only the conflicting reason.
	store.ObserveHead(key, "aaa", stagelabels.ReturnedToContributor, "conflicting")
	h.observe(adoptPR(7, "aaa"), "conflicting")
	if got := nudgeComments(h.api); len(got) != 1 {
		t.Fatalf("nudge comments = %d, want 1 once no train fact remains; comments=%v", len(got), h.api.comments)
	}
}

// The default policy keeps the withhold on, matching the config's default.
func TestDefaultMergeTrainPolicyWithholdsRework(t *testing.T) {
	if !DefaultMergeTrainPolicy.WithholdRework {
		t.Fatal("DefaultMergeTrainPolicy.WithholdRework = false, want true (auto_merge.merge_train.withhold_rework defaults on)")
	}
	if !(&Engine{}).mergeTrainPolicyNow().WithholdRework {
		t.Fatal("an engine without a policy hook must keep the default withhold")
	}
	var e Engine
	e.mergeTrainPolicy = func() MergeTrainPolicy { return MergeTrainPolicy{Enabled: true} }
	if e.mergeTrainPolicyNow().WithholdRework {
		t.Fatal("an explicit policy without WithholdRework must not invent one")
	}
}

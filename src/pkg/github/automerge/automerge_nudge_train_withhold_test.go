package automerge

import (
	"testing"
	"time"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26263: a merge-train member waiting its turn whose only
// problem is its base is not handed out as rework. The contributor nudge is
// the fix queue's entry point, so withholding it here keeps the member off
// the author's relay queue too; a member with a problem of its own, a
// conflicting PR in no train, and a hive with the hand-out mode switched
// off all keep today's nudge.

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

// seatTrainMember records PR 7's seat behind a front: the stage record's
// lane reason is the train's own wire format, which is what the withhold
// parses.
func seatTrainMember(h *adoptHarness, head string) {
	key := stageKey("acme", "widget", 7)
	store := h.e.stageStoreOrShared()
	store.ObserveHead(key, head, stagelabels.AwaitingMergeAdmission, "merge-train:queued-behind#6:2/3:0/0:widget.go")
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
			name:   "the hand-out mode switched off restores today's nudge",
			reason: "conflicting",
			seeded: func(h *adoptHarness) { seatTrainMember(h, "aaa") },
			policy: func() MergeTrainPolicy { return MergeTrainPolicy{Enabled: true, MaxRebaseAttempts: 2} },
		},
		{
			name:   "a member whose train dissolved is nudged as today",
			reason: "conflicting",
			seeded: func(h *adoptHarness) {
				seatTrainMember(h, "aaa")
				key := stageKey("acme", "widget", 7)
				store := h.e.stageStoreOrShared()
				store.ObserveHead(key, "aaa", stagelabels.ReturnedToContributor, "conflicting")
			},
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

// The seat is what waits: once the record carries only the conflict (the
// pass rewrote the seat away when the member's train dissolved), the PR is
// back on today's path.
func TestNudgeWithholdLapsesWhenTheMemberReseats(t *testing.T) {
	h, done := trainWithholdHarness(t, true)
	defer done()
	seatTrainMember(h, "aaa")
	store := h.e.stageStoreOrShared()
	key := stageKey("acme", "widget", 7)
	store.ObserveHead(key, "aaa", stagelabels.ReturnedToContributor, "conflicting")
	h.observe(adoptPR(7, "aaa"), "conflicting")
	if got := nudgeComments(h.api); len(got) != 1 {
		t.Fatalf("nudge comments = %d, want 1 once no seat remains; comments=%v", len(got), h.api.comments)
	}
}

// A seat that waited past auto_merge.pr_overlap.train_member_max_wait_minutes
// is released on the nudge side too, the same way the lanes and the fixer
// release it: the fix queue's entry point fires again, so the member is not
// stranded behind a front forever. The starved seat needs a fresh record
// because EnteredAt resets only on a stage change.
func TestNudgeWithholdReleasesPastMaxWait(t *testing.T) {
	h, done := trainWithholdHarness(t, true)
	defer done()
	start := h.clock.at
	h.clock.at = start.Add(-hgithub.DefaultMergeTrainHandoutMaxWait - time.Minute)
	seatTrainMember(h, "aaa")
	h.clock.at = start
	h.observe(adoptPR(7, "aaa"), "conflicting")
	if got := nudgeComments(h.api); len(got) != 1 {
		t.Fatalf("nudge comments = %d, want 1 once the seat waited past train_member_max_wait_minutes; comments=%v", len(got), h.api.comments)
	}
	if len(h.sink.nudges) != 1 {
		t.Fatalf("fix tasks = %d, want 1: %+v", len(h.sink.nudges), h.sink.nudges)
	}
}

// The withhold's once-log prints one line per PR, head and standing, not one
// per pass: mergeTrainLoggedOnce reports "already logged" only while the same
// signature stands under the same key, so a new head or train order logs
// again while an unchanged standing stays quiet.
func TestMergeTrainLoggedOncePerStanding(t *testing.T) {
	var e Engine
	const key = "nudge/acme/widget"
	sig := func(head string) string {
		return "withhold-train-rework:acme/widget:7:" + head + ":2/3"
	}
	if e.mergeTrainLoggedOnce(key, sig("aaa")) {
		t.Fatal("the first pass must log, so the first call reports not-already-logged")
	}
	if !e.mergeTrainLoggedOnce(key, sig("aaa")) {
		t.Fatal("an unchanged standing must stay quiet, so the repeat call reports already-logged")
	}
	if e.mergeTrainLoggedOnce(key, sig("bbb")) {
		t.Fatal("a new head is a new standing and must log again")
	}
	// Keys are per repo: another repo's withhold never quiets this one.
	if e.mergeTrainLoggedOnce("nudge/acme/gadget", "withhold-train-rework:acme/gadget:9:ccc:1/2") {
		t.Fatal("a different repo's key must start unlogged")
	}
	if !e.mergeTrainLoggedOnce(key, sig("bbb")) {
		t.Fatal("a key's own standing must survive another key's log in between")
	}
}

// A nil engine has no once-log: the guard keeps the helper safe on one
// (c.info is nil-safe too, so nothing panics and nothing logs).
func TestMergeTrainLoggedOnceNilEngine(t *testing.T) {
	var e *Engine
	if e.mergeTrainLoggedOnce("nudge/acme/widget", "withhold-train-rework:acme/widget:7:aaa:2/3") {
		t.Fatal("a nil engine must report not-already-logged, not panic")
	}
}

// The default policy keeps the hand-out mode on, matching the setting's
// default.
func TestDefaultMergeTrainPolicyWithholdsRework(t *testing.T) {
	if !DefaultMergeTrainPolicy.Handout.Enabled {
		t.Fatal("DefaultMergeTrainPolicy.Handout.Enabled = false, want true (auto_merge.pr_overlap.outside_trains_first defaults on)")
	}
	if !(&Engine{}).mergeTrainPolicyNow().Handout.Enabled {
		t.Fatal("an engine without a policy hook must keep the default hand-out mode")
	}
	var e Engine
	e.mergeTrainPolicy = func() MergeTrainPolicy { return MergeTrainPolicy{Enabled: true} }
	if e.mergeTrainPolicyNow().Handout.Enabled {
		t.Fatal("an explicit policy without Handout must not invent one")
	}
}

// TestWithholdNeedsTheBaseConflictAsk: the withhold reads past the
// base-conflict ask only. A seated member whose diagnosis came back empty
// (no failing check, no ask) has no base-only rework, so the empty asks list
// must not pass the filter vacuously and withhold its nudge.
func TestWithholdNeedsTheBaseConflictAsk(t *testing.T) {
	h, done := trainWithholdHarness(t, true)
	defer done()
	seatTrainMember(h, "aaa")
	rec, ok := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7))
	if !ok {
		t.Fatal("seated record missing")
	}
	obs := stageObservation{Owner: "acme", Repo: "widget", Display: "acme/widget", Number: 7, HeadSHA: "aaa", Author: "alice", Reason: "conflicting"}
	if !h.e.withholdsTrainMemberRework(rec, obs, nil, []string{baseConflictAsk}, false) {
		t.Fatal("a base-only seated member must be withheld")
	}
	if h.e.withholdsTrainMemberRework(rec, obs, nil, nil, false) {
		t.Fatal("an empty diagnosis was withheld: the asks filter passed vacuously")
	}
}

package automerge

import (
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

func draftTakeoverPolicy() StageLabelPolicy {
	p := adoptPolicy()
	p.DraftTakeover = true
	return p
}

// asDraft turns pr into a draft GitHub last updated quiet ago.
func (h *adoptHarness) asDraft(pr *gh.PullRequest, quiet time.Duration) *gh.PullRequest {
	pr.Draft = gh.Ptr(true)
	pr.UpdatedAt = &gh.Timestamp{Time: h.clock.now().Add(-quiet)}
	return pr
}

func (h *adoptHarness) record(number int) (stagelabels.Record, bool) {
	return h.e.stageStoreOrShared().Get(stageKey("acme", "widget", number))
}

var (
	offlineRelay = ContributorPresence{Registered: true}
	onlineRelay  = ContributorPresence{Registered: true, Online: true}
)

// A contributor's draft nobody moves is taken over when the takeover clock
// runs out: the hive opens its own draft with the author's commits, and pushes
// nothing to the author's branch (hivecommons/hive#27329).
func TestDraftTakeoverAdoptsAnIdleContributorDraft(t *testing.T) {
	policy := draftTakeoverPolicy()
	policy.AdoptInPlace = true // a draft is never adopted in place
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, policy)
	defer done()
	h.sink.presence = &offlineRelay

	h.observe(h.asDraft(adoptPR(7, "aaa"), 10*time.Minute), "draft")
	if _, ok := h.record(7); ok || len(h.adopt.pulls) != 0 {
		t.Fatalf("a draft that moved 10 minutes ago was staged or adopted: pulls %v", h.adopt.pulls)
	}

	h.observe(h.asDraft(adoptPR(7, "aaa"), 20*time.Minute), "draft")
	if len(h.adopt.pulls) != 1 {
		t.Fatalf("opened %d copies, want 1", len(h.adopt.pulls))
	}
	if draft, _ := h.adopt.pulls[0]["draft"].(bool); !draft {
		t.Fatalf("the copy of unfinished work must be a draft: %v", h.adopt.pulls[0])
	}
	if body, _ := h.adopt.pulls[0]["body"].(string); !strings.Contains(body, "mark this PR ready for review") || !strings.Contains(body, "nothing moved the draft") {
		t.Fatalf("copy body = %q", body)
	}
	rec, ok := h.record(7)
	if !ok || rec.AdoptedBy != 90 || rec.AdoptedInPlace() || rec.DraftTakeoverHead != "aaa" {
		t.Fatalf("record = %+v", rec)
	}
	if rec.NudgeCount != 0 || rec.NudgeHead != "" || !rec.LastNudgeAt.IsZero() {
		t.Fatalf("record counts a nudge nobody was sent: %+v", rec)
	}
	if n := nudgeComments(h.api); len(n) != 0 {
		t.Fatalf("a draft's author is not nudged: %v", n)
	}
	if notes := adoptionComments(h.api); len(notes) != 1 || !strings.Contains(notes[0], "nothing has moved this draft") {
		t.Fatalf("adoption notes = %v", notes)
	}

	// The hive's own label and comment moved GitHub's update time: the
	// adoption stands and no second copy opens.
	h.clock.advance(time.Minute)
	h.observe(h.asDraft(adoptPR(7, "aaa", stagelabels.AdoptedByHive.Label()), 0), "draft")
	if rec, ok = h.record(7); !ok || rec.AdoptedBy != 90 || rec.Stage != stagelabels.AdoptedByHive || len(h.adopt.pulls) != 1 {
		t.Fatalf("next pass: record %+v, %d copies", rec, len(h.adopt.pulls))
	}
}

func TestDraftTakeoverWaitsForAnOnlineRelay(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment", Online: true}, draftTakeoverPolicy())
	defer done()
	h.sink.presence = &onlineRelay
	h.observe(h.asDraft(adoptPR(7, "aaa"), time.Hour), "draft")
	if len(h.adopt.pulls) != 0 {
		t.Fatal("taken over inside the online wait")
	}
	h.observe(h.asDraft(adoptPR(7, "aaa"), 3*time.Hour), "draft")
	if len(h.adopt.pulls) != 1 {
		t.Fatalf("opened %d copies past the online wait, want 1", len(h.adopt.pulls))
	}
}

func TestDraftTakeoverLeavesOtherDraftsAlone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy func(*StageLabelPolicy)
		pr     func(*gh.PullRequest)
		labels []string
	}{
		{name: "switched off", policy: func(p *StageLabelPolicy) { p.DraftTakeover = false }},
		{name: "adoption off", policy: func(p *StageLabelPolicy) { p.Adoption = false }},
		{name: "on hold", labels: []string{"hold"}},
		{name: "waiting for a person", labels: []string{"needs-human"}},
		{name: "an owner's", policy: func(p *StageLabelPolicy) { p.OwnerAuthor = func(login string) bool { return login == "mallory" } }},
		{name: "a person's", pr: func(pr *gh.PullRequest) { pr.Body = gh.Ptr("Closes #12") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := draftTakeoverPolicy()
			if tc.policy != nil {
				tc.policy(&policy)
			}
			h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, policy)
			defer done()
			h.sink.presence = &ContributorPresence{}
			pr := h.asDraft(adoptPR(7, "aaa", tc.labels...), 24*time.Hour)
			if tc.pr != nil {
				tc.pr(pr)
			}
			h.observe(pr, "draft")
			if rec, ok := h.record(7); ok || len(h.adopt.pulls) != 0 {
				t.Fatalf("staged or adopted: %+v, %d copies", rec, len(h.adopt.pulls))
			}
		})
	}
}

// A fork's draft takes the fork route: nothing is pushed to the fork even when
// it allows maintainer edits.
func TestDraftTakeoverNeverPushesToAFork(t *testing.T) {
	policy := draftTakeoverPolicy()
	policy.AdoptInPlace = true
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, policy)
	defer done()
	h.sink.presence = &offlineRelay
	h.adopt.allowMaintainerEdits(7, true)
	h.observe(h.asDraft(forkPR(7, "aaa"), time.Hour), "draft")
	rec, ok := h.record(7)
	if !ok || rec.AdoptedInPlace() || !rec.ForkRehomeRefused("aaa") {
		t.Fatalf("record = %+v, want the fork refused in place", rec)
	}
}

// A draft its author marks ready before the copy opens is an ordinary pull
// request again: it is nudged first and gets the whole wait.
func TestDraftTakeoverEndsWhenMarkedReady(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, draftTakeoverPolicy())
	defer done()
	h.sink.presence = &offlineRelay
	store, key := h.e.stageStoreOrShared(), stageKey("acme", "widget", 7)
	store.ObserveHead(key, "aaa", stagelabels.ReturnedToContributor, stagelabels.LaneReasonDraftIdle)
	store.StartDraftTakeover(key, "aaa", false, h.clock.now().Add(-time.Hour))

	h.observe(adoptPR(7, "aaa"), "check-failing:build")
	rec, ok := h.record(7)
	if !ok || rec.DraftTakeoverHead != "" || len(h.adopt.pulls) != 0 {
		t.Fatalf("record = %+v, %d copies", rec, len(h.adopt.pulls))
	}
	if n := nudgeComments(h.api); len(n) != 1 || !rec.NudgeStart().Equal(h.clock.now()) {
		t.Fatalf("nudges = %v, clock from %s, want one fresh nudge now", n, rec.NudgeStart())
	}
}

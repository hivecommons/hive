package automerge

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#23927: a contributor's relay that GitHub refused a push
// to this repository cannot land a fix here, however online it is. The PR
// was left on the 2h online grace for seven hours, and each side commit the
// relay could push restarted the clock. A push-held author is adopted as
// soon as the head is nudged.

// pushHeldSink is the fake sink with the hub's push hold for some repos.
type pushHeldSink struct {
	*fakeNudgeSink
	held map[string]bool
}

func (s pushHeldSink) PushHeld(_ context.Context, _, repo string) bool {
	return s.held[strings.ToLower(repo)]
}

func TestAutoAdoptionPushHeldIsDueAtTheNudge(t *testing.T) {
	clock := StageLabelPolicy{}.AdoptionClock()
	nudged := time.Date(2026, 12, 14, 11, 23, 0, 0, time.UTC)
	rec := stagelabels.Record{NudgeHead: "eebe39eb", NudgeCount: 1, FirstNudgeAt: nudged, LastNudgeAt: nudged}
	held := ContributorPresence{Registered: true, LastSeen: nudged.Add(time.Minute), PushHeld: true}

	v := AutoAdoption(rec, "eebe39eb", clock, nudged, held, true)
	if !v.Running || !v.Due || v.Reason != AdoptReasonPushHeld || !v.At.Equal(nudged) {
		t.Fatalf("push-held author at the nudge: %+v, want due now as %s", v, AdoptReasonPushHeld)
	}
	// The same relay without the hold keeps the online grace.
	online := ContributorPresence{Registered: true, Online: true, LastSeen: nudged.Add(time.Minute)}
	if v := AutoAdoption(rec, "eebe39eb", clock, nudged.Add(time.Hour), online, true); v.Due || v.Reason != AdoptReasonGrace {
		t.Fatalf("online author an hour after the nudge: %+v, want the grace still running", v)
	}
	// A head nobody nudged yet is not judged: the next nudge restarts at once.
	if v := AutoAdoption(rec, "2422bf6a", clock, nudged.Add(time.Hour), held, true); v.Running || v.Due {
		t.Fatalf("un-nudged head judged: %+v", v)
	}
	if got := adoptionRetryReason(held, true); got != AdoptReasonPushHeld {
		t.Fatalf("retry reason %q, want %s", got, AdoptReasonPushHeld)
	}
}

// Through the real sweep: an online relay push-held from acme/widget is
// adopted on the sweep that nudges its red head, and the same relay without
// the hold is not.
func TestAutoAdoptionPushHeldOnlineRelayAdoptedOnTheNudgeSweep(t *testing.T) {
	for _, tc := range []struct {
		name  string
		held  map[string]bool
		adopt bool
	}{
		{"push-held", map[string]bool{"acme/widget": true}, true},
		{"held elsewhere", map[string]bool{"acme/other": true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeNudgeSink{outcome: ContributorNudgeOutcome{Mode: "boundary", Online: true}}
			fake.presence = &ContributorPresence{Registered: true, Online: true}
			h, done := newAdoptHarnessWith(t, fake, pushHeldSink{fakeNudgeSink: fake, held: tc.held}, adoptPolicy())
			defer done()
			labels := []string{"stage/072-returned-to-contributor", "role/contributor", "author/clanker"}
			h.observe(adoptPR(7, "aaa", labels...), "required-check-failing:coverage")
			if len(fake.nudges) != 1 {
				t.Fatalf("nudges = %d, want the red head nudged", len(fake.nudges))
			}
			got := len(h.adopt.pulls) > 0 || len(adoptionComments(h.api)) > 0
			if got != tc.adopt {
				t.Fatalf("adopted=%v want %v (comments=%v)", got, tc.adopt, h.api.comments)
			}
			if got {
				if c := adoptionComments(h.api); len(c) != 1 || !strings.Contains(c[0], "reason="+AdoptReasonPushHeld) {
					t.Fatalf("adoption note: %v", c)
				}
			}
		})
	}
}

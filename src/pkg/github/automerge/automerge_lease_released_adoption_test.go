package automerge

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#24607: a fix dispatched to a contributor's relay had no
// bounded lease. When the hub's lease runs out with no live relay of the
// author's identity to take the fix, it releases the PR to the hive lane, and
// the stage engine adopts it on that sweep instead of waiting out a grace
// that assumes the relay still holds the work.

// leaseReleasedSink is the fake sink with the hub's released leases.
type leaseReleasedSink struct {
	*fakeNudgeSink
	released map[string]bool
}

func (s leaseReleasedSink) LeaseReleased(_ context.Context, login, repo string, number int) bool {
	return login != "" && number > 0 && s.released[strings.ToLower(repo)]
}

func TestAutoAdoptionLeaseReleasedIsDueAtOnce(t *testing.T) {
	clock := StageLabelPolicy{}.AdoptionClock()
	nudged := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	rec := stagelabels.Record{NudgeHead: "aaa", NudgeCount: 1, FirstNudgeAt: nudged, LastNudgeAt: nudged, NudgeOnline: true}
	released := ContributorPresence{Registered: true, LastSeen: nudged.Add(time.Minute), LeaseReleased: true}

	v := AutoAdoption(rec, "aaa", clock, nudged.Add(25*time.Minute), released, true)
	if !v.Running || !v.Due || v.Reason != AdoptReasonLeaseExpired || !v.At.Equal(nudged) {
		t.Fatalf("lease released: %+v, want due now as %s", v, AdoptReasonLeaseExpired)
	}
	if got := adoptionRetryReason(released, true); got != AdoptReasonLeaseExpired {
		t.Fatalf("retry reason %q, want %s", got, AdoptReasonLeaseExpired)
	}
	if !strings.Contains(adoptReasonText(AdoptReasonLeaseExpired, 0, false, adoptionWait{}), "lease") {
		t.Fatal("adoption note does not say the lease ran out")
	}
}

// Through the real sweep: an author whose relay looks online but whose
// lease on this PR the hub released is adopted on the nudge sweep; a lease
// released for another repository changes nothing here.
func TestAutoAdoptionLeaseReleasedAdoptedOnTheSweep(t *testing.T) {
	for _, tc := range []struct {
		name     string
		released map[string]bool
		adopt    bool
	}{
		{"released", map[string]bool{"acme/widget": true}, true},
		{"released elsewhere", map[string]bool{"acme/other": true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeNudgeSink{outcome: ContributorNudgeOutcome{Mode: "boundary", Online: true}}
			fake.presence = &ContributorPresence{Registered: true, Online: true}
			h, done := newAdoptHarnessWith(t, fake, leaseReleasedSink{fakeNudgeSink: fake, released: tc.released}, adoptPolicy())
			defer done()
			labels := []string{"stage/072-returned-to-contributor", "role/contributor", "author/clanker"}
			h.observe(adoptPR(7, "aaa", labels...), "required-check-failing:coverage")
			got := len(h.adopt.pulls) > 0 || len(adoptionComments(h.api)) > 0
			if got != tc.adopt {
				t.Fatalf("adopted=%v want %v (comments=%v)", got, tc.adopt, h.api.comments)
			}
			if got {
				if c := adoptionComments(h.api); len(c) != 1 || !strings.Contains(c[0], "reason="+AdoptReasonLeaseExpired) {
					t.Fatalf("adoption note: %v", c)
				}
			}
		})
	}
}

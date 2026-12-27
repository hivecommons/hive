package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

func TestStageTrackerBlockedReasonSource(t *testing.T) {
	for _, tc := range []struct{ name, bucket, recorded, want string }{
		{"the enumeration names the blocker", "blocked on issue o/r#5", "blocked", "blocked on issue o/r#5"},
		{"the enumeration wins over an older record", "blocked on issue o/r#5", "blocked outside-event: a release", "blocked on issue o/r#5"},
		{"bare after a restart: the record kept it", "blocked", "blocked on issue hivecommons/hive#27275", "blocked on issue hivecommons/hive#27275"},
		{"bare, and the record kept an outside event", "blocked", "blocked outside-event: Substrate releases", "blocked outside-event: Substrate releases"},
		{"bare, and the record is bare too", "blocked", "blocked", "blocked"},
		{"bare, and the record is about something else", "blocked", "actionable", "blocked"},
		{"no enumeration reason", "", "blocked on o/r#9", "blocked on o/r#9"},
		{"another filter reason is left alone", "needs-human", "blocked on o/r#9", "needs-human"},
	} {
		if got := stageTrackerBlockedReasonSource(tc.bucket, tc.recorded); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The four rows of hivecommons/hive#27354 as /api/stage-tracker carried them
// at 05:36 UTC on 2026-12-27, eleven minutes after a restart: the enumeration
// said the bare `blocked`, the stage record still held the reason, and each
// row asked "Blocked, and nobody recorded why.".
func TestBlockedRowsKeepTheirReasonAcrossARestart(t *testing.T) {
	const repo = "hivecommons/hive"
	ago := func(d time.Duration) *time.Time {
		at := time.Now().Add(-d)
		return &at
	}
	// live is a row as the build has it just before it reads the blocker:
	// labels, the `blocked` modifier and the stage record's reason.
	live := func(number int, recorded string, since time.Duration, labels ...string) StageTrackerItem {
		return StageTrackerItem{Repo: repo, Number: number, Kind: "issue", Stage: 5, Bucket: repoWorkBucketFiltered, BucketReason: "blocked",
			Labels: append([]string{"blocked", "stage/005-excluded"}, labels...), Modifiers: []string{modBlocked},
			Reason: recorded, CreatedAt: ago(since + time.Hour), StageSince: ago(since)}
	}
	// #27275 is covered by pull request #27289, whose row asks the owner.
	asking := consistencyPR(72, "failing", "approved")
	asking.Repo, asking.Number, asking.NestedUnder = repo, 27289, 27275
	asking.workerFinding = "CI is red on this head (coverage, test). 5 worker turns ended here without a new commit. Send it back with a direction, take it over, or close it?"
	asking.DecisionNeeded = decisionForWorkerFinding(asking, asking.workerFinding, false)
	covered := StageTrackerItem{Repo: repo, Number: 27275, Kind: "issue", Stage: 40, LinkedPRs: []StageTrackerLinkedPR{{Number: 27289, Stage: 72, DrawnUnder: 27275}}}
	// #27268 is covered by a draft nobody is asked about.
	draft := consistencyPR(30, "passing", reviewStateNotStarted)
	draft.Repo, draft.Number, draft.NestedUnder, draft.Modifiers = repo, 27271, 27268, []string{modDraft}
	working := StageTrackerItem{Repo: repo, Number: 27268, Kind: "issue", Stage: 40, LinkedPRs: []StageTrackerLinkedPR{{Number: 27271, Stage: 30, DrawnUnder: 27268}}}

	for _, tc := range []struct {
		name string
		row  StageTrackerItem
		// bucket is the enumeration's reason; unread whether the sweep has
		// not read the issue's comments since the restart.
		bucket string
		unread bool
		others []StageTrackerItem
		asks   bool
		why    string
	}{
		{name: "hive#24795: an outside event", bucket: "blocked", unread: true,
			row: live(24795, "blocked outside-event: Amp has to ship a supported unattended mode and a bad-credential exit that fails within a bounded time", 132*time.Hour, "agent/scanner", "hive/verified-open", "hive/partially-addressed"),
			why: "Waiting for Amp has to ship a supported unattended mode."},
		{name: "hive#26155: upstream releases", bucket: "blocked", unread: true,
			row: live(26155, "blocked outside-event: Substrate releases (per-method read-only policy; egress gateway originating TLS with pod SVID) and a hosted cluster with podcert feature gates for measurements", 76*time.Hour, "triage/accepted", "approved-direction"),
			why: "Waiting for Substrate releases."},
		{name: "hive#27276: its blocker needs a decision, and the row points there", bucket: "blocked", unread: true,
			row: live(27276, "blocked on issue hivecommons/hive#27275", 6*time.Hour, "enhancement", "kind/feature", "v6"), others: []StageTrackerItem{covered, asking},
			why: "Waiting for #27275 to be done. #27275 needs a decision first."},
		{name: "hive#27298: blocked on an issue somebody works on", bucket: "blocked", unread: true,
			row: live(27298, "blocked on issue hivecommons/hive#27268", 4*time.Hour, "bug", "kind/bug", "v6"), others: []StageTrackerItem{working, draft},
			why: "Waiting for #27268 to be done."},
		{name: "the same row once the sweep has read it again", bucket: "blocked on issue hivecommons/hive#27268",
			row: live(27298, "blocked on issue hivecommons/hive#27268", 4*time.Hour), others: []StageTrackerItem{working, draft},
			why: "Waiting for #27268 to be done."},
		{name: "what the sweep read now wins over what the record kept", bucket: "blocked on issue hivecommons/hive#27268",
			row: live(27298, "blocked outside-event: an old reason", 4*time.Hour), others: []StageTrackerItem{working, draft},
			why: "Waiting for #27268 to be done."},
		{name: "the record lost the reason too, and the sweep has not read the issue yet: it waits for that read", bucket: "blocked", unread: true,
			row: live(27299, "blocked", 4*time.Hour), why: simpleBlockedUnreadWhy},
		{name: "the sweep read the issue and found no reason: the owner is asked", bucket: "blocked",
			row: live(27299, "blocked", 4*time.Hour), asks: true, why: github.BlockedReasonUnknown},
		{name: "an outside event past its age limit says for how long and for what", bucket: "blocked", unread: true,
			row:  live(24795, "blocked outside-event: Amp has to ship a supported unattended mode", blockedOutsideWaitAskAfter+25*time.Hour),
			asks: true, why: "Waiting for Amp has to ship a supported unattended mode. It has waited 61 days."},
		{name: "an outside event at fifteen days is still quiet", bucket: "blocked",
			row: live(24795, "blocked outside-event: Amp has to ship a supported unattended mode", 15*24*time.Hour),
			why: "Waiting for Amp has to ship a supported unattended mode."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := tc.row
			stageTrackerApplyBlockedReason(&row, repo, "", tc.bucket, tc.unread, "", nil)
			resp := consistencyApply(append([]StageTrackerItem{row}, tc.others...)...)
			got := resp.Items[0]
			consistencyInvariants(t, tc.name, got)
			s := got.Simple
			if s.NeedsDecision != tc.asks || s.Why != tc.why || s.Stage != simpleStageOpen || !s.Blocked || s.Fact != simpleFactBlocked {
				t.Fatalf("row = %+v, want needs_decision %v saying %q", *s, tc.asks, tc.why)
			}
			if strings.ContainsAny(s.Why, "@\u2014\u2013") {
				t.Fatalf("why = %q carries a mention or a long dash", s.Why)
			}
			if tc.asks {
				if !stageTrackerOffersDecision(got.DecisionNeeded) {
					t.Fatalf("a row that asks offers nothing to press: %+v", got.DecisionNeeded)
				}
				return
			}
			if s.Marker != simpleMarkerBlocked || got.WaitingOnYou {
				t.Fatalf("row = %+v waiting_on_you=%v, want the blocked marker and no ask", *s, got.WaitingOnYou)
			}
			if n := resp.Consistency.ByRule[conflictRuleBlockedUnexplained]; n != 0 {
				t.Fatalf("counted as blocked without a reason %d times", n)
			}
			for _, w := range resp.WaitingOnHuman.Items {
				if w.Number == got.Number {
					t.Fatalf("listed as waiting on a person: %+v", resp.WaitingOnHuman.Items)
				}
			}
		})
	}

	// The fixture's premise: the row #27276 points at does ask.
	resp := consistencyApply(covered, asking)
	if s := resp.Items[0].Simple; !s.NeedsDecision {
		t.Fatalf("#27275 = %+v, want it to need a decision", *s)
	}
}

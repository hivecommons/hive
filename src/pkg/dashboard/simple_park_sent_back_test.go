package dashboard

import (
	"context"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#27289: parked after its worker turns were spent, then a
// maintainer asked for changes on the same head. The label stayed on and no
// worker was offered the pull request.
func TestAChangesRequestedReviewAnswersThePark(t *testing.T) {
	type park struct {
		forge *liftForge
		it    StageTrackerItem
		facts *ghpkg.ProtectionFacts
		rec   stagelabels.Record
	}
	for _, tc := range []struct {
		name string
		edit func(*park)
		want int
	}{
		{"changes requested on this head after the park", func(*park) {}, 1},
		{"the park followed a nothing-to-change report", func(p *park) { p.rec.StallOutcome = clankerLaneOutcomeNoWorkNeeded }, 1},
		{"the review is older than the park", func(p *park) { p.facts.LatestHumanReviewSubmittedAt = lift305StallAt.Add(-time.Hour) }, 0},
		{"the review is on an older commit", func(p *park) { p.facts.LatestHumanReviewCommit = movedHead }, 0},
		{"the review approves", func(p *park) { p.facts.LatestHumanReviewState = ghpkg.ReviewDecisionApproved }, 0},
		{"no trusted person reviewed", func(p *park) { p.facts = &ghpkg.ProtectionFacts{ChangesRequestedBy: []string{"stranger"}} }, 0},
		{"the park asked whether to close it", func(p *park) { p.rec.StallOutcome = clankerLaneOutcomeSuperseded }, 0},
		{"no worker can push the branch", func(p *park) { p.rec.StallOutcome = clankerLaneOutcomeNotWritable }, 0},
		{"needs-human was never the hive's", func(p *park) { p.rec.StallAction = "" }, 0},
		{"on hold", func(p *park) { p.it.OnHold = true }, 0},
		{"a security alert", func(p *park) { p.it.SentinelAlert = true }, 0},
		{"the adjudicator handed it off", func(p *park) { p.it.Labels = append(p.it.Labels, "reviewer-handoff") }, 0},
		{"a person labeled needs-human again", func(p *park) {
			p.forge.timeline = []map[string]any{{"event": "labeled", "created_at": lift305StallAt.Add(90 * time.Minute).Format(time.RFC3339),
				"label": map[string]any{"name": "needs-human"}, "actor": map[string]any{"login": "maintainer", "type": "User"}}}
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := findingPR()
			it.Head, it.Labels, it.Modifiers = parkedHead, []string{"needs-human"}, []string{modNeedsRebase, modNeedsHuman}
			p := park{forge: &liftForge{}, it: it,
				facts: &ghpkg.ProtectionFacts{LatestHumanReviewState: ghpkg.ReviewDecisionChangesRequested, LatestHumanReviewBy: "maintainer",
					LatestHumanReviewSubmittedAt: lift305StallAt.Add(time.Hour), LatestHumanReviewCommit: parkedHead},
				rec: stagelabels.Record{StallAction: stagelabels.StallActionNeedsHuman, StallOutcome: clankerLaneOutcomeUnmoved}}
			tc.edit(&p)
			s, _, _ := liftServer(t, p.forge)
			simpleMode(s, true)
			s.stageStore = stagelabels.NewStore("", nil)
			key := stagelabels.Key(p.it.Repo, p.it.Number)
			s.stageStore.ObserveHead(key, p.it.Head, stagelabels.ReturnedToContributor, p.it.Reason)
			s.stageStore.NoteStallFallback(key, simpleUnmovedReason, parkedHead, p.rec.StallAction, p.rec.StallOutcome, 5, lift305StallAt)
			setListedPR(s, ghpkg.PullRequest{Repo: p.it.Repo, Number: p.it.Number, HeadSHA: p.it.Head, Labels: p.it.Labels, MergeableState: "dirty", Protection: p.facts})
			if !s.clankerLaneClaims().recordNoWork(p.it.Repo, p.it.Number, clankerLaneNoWork{HeadSHA: p.it.Head, Outcome: clankerLaneOutcomeUnmoved}) {
				t.Fatal("setup: record refused")
			}
			sweep := func() {
				s.applyStallFallbackItems(context.Background(), []StageTrackerItem{p.it}, s.stageStore, lift305StallAt.Add(2*time.Hour))
			}
			sweep()
			sweep() // the second sweep must not write again
			if got := p.forge.removals(); got != tc.want {
				t.Fatalf("needs-human removals = %d, want %d", got, tc.want)
			}
			if tc.want == 0 {
				return
			}
			// The listing shows the label gone: workers are offered the head again.
			p.it.Labels, p.it.Modifiers = nil, []string{modNeedsRebase}
			sweep()
			if v := s.simpleReworkLaneVerdict(p.it, s.clankerLaneClaims()); !v.admitted {
				t.Fatalf("after the label came off: verdict = %+v, want on offer", v)
			}
		})
	}
}

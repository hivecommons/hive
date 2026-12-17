package dashboard

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine"
)

// PR #24822 review: a held row whose ownership decision is your_turn (a
// level-gate or outreach hold, with no recorded placer so Hold is nil) is
// NeedsHuman with OnHold false. The automated pickers — requires_human
// default-approve and review-question auto-decide — must still skip it: a
// held 085 PR is never an auto-approve or auto-decide candidate.
func TestHeldYourTurnRowIsNeverAnAutomatedPickerCandidate(t *testing.T) {
	repo := FrontendRepo{Name: "console", Full: "acme/console",
		OpenPrs: []any{
			FrontendPR{PullRequest: github.PullRequest{Repo: "console", Number: 31, Title: "level-gate held", HeadSHA: "aaa31", Author: "hive-app[bot]", AppAuthored: true, Labels: []string{"stage/085-needs-decision", "hold", "author/hive"}}},
			FrontendPR{PullRequest: github.PullRequest{Repo: "console", Number: 32, Title: "outreach held", HeadSHA: "bbb32", Author: "hive-app[bot]", AppAuthored: true, Labels: []string{"stage/085-needs-decision", "hold", "author/hive"}}},
		},
		Ownership: map[string]Ownership{
			ownershipKey(ownershipKindPR, 31): holdSourcesOwnership([]string{github.HoldSourceLevelGate}),
			ownershipKey(ownershipKindPR, 32): holdSourcesOwnership([]string{github.HoldSourceOutreach}),
		},
	}
	tr := (&Server{}).buildStageTracker(&StatusPayload{Repos: []FrontendRepo{repo}}, nil, time.Now())
	qualify := func(r string) string {
		if !strings.Contains(r, "/") {
			return "acme/" + r
		}
		return r
	}

	for _, n := range []int{31, 32} {
		it := trackerItem(t, tr, "pr", n)
		// The flags as the real build path sets them.
		if it.Ownership == nil || !it.Ownership.YourTurn {
			t.Fatalf("#%d: ownership = %+v, want your_turn", n, it.Ownership)
		}
		if !hasMod(it, modHold) || it.Hold != nil || it.OnHold || !it.NeedsHuman {
			t.Fatalf("#%d: want hold pill, no recorded placer, OnHold false, NeedsHuman true; got mods=%v hold=%+v on_hold=%v needs_human=%v",
				n, it.Modifiers, it.Hold, it.OnHold, it.NeedsHuman)
		}

		// Give the built row what each picker looks for; the hold flags
		// stay exactly as the build path left them.
		cand := it
		cand.Stage = trackerNumberNeedsDecision
		cand.Reason = stageengine.StageReasonVerdictRequiresHuman
		cand.DecisionNeeded = &StageTrackerDecision{Question: "Should this merge ahead of the workflow edit?", AskedBy: decisionAskedByReviewer}
		cand.ciRed, cand.ciChecking = false, false

		if got := requiresHumanCandidates([]StageTrackerItem{cand}, qualify); len(got) != 0 {
			t.Errorf("#%d: held your-turn row picked for requires_human default-approve: %+v", n, got)
		}
		if got := reviewQuestionCandidates([]StageTrackerItem{cand}, qualify); len(got) != 0 {
			t.Errorf("#%d: held your-turn row picked for review-question auto-decide: %+v", n, got)
		}

		// Control: the same row without the hold pill is a candidate for
		// both, so the hold pill is what keeps the held row out.
		free := cand
		free.Modifiers = slices.DeleteFunc(slices.Clone(cand.Modifiers), func(m string) bool { return m == modHold })
		if got := requiresHumanCandidates([]StageTrackerItem{free}, qualify); len(got) != 1 {
			t.Errorf("#%d control: unheld row not picked for default-approve: %+v", n, got)
		}
		if got := reviewQuestionCandidates([]StageTrackerItem{free}, qualify); len(got) != 1 {
			t.Errorf("#%d control: unheld row not picked for auto-decide: %+v", n, got)
		}
	}
}

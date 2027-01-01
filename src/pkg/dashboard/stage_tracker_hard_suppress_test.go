package dashboard

import (
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func TestStageTrackerClassifyModifiersWith_CustomHardSuppressLabels(t *testing.T) {
	hs := config.HardSuppressLabelsConfig{
		NeedsHuman:     []string{"triage/human"},
		NeedsDecision:  []string{"triage/decision"},
		NeedsDirection: []string{"triage/direction"},
	}
	now := time.Now()

	t.Run("custom needs-human label produces needs-human modifier", func(t *testing.T) {
		got := stageTrackerClassifyModifiersWith([]string{"triage/human"}, "hv", stagelabels.Record{}, false, nil, now, false, "", hs)
		if len(got) != 1 || got[0].Name != modNeedsHuman || got[0].ActionableNow {
			t.Fatalf("got %+v, want [%s actionable=false]", got, modNeedsHuman)
		}
	})

	t.Run("overridden needs-human replaces default literal", func(t *testing.T) {
		got := stageTrackerClassifyModifiersWith([]string{"needs-human"}, "hv", stagelabels.Record{}, false, nil, now, false, "", hs)
		if len(got) != 0 {
			t.Fatalf("got %+v, want no modifiers when needs-human is overridden", got)
		}
	})

	t.Run("custom needs-decision and needs-direction labels produce needs-decision modifier", func(t *testing.T) {
		for _, lbl := range []string{"triage/decision", "triage/direction", stagelabels.IssueNeedsDecision.Label(), stagelabels.NeedsDecision.Label(), "needs-decision"} {
			got := stageTrackerClassifyModifiersWith([]string{lbl}, "hv", stagelabels.Record{}, false, nil, now, false, "", hs)
			if len(got) != 1 || got[0].Name != modNeedsDecision || got[0].ActionableNow {
				t.Fatalf("label %q: got %+v, want [%s actionable=false]", lbl, got, modNeedsDecision)
			}
		}
	})
}

func TestStageTrackerStaleDecisionRecordWith_CustomHardSuppressLabels(t *testing.T) {
	hs := config.HardSuppressLabelsConfig{
		NeedsHuman:     []string{"triage/human"},
		NeedsDecision:  []string{"triage/decision"},
		NeedsDirection: []string{"triage/direction"},
	}
	rec := stagelabels.Record{Stage: stagelabels.IssueNeedsDecision}
	for _, lbl := range []string{"triage/human", "triage/decision", "triage/direction"} {
		if stageTrackerStaleDecisionRecordWith(rec, []string{lbl}, hs) {
			t.Fatalf("label %q should keep 045 decision record live", lbl)
		}
	}
	if !stageTrackerStaleDecisionRecordWith(rec, []string{"bug"}, hs) {
		t.Fatalf("unrelated label should treat 045 decision record as stale")
	}
}

func TestBuildStageTracker_HonorsConfiguredHardSuppressLabels(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	s := newFullServer(t)
	s.deps.Config.Project.IssueFilter.HardSuppressLabels = config.HardSuppressLabelsConfig{
		NeedsHuman:    []string{"triage/human"},
		NeedsDecision: []string{"triage/decision"},
	}
	store := stagelabels.NewStore("", func() time.Time { return now })
	s.stageStore = store
	// #102 rides its covering PR (#7 at 050) via a store record whose reason
	// names that PR, the way the stage engine records it.
	store.Observe(stagelabels.Key("testorg/testrepo", 102), stagelabels.ReviewPending,
		"open PR #7 covers it (PR at 050-review-pending)")
	status := &StatusPayload{
		HiveID: "hive",
		Repos: []FrontendRepo{{
			Name: "testrepo", Full: "testorg/testrepo",
			ActionableIssues: []any{
				github.Issue{Repo: "testorg/testrepo", Number: 101, Title: "Custom needs human", State: "open", Author: "pat", AuthorIsHuman: true, Labels: []string{"triage/human"}},
				github.Issue{Repo: "testorg/testrepo", Number: 102, Title: "Mirrored with custom gate", State: "open", Author: "pat", AuthorIsHuman: true, Labels: []string{"triage/human"}},
				github.Issue{Repo: "testorg/testrepo", Number: 103, Title: "Custom needs decision", State: "open", Author: "pat", AuthorIsHuman: true, Labels: []string{"triage/decision"}},
			},
			OpenPrs: []any{
				FrontendPR{PullRequest: github.PullRequest{Repo: "testorg/testrepo", Number: 7, Title: "Covering PR", Author: "pat", HeadSHA: "abc1234"}},
			},
		}},
	}
	resp := s.buildStageTracker(status, store, now)

	it101 := trackerItem(t, resp, "issue", 101)
	if !slices.Contains(it101.Modifiers, modNeedsHuman) || !it101.NeedsHuman || it101.NeedsHumanWhy == nil {
		t.Fatalf("#101 = mods %v needsHuman=%v why=%+v, want modNeedsHuman + NeedsHuman", it101.Modifiers, it101.NeedsHuman, it101.NeedsHumanWhy)
	}

	it102 := trackerItem(t, resp, "issue", 102)
	if !hasOwnHumanGate(it102) {
		t.Fatalf("#102 hasOwnHumanGate = false, want true for configured needs-human label")
	}
	if !it102.NeedsHuman || it102.NeedsHumanWhy == nil {
		t.Fatalf("#102 = needsHuman=%v why=%+v, want NeedsHuman despite covering PR", it102.NeedsHuman, it102.NeedsHumanWhy)
	}

	it103 := trackerItem(t, resp, "issue", 103)
	if !slices.Contains(it103.Modifiers, modNeedsDecision) || !it103.NeedsHuman || it103.NeedsHumanWhy == nil {
		t.Fatalf("#103 = mods %v needsHuman=%v why=%+v, want modNeedsDecision + NeedsHuman", it103.Modifiers, it103.NeedsHuman, it103.NeedsHumanWhy)
	}
}

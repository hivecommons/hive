package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The merge kinds nothing else states (hivecommons/hive#27747).

func readyPRRow(edit func(*StageTrackerItem)) StageTrackerItem {
	it := StageTrackerItem{Kind: "pr", Repo: "acme/repo", Number: 5, hiveAuthored: true,
		ReviewActivity: &StageTrackerActivity{State: reviewStateApproved},
		CIActivity:     &StageTrackerActivity{State: "unknown", ChecksTotal: 1, ChecksPassed: 1},
		Simple:         &StageTrackerSimple{}}
	if edit != nil {
		edit(&it)
	}
	return it
}

func TestAskFactsStateTheHeldMergeKinds(t *testing.T) {
	levelGate := func(it *StageTrackerItem) {
		it.levelGateOnly, it.Modifiers = true, []string{modHold}
	}
	cases := []struct {
		name  string
		row   func(*StageTrackerItem)
		state askpolicy.State
		kind  askpolicy.MergeKind
	}{
		{"a forward-merge with a red sign-off", func(it *StageTrackerItem) {
			it.forwardMerge, it.signOffRed, it.HumanMergeReason = true, true, "dco-missing"
		}, askpolicy.StateAsks, askpolicy.MergeKindForwardMerge},
		{"a forward-merge that needs a maintainer's merge commit", func(it *StageTrackerItem) {
			it.forwardMerge, it.Reason = true, "merge-refused:method-not-allowed"
		}, askpolicy.StateAsks, askpolicy.MergeKindForwardMerge},
		{"a forward-merge the hive can merge", func(it *StageTrackerItem) { it.forwardMerge = true }, askpolicy.StateMoving, ""},
		{"an ADOPTERS change", func(it *StageTrackerItem) { it.laneMergeKind = askpolicy.MergeKindAdoptersFile }, askpolicy.StateAsks, askpolicy.MergeKindAdoptersFile},
		{"an ADOPTERS change already approved", func(it *StageTrackerItem) {
			it.laneMergeKind, it.Labels = askpolicy.MergeKindAdoptersFile, []string{"lgtm", "approved"}
		}, askpolicy.StateMoving, ""},
		{"the level gate on a ready head", levelGate, askpolicy.StateAsks, askpolicy.MergeKindLevelGate},
		{"the level gate on a red head stays held", func(it *StageTrackerItem) {
			levelGate(it)
			it.CIActivity = &StageTrackerActivity{State: "failing", ChecksTotal: 1, ChecksFailed: 1}
		}, askpolicy.StateHeld, ""},
		{"a repository the hive does not merge on", func(it *StageTrackerItem) {
			it.personMerges = true
		}, askpolicy.StateAsks, askpolicy.MergeKindAutoMergeOff},
		{"a repository the hive does not merge on, a lane kind names it better", func(it *StageTrackerItem) {
			it.personMerges, it.laneMergeKind = true, askpolicy.MergeKindHumanMergePath
		}, askpolicy.StateAsks, askpolicy.MergeKindHumanMergePath},
		{"a repository the hive does not merge on, red head: not yet", func(it *StageTrackerItem) {
			it.personMerges = true
			it.CIActivity = &StageTrackerActivity{State: "failing", ChecksTotal: 1, ChecksFailed: 1}
		}, askpolicy.StateMoving, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := readyPRRow(tc.row)
			o := askpolicy.Resolve(stageTrackerAskFacts(row), stageTrackerAskTried(row))
			if o.State != tc.state {
				t.Fatalf("state = %q (%s), want %q", o.State, o.Line(), tc.state)
			}
			var kind askpolicy.MergeKind
			if o.Ask != nil {
				kind = o.Ask.MergeKind
			}
			if kind != tc.kind {
				t.Fatalf("merge kind = %q (%s), want %q", kind, o.Line(), tc.kind)
			}
		})
	}
}

// A ready row on a repository the hive does not merge on asks for its merge
// by name (hivecommons/hive#28678): the level in force there, or the
// repository's own switch, keeps every merge lane away, so the row must not
// promise a queue that never takes it.
func TestAskFactsSayWhoMergesOnARepoTheHiveDoesNotMerge(t *testing.T) {
	row := readyPRRow(func(it *StageTrackerItem) {
		it.personMerges = true
		it.personMergesACMMLevel = 5
	})
	o := askpolicy.Resolve(stageTrackerAskFacts(row), stageTrackerAskTried(row))
	if o.State != askpolicy.StateAsks || o.Ask == nil || o.Ask.Kind != askpolicy.AskPRHiveMayNotMerge {
		t.Fatalf("state = %q (%s), want the merge asked of a person", o.State, o.Line())
	}
	if !strings.Contains(o.Line(), "a person merges it") || !strings.Contains(o.Line(), "this repository is at L5") {
		t.Fatalf("the line must say who merges it and why: %q", o.Line())
	}
}

// The build states the repository's own level and auto-merge switch to the
// rule (hivecommons/hive#28678): below the level where the hive merges, or
// where the repository's switch is off, the row's facts say a person merges
// it; at that level with the switch on, and with no configuration at all,
// they say nothing, as before.
func TestBuildStatesWhoMergesOnTheRepository(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	build := func(cfg *config.Config) StageTrackerItem {
		s, store := stageTrackerFixture(t, now)
		if cfg != nil {
			s.deps = &Dependencies{Config: cfg}
		}
		s.statusMu.Lock()
		s.status.Repos[0].OpenPrs = append(s.status.Repos[0].OpenPrs,
			FrontendPR{PullRequest: github.PullRequest{Number: 626, Title: "fix: ready", Author: "karibhou", HeadSHA: "eaf066b", BaseRef: "main"}})
		s.statusMu.Unlock()
		return trackerItem(t, s.buildStageTracker(s.status, store, now), "pr", 626)
	}
	level := func(n int, autoMerge *bool) *config.Config {
		cfg := &config.Config{ACMMLevel: &n}
		cfg.Project.Org = "acme"
		if autoMerge != nil {
			cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "acme/console", AutoMerge: autoMerge}}
		}
		return cfg
	}
	off := false
	if it := build(nil); it.personMerges {
		t.Fatal("with no configuration the facts must say nothing, as before")
	}
	if it := build(level(6, nil)); it.personMerges {
		t.Fatal("at L6 with the switch on the facts must say nothing, as before")
	}
	if it := build(level(3, nil)); !it.personMerges || it.personMergesACMMLevel != 0 {
		t.Fatalf("hive at L3: person merges = %t, cap level = %d", it.personMerges, it.personMergesACMMLevel)
	}
	if it := build(&config.Config{}); !it.personMerges || it.personMergesACMMLevel != 0 {
		t.Fatalf("hive level unset: person merges = %t, cap level = %d", it.personMerges, it.personMergesACMMLevel)
	}
	five := 5
	held := level(6, nil)
	held.Project.RepoPolicies = []config.RepoPolicy{{Repo: "acme/console", ACMMLevel: &five}}
	if it := build(held); !it.personMerges || it.personMergesACMMLevel != five {
		t.Fatalf("repository held at L5: person merges = %t, cap level = %d", it.personMerges, it.personMergesACMMLevel)
	}
	if it := build(level(6, &off)); !it.personMerges || it.personMergesACMMLevel != 0 {
		t.Fatalf("auto-merge switched off at L6: person merges = %t, cap level = %d", it.personMerges, it.personMergesACMMLevel)
	}
}

func TestSetMergeKindsReadsTheHead(t *testing.T) {
	ci := &github.PRCIActivity{Head: "abc", Checks: []github.PRActivityCheck{{Name: "DCO", State: "completed", Conclusion: "action_required"}}}
	pr := github.PullRequest{HeadRef: "sync/v6-to-v7", HeadSHA: "abc"}
	rec := stagelabels.Record{MergeKind: "adopters-file", MergeKindHead: "older"}
	var it StageTrackerItem
	stageTrackerSetMergeKinds(&it, pr, ci, []string{github.DefaultReadyForReviewLabel}, "h1", rec)
	if !it.forwardMerge || !it.signOffRed || !it.levelGateOnly || it.laneMergeKind != "" {
		t.Fatalf("forwardMerge=%v signOffRed=%v levelGateOnly=%v laneMergeKind=%q", it.forwardMerge, it.signOffRed, it.levelGateOnly, it.laneMergeKind)
	}

	// A sign-off context that succeeded settles the verdict, as in the lanes,
	// and any other hold or park label beside the gate keeps the row held.
	ci.Checks = append(ci.Checks, github.PRActivityCheck{Name: "dco", State: "completed", Conclusion: "success", Kind: "commit_status"})
	pr.FromFork = true
	for _, other := range []string{"hold", askpolicy.LabelNeedsHuman} {
		stageTrackerSetMergeKinds(&it, pr, ci, []string{github.DefaultReadyForReviewLabel, other}, "h1", rec)
		if it.forwardMerge || it.signOffRed || it.levelGateOnly {
			t.Fatalf("%s: forwardMerge=%v signOffRed=%v levelGateOnly=%v, want none", other, it.forwardMerge, it.signOffRed, it.levelGateOnly)
		}
	}
}

// The waiver Copilot PR Automation posts on every [bot] author says nothing
// about the commits a forward-merge carries (hivecommons/hive#27970). Seen
// on hivecommons/hive#27877: DCO action_required beside this status.
func TestSetMergeKindsIgnoresTheCopilotSignOffWaiver(t *testing.T) {
	ci := &github.PRCIActivity{Head: "abc", Checks: []github.PRActivityCheck{
		{Name: "DCO", State: "completed", Conclusion: "action_required"},
		{Name: "dco", State: "completed", Conclusion: "success", Kind: "commit_status", Description: "DCO waived for Copilot"},
	}}
	pr := github.PullRequest{HeadRef: "sync/v6-to-v7", HeadSHA: "abc"}
	var it StageTrackerItem
	stageTrackerSetMergeKinds(&it, pr, ci, nil, "h1", stagelabels.Record{})
	if !it.forwardMerge || !it.signOffRed {
		t.Fatalf("forwardMerge=%v signOffRed=%v, want both", it.forwardMerge, it.signOffRed)
	}

	// The waiver with no failed sign-off beside it is not a red one.
	ci.Checks = ci.Checks[1:]
	stageTrackerSetMergeKinds(&it, pr, ci, nil, "h1", stagelabels.Record{})
	if it.signOffRed {
		t.Fatal("signOffRed = true with only the waiver on the head")
	}
}

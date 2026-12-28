package writeback

import (
	"testing"
	"time"
)

// A worker the hive sent reported that a red pull request needs only its CI run
// again. The re-run was refused on every pull request the hive did not open and
// nobody labelled, so nobody answered the worker (hivecommons/hive#27632).

func workerAsked(it Item) Item {
	it.WorkerAskedRerun = true
	return it
}

func TestWorkerAskedRerunNeedsNoOptInLabel(t *testing.T) {
	for _, tc := range []struct {
		name   string
		level  int
		item   Item
		kind   Kind
		allow  bool
		reason string
	}{
		{"unlabelled", 6, workerAsked(newIssue), KindCIRerun, true, ReasonWorkerAskedRerun},
		{"older than the backfill cutoff", 6, workerAsked(oldIssue), KindCIRerun, true, ReasonWorkerAskedRerun},
		{"nobody asked", 6, newIssue, KindCIRerun, false, ReasonNeedsLabel},
		{"nobody asked, old", 6, oldIssue, KindCIRerun, false, ReasonBackfill},
		{"opted in answers as before", 6, workerAsked(optedIssue), KindCIRerun, true, ReasonLabelOptIn},
		{"below the level", 5, workerAsked(newIssue), KindCIRerun, false, ReasonBelowLevel},
		{"level unset", 0, workerAsked(newIssue), KindCIRerun, false, ReasonLevelUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, _ := newGate(t, Config{}, tc.level)
			if d := g.Allowed("org/repo", tc.item, tc.kind); d.Allowed != tc.allow || d.Reason != tc.reason {
				t.Fatalf("got %+v, want allow=%v reason=%s", d, tc.allow, tc.reason)
			}
		})
	}
}

func TestWorkerAskedRerunStillHeldByPauseModeProjectAndOwnOnly(t *testing.T) {
	mode := func(m RepoMode) Config {
		return Config{PerRepo: map[string]RepoOverride{"org/repo": {Mode: m}}}
	}
	for _, tc := range []struct {
		name           string
		cfg            Config
		paused, listed bool
		reason         string
	}{
		{"paused", Config{}, true, true, ReasonRepoPaused},
		{"mode off", mode(RepoModeOff), false, true, ReasonRepoOff},
		{"issues only", mode(RepoModeIssuesOnly), false, true, ReasonRepoIssues},
		{"labels only", mode(RepoModeLabelsOnly), false, true, ReasonRepoLabels},
		{"not in the project", Config{}, false, false, ReasonRepoNotListed},
		{"own only", Config{Kinds: map[string]KindPolicyOverride{"ci_rerun": {OwnOnly: boolp(true)}}}, false, true, ReasonOwnOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := New(tc.cfg, Deps{
				LevelFor:   func(string) int { return 6 },
				RepoListed: func(string) bool { return tc.listed },
				RepoPause:  func(string) (RepoPauseInfo, bool) { return RepoPauseInfo{By: "owner"}, tc.paused },
				Now:        func() time.Time { return t0 },
			}, "")
			g.ObserveRepo("org/repo")
			if d := g.Allowed("org/repo", workerAsked(oldIssue), KindCIRerun); d.Allowed || d.Reason != tc.reason {
				t.Fatalf("got %+v, want refused with %s", d, tc.reason)
			}
		})
	}
}

func TestWorkerAskedRerunChangesNoOtherKind(t *testing.T) {
	for _, kind := range Kinds() {
		if kind == KindCIRerun {
			continue
		}
		for level := 0; level <= 6; level++ {
			for _, it := range []Item{oldIssue, newIssue, optedIssue} {
				g, _ := newGate(t, Config{}, level)
				if with, without := g.Decide("org/repo", workerAsked(it), kind), g.Decide("org/repo", it, kind); with != without {
					t.Fatalf("%s at L%d on #%d: with the fact %+v, without %+v", kind, level, it.Number, with, without)
				}
			}
		}
	}
}

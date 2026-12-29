package writeback

import (
	"testing"
	"time"
)

// hivecommons/hive#27632: a worker the hive handed a pull request to found
// nothing to change and said the red job only needs a re-run. The worker may
// not re-run it, and the gate refused the hive's re-run for want of a review
// opt-in label, so the pull request got needs-human and a comment instead:
// two writes the gate was never asked about. The bounded re-run now states
// that a worker asked for it (Item.WorkerRequestedRerun), and the opt-in label
// and the backfill guard stop applying to that one write.

func workerAsked(it Item) Item {
	it.IsPR, it.WorkerRequestedRerun = true, true
	return it
}

func TestWorkerRequestedRerunSkipsOptInAndBackfill(t *testing.T) {
	ownPR := Item{Number: 43, IsPR: true, Author: "hive[bot]", HiveAuthored: true, CreatedAt: t0.Add(time.Hour)}
	cases := []struct {
		name   string
		level  int
		item   Item
		kind   Kind
		allow  bool
		reason string
	}{
		{"unlabelled pull request, a worker asked, L6", 6, workerAsked(newIssue), KindCIRerun, true, ReasonWorkerRequestedRerun},
		{"old pull request, a worker asked, L6", 6, workerAsked(oldIssue), KindCIRerun, true, ReasonWorkerRequestedRerun},
		{"unlabelled pull request, nobody asked, L6", 6, newIssue, KindCIRerun, false, ReasonNeedsLabel},
		{"old pull request, nobody asked, L6", 6, oldIssue, KindCIRerun, false, ReasonBackfill},

		// The kind's floor is unchanged: the fact is no way round the level.
		{"below the floor, a worker asked", 5, workerAsked(newIssue), KindCIRerun, false, ReasonBelowLevel},
		{"below the floor, old pull request", 5, workerAsked(oldIssue), KindCIRerun, false, ReasonBelowLevel},

		// A pull request that was already allowed keeps the answer it had.
		{"opted-in pull request, a worker asked", 6, workerAsked(optedIssue), KindCIRerun, true, ReasonLabelOptIn},
		{"the hive's own pull request, a worker asked", 1, workerAsked(ownPR), KindCIRerun, true, ReasonOwnItem},

		// The fact belongs to one kind.
		{"base_refresh ignores the fact", 6, workerAsked(newIssue), KindBaseRefresh, false, ReasonNeedsLabel},
		{"gate_comment ignores the fact", 6, workerAsked(newIssue), KindGateComment, false, ReasonNeedsLabel},
		{"contributor_adopt ignores the fact", 6, workerAsked(newIssue), KindContributorAdopt, false, ReasonNeedsLabel},
		{"stage_label on an old pull request ignores the fact", 6, workerAsked(oldIssue), KindStageLabel, false, ReasonBackfill},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g, _ := newGate(t, Config{}, tc.level)
			d := g.Allowed("org/repo", tc.item, tc.kind)
			if d.Allowed != tc.allow || d.Reason != tc.reason {
				t.Fatalf("got %+v, want allow=%v reason=%s", d, tc.allow, tc.reason)
			}
		})
	}
}

// An operator's own switches still decide: a paused repository, a repository
// mode that forbids the write and an own_only rule refuse the re-run whoever
// asked for it.
func TestWorkerRequestedRerunKeepsTheOperatorsSwitches(t *testing.T) {
	ownOnly := true
	for name, cfg := range map[string]Config{
		"repo mode off":         {PerRepo: map[string]RepoOverride{"org/repo": {Mode: RepoModeOff}}},
		"repo mode issues-only": {PerRepo: map[string]RepoOverride{"org/repo": {Mode: RepoModeIssuesOnly}}},
		"own_only":              {Kinds: map[string]KindPolicyOverride{string(KindCIRerun): {OwnOnly: &ownOnly}}},
	} {
		t.Run(name, func(t *testing.T) {
			g, _ := newGate(t, cfg, 6)
			if d := g.Allowed("org/repo", workerAsked(newIssue), KindCIRerun); d.Allowed {
				t.Fatalf("allowed: %+v", d)
			}
		})
	}
}

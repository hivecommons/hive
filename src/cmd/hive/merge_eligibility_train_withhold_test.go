package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26263: the hive's own fixer does not dispatch a
// rebase-resolve for a merge-train member waiting its turn — the train
// rebases the member when it reaches the front. A rebase the shared
// attempts ledger carries (the train's own request, or an operator's) is
// the ledgerRequested leg in the gate and still dispatches; this test pins
// the reading the gate adds on top.
func TestWaitingTrainMemberRebase(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	clock := now
	store := stagelabels.NewStore(filepath.Join(t.TempDir(), "stage.json"), func() time.Time { return clock })
	key := stagelabels.Key("hivecommons/hive", 26300)
	cfg := &config.Config{}

	seat := func(head, reason string) {
		store.ObserveHead(key, head, stagelabels.AwaitingMergeAdmission, reason)
	}

	// Seated behind a front: withheld from the fixer.
	seat("aaa", "merge-train:queued-behind#5:2/3:0/0:x.go")
	if !waitingTrainMemberRebase(cfg, store, "hivecommons/hive", 26300, now) {
		t.Fatal("a member seated behind a front must be withheld from the fixer")
	}

	// Admitted to join at the back: withheld.
	seat("aaa", "merge-train:admitted#5:0/3:0/0:x.go")
	if !waitingTrainMemberRebase(cfg, store, "hivecommons/hive", 26300, now) {
		t.Fatal("a member admitted to join at the back must be withheld from the fixer")
	}

	// The front the train is rebasing: dispatched as today.
	seat("aaa", "merge-train:rebasing#5:1/3:1/2:x.go")
	if waitingTrainMemberRebase(cfg, store, "hivecommons/hive", 26300, now) {
		t.Fatal("the front the train is rebasing must not be withheld")
	}

	// A seat that waited past the max wait is released. The starved seat is
	// a fresh record: EnteredAt resets only on a stage change, so re-seating
	// the same key cannot age it.
	starved := stagelabels.Key("hivecommons/hive", 26301)
	clock = now.Add(-config.DefaultPROverlapTrainMemberMaxWaitMinutes*time.Minute - time.Minute)
	store.ObserveHead(starved, "bbb", stagelabels.AwaitingMergeAdmission, "merge-train:queued-behind#5:2/3:0/0:x.go")
	clock = now
	if waitingTrainMemberRebase(cfg, store, "hivecommons/hive", 26301, now) {
		t.Fatal("a seat that waited past train_member_max_wait_minutes must be released to the fixer")
	}

	// A pull request no train seats (an ejection leaves only the plain
	// conflict reason; a dissolved train's seat is rewritten the same way)
	// is the fixer's exactly as today.
	seat("ccc", "conflicting")
	if waitingTrainMemberRebase(cfg, store, "hivecommons/hive", 26300, now) {
		t.Fatal("a conflicting pull request no train seats must not be withheld")
	}
	store.NoteTrainEjected(key, "ccc", "conflicting", now)
	if waitingTrainMemberRebase(cfg, store, "hivecommons/hive", 26300, now) {
		t.Fatal("an ejected member's rebase is the fixer's as today; the ejection is not a seat")
	}

	// No record is no train; a nil store is no train.
	if waitingTrainMemberRebase(cfg, store, "hivecommons/hive", 26399, now) {
		t.Fatal("a pull request with no record is in no train")
	}
	if waitingTrainMemberRebase(cfg, nil, "hivecommons/hive", 26300, now) {
		t.Fatal("a nil store is no train")
	}

	// The mode off (auto_merge.pr_overlap.outside_trains_first: false)
	// restores today's dispatch.
	off := false
	cfgOff := &config.Config{}
	cfgOff.AutoMerge.PROverlap.OutsideTrainsFirst = &off
	seat("ddd", "merge-train:queued-behind#5:2/3:0/0:x.go")
	if waitingTrainMemberRebase(cfgOff, store, "hivecommons/hive", 26300, now) {
		t.Fatal("outside_trains_first: false must switch the fixer gate off")
	}
}

// The resolved policy mirrors the dashboard's lanes: the setting's default
// is on, an explicit false switches it off, a nil config keeps it off.
func TestMergeTrainHandoutPolicy(t *testing.T) {
	if mergeTrainHandoutPolicy(nil).Enabled {
		t.Fatal("a nil config keeps the hand-out mode off, as the dashboard's nil lane config does")
	}
	if !mergeTrainHandoutPolicy(&config.Config{}).Enabled {
		t.Fatal("the default config keeps the hand-out mode on")
	}
	off := false
	cfg := &config.Config{}
	cfg.AutoMerge.PROverlap.OutsideTrainsFirst = &off
	if mergeTrainHandoutPolicy(cfg).Enabled {
		t.Fatal("outside_trains_first: false must switch the hand-out mode off")
	}
}

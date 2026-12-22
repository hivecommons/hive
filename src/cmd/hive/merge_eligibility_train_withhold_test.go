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
// rebases the member when it reaches the front. The train's own request
// (the `requested` leg in the conflict bucket) is checked before this
// helper and still dispatches; this test pins the reading the dispatch gate
// adds on top.
func TestWaitingTrainMemberRebase(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	store := stagelabels.NewStore(filepath.Join(t.TempDir(), "stage.json"), func() time.Time { return now })
	key := stagelabels.Key("hivecommons/hive", 26300)

	// Seated behind a front: waiting.
	store.ObserveHead(key, "aaa", stagelabels.AwaitingMergeAdmission, "merge-train:queued-behind#5:2/3:0/0:x.go")
	if !waitingTrainMemberRebase(store, "hivecommons/hive", 26300, "aaa") {
		t.Fatal("a member seated behind a front must read as waiting")
	}

	// Ejected on this head for a base conflict: waiting.
	store.ObserveHead(key, "aaa", stagelabels.Fixing, "conflicting")
	store.NoteTrainEjected(key, "aaa", "conflicting", now)
	if !waitingTrainMemberRebase(store, "hivecommons/hive", 26300, "aaa") {
		t.Fatal("a member ejected for a base conflict on this head must read as waiting")
	}

	// The front the train is rebasing: not waiting.
	store.ObserveHead(key, "aaa", stagelabels.Fixing, "merge-train:rebasing#5:1/3:1/2:x.go")
	store.ClearTrainEjected(key)
	if waitingTrainMemberRebase(store, "hivecommons/hive", 26300, "aaa") {
		t.Fatal("the front the train is rebasing must not read as waiting")
	}

	// An ejection on another head is stale; no record is no train.
	store.ObserveHead(key, "aaa", stagelabels.Fixing, "conflicting")
	store.NoteTrainEjected(key, "zzz", "conflicting", now)
	if waitingTrainMemberRebase(store, "hivecommons/hive", 26300, "aaa") {
		t.Fatal("an ejection on another head must not read as waiting")
	}
	if waitingTrainMemberRebase(store, "hivecommons/hive", 26399, "aaa") {
		t.Fatal("a pull request with no record is in no train")
	}
	if waitingTrainMemberRebase(nil, "hivecommons/hive", 26300, "aaa") {
		t.Fatal("a nil store is no train")
	}
}

// auto_merge.merge_train.withhold_rework defaults on for the fixer too; an
// explicit false switches the dispatch gate off.
func TestWithholdTrainMemberRebaseEnabled(t *testing.T) {
	if !withholdTrainMemberRebaseEnabled(nil) {
		t.Fatal("a nil config must keep the default (on)")
	}
	if !withholdTrainMemberRebaseEnabled(&config.Config{}) {
		t.Fatal("the default config must keep the withhold on")
	}
	off := false
	cfg := &config.Config{}
	cfg.AutoMerge.MergeTrain.WithholdRework = &off
	if withholdTrainMemberRebaseEnabled(cfg) {
		t.Fatal("withhold_rework: false must switch the fixer gate off")
	}
}

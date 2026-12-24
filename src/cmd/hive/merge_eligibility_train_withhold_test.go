package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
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

// The ledgerRequested leg of the fixer's train withhold, pinned at the gate
// itself (hivecommons/hive#26263, rule #26363): the `requested` flag is
// structurally false for hive-authored and adopted PRs — the majority of
// train members — so when the train itself asks for a sibling's rebase right
// after a front merged (RequestedBy "merge-train" in the shared attempts
// ledger), the gate must read the ledger, not the flag, or the request is
// swallowed while the member still reads queued-behind. The first cut of
// the gate had exactly that bug. The same member with no request in the
// ledger stays withheld, and the ledger leg keeps the dependency-bot
// carve-out the requested leg has (its own test pins that leg's).
func TestWriteMergeEligible_TrainRequestedRebaseStillDispatches(t *testing.T) {
	const repo = "hivecommons/hive"
	attempts := useMemoryRebaseAttempts(t)
	seat := func(number int, head string) {
		key := stagelabels.Key(repo, number)
		store := stagelabels.Shared()
		store.ObserveHead(key, head, stagelabels.AwaitingMergeAdmission, "merge-train:queued-behind#5:2/3:0/0:x.go")
		t.Cleanup(func() { store.Forget(key) })
	}
	hivePR := func(number int, head, headRef string) github.PullRequest {
		return github.PullRequest{Number: number, Repo: "hive", Author: "hivecommons-hive[bot]", HeadSHA: head,
			HeadRef: headRef, HeadRepo: repo, BaseRef: "v6", AppAuthored: true,
			Mergeable: github.MergeableNo, MergeableState: "dirty", CIStatus: "pending",
			Labels: []string{"needs-rebase"}}
	}
	run := func(pr github.PullRequest) []failingEntry {
		_, failing := runWriteMergeEligible(t, []github.PullRequest{pr}, mergeEligibleInputs{org: "hivecommons", cfg: &config.Config{}})
		return failing
	}

	// The train itself asked: the rebase dispatches despite the seat.
	seat(26301, "aaa")
	attempts.Request(repo, 26301, "aaa", mergeTrainRebaseRequester, time.Now())
	if failing := run(hivePR(26301, "aaa", "scanner/fix-one")); len(failing) != 1 || !failing[0].Conflict {
		t.Fatalf("ci_failing = %+v, want the train-requested rebase dispatched for the hive-authored waiting member", failing)
	}

	// No request in the ledger: the same seat withholds the rebase.
	seat(26302, "bbb")
	if failing := run(hivePR(26302, "bbb", "scanner/fix-two")); len(failing) != 0 {
		t.Fatalf("ci_failing = %+v, want a waiting member with no ledger request withheld from the fixer", failing)
	}

	// A ledger request does not override the dependency-bot carve-out: a
	// bot's branch is never the fixer's rebase work however it was asked
	// for, because the bot rebases it itself and a fixer push would stop it
	// doing so for good. An adopted renovate branch is the one shape that
	// passes the authorship gate on a bot's branch.
	adoptInPlace(t, repo, 26303, "ccc")
	seat(26303, "ccc")
	attempts.Request(repo, 26303, "ccc", "writer", time.Now())
	bot := hivePR(26303, "ccc", "renovate/go-deps")
	bot.Author, bot.AppAuthored = "renovate[bot]", false
	if failing := run(bot); len(failing) != 0 {
		t.Fatalf("ci_failing = %+v, want no dispatch for a ledger-requested rebase on a dependency bot's branch", failing)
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

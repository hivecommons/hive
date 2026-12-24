package automerge

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/mergestack"
)

// TestMergeTrainStackLedgersListsEveryBaseWithContent writes three ledgers —
// one with slots, one with only totals (its repository opted out; Discard
// keeps the metrics), one empty — and checks the readout lists the first two
// with the repository and base its key names, sorted, and leaves the empty
// one out.
func TestMergeTrainStackLedgersListsEveryBaseWithContent(t *testing.T) {
	dir := t.TempDir()
	engine := New(nil, Options{BasePreparation: NewBasePreparationStore(filepath.Join(dir, "base-preparation"))})
	store := &mergestack.FileStore{Dir: filepath.Join(dir, "merge-train-stacks")}
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	if err := store.Save("acme/widget:main", mergestack.Stack{
		Base: "main", BaseTree: "tree1",
		Slots:   []mergestack.Slot{{Number: 11, Head: "h11", Method: "squash", Ref: "hive-train/main/1/1", Commit: "c1", Tree: "t1", BuiltAt: now}},
		Metrics: mergestack.Metrics{Rounds: 3, Merged: 5, RefsBuilt: 9, RefsWasted: 2, Ejected: 1, HeadsPushed: 0},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Save("acme/other:release", mergestack.Stack{
		Base:    "release",
		Metrics: mergestack.Metrics{Rounds: 1, Merged: 1, RefsBuilt: 1},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Save("acme/empty:v6", mergestack.Stack{}); err != nil {
		t.Fatal(err)
	}
	ledgers, err := engine.MergeTrainStackLedgers()
	if err != nil {
		t.Fatal(err)
	}
	want := []MergeTrainStackLedger{
		{Repo: "acme/other", BaseRef: "release", Stack: mergestack.Stack{Base: "release", Metrics: mergestack.Metrics{Rounds: 1, Merged: 1, RefsBuilt: 1}}},
		{Repo: "acme/widget", BaseRef: "main", Stack: mergestack.Stack{
			Base: "main", BaseTree: "tree1",
			Slots:   []mergestack.Slot{{Number: 11, Head: "h11", Method: "squash", Ref: "hive-train/main/1/1", Commit: "c1", Tree: "t1", BuiltAt: now}},
			Metrics: mergestack.Metrics{Rounds: 3, Merged: 5, RefsBuilt: 9, RefsWasted: 2, Ejected: 1},
		}},
	}
	if !reflect.DeepEqual(ledgers, want) {
		t.Fatalf("ledgers:\n got %+v\nwant %+v", ledgers, want)
	}
}

// TestMergeTrainStackLedgersPausedBaseCountsAsContent keeps a base whose only
// remaining state is a pause: its totals and pause reason are what an
// operator following the stack needs.
func TestMergeTrainStackLedgersPausedBaseCountsAsContent(t *testing.T) {
	dir := t.TempDir()
	engine := New(nil, Options{BasePreparation: NewBasePreparationStore(filepath.Join(dir, "base-preparation"))})
	store := &mergestack.FileStore{Dir: filepath.Join(dir, "merge-train-stacks")}
	paused := mergestack.Stack{Base: "main", PausedUntil: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC).Add(time.Hour), PausedWhy: "no proof within 1h30m0s: build"}
	if err := store.Save("acme/widget:main", paused); err != nil {
		t.Fatal(err)
	}
	ledgers, err := engine.MergeTrainStackLedgers()
	if err != nil {
		t.Fatal(err)
	}
	if len(ledgers) != 1 || ledgers[0].Repo != "acme/widget" || ledgers[0].BaseRef != "main" || ledgers[0].Stack.PausedWhy != paused.PausedWhy {
		t.Fatalf("ledgers: %+v", ledgers)
	}
}

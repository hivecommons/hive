package dashboard

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/mergestack"
)

// stackReadoutServer is a covApiServer whose MergeTrainStacks reader serves
// the ledgers it is handed, so the readout test needs no state volume.
func stackReadoutServer(t *testing.T, ledgers []automerge.MergeTrainStackLedger) *Server {
	t.Helper()
	s := covApiServer(t)
	s.deps.MergeTrainStacks = func() ([]automerge.MergeTrainStackLedger, error) {
		return ledgers, nil
	}
	return s
}

// TestStageTrackerMergeTrainStacksProjectsLedgerWithSettings checks the
// readout an operator follows on the Activity Monitor: the refs being tested
// with their members, the repository's required checks and depth from the
// live settings, and the totals with the two comparison metrics — members
// merged per CI cycle and heads per merged pull request.
func TestStageTrackerMergeTrainStacksProjectsLedgerWithSettings(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	built := now.Add(-10 * time.Minute)
	s := stackReadoutServer(t, []automerge.MergeTrainStackLedger{{
		Repo: "acme/widget", BaseRef: "main",
		Stack: mergestack.Stack{
			Base: "main", BaseTree: "tree1",
			Slots: []mergestack.Slot{
				{Number: 11, Head: "h11", Method: "squash", Ref: "hive-train/main/9/1", Commit: "c1", Tree: "t1", Proven: true, ProvenAt: now, BuiltAt: built},
				{Number: 12, Head: "h12", Method: "squash", Ref: "hive-train/main/9/2", Commit: "c2", Tree: "t2", Waiting: "build", BuiltAt: built},
			},
			Metrics: mergestack.Metrics{Rounds: 4, Merged: 6, RefsBuilt: 10, RefsWasted: 3, Ejected: 1, HeadsPushed: 0},
		},
	}})
	s.deps.Config.AutoMerge.MergeTrain.Stack = config.MergeTrainStackConfig{
		Repos: []config.MergeTrainStackRepo{{Repo: "ACME/Widget", RequiredChecks: []string{"build", "test"}}},
		Depth: 2,
	}
	got := s.stageTrackerMergeTrainStacks(now)
	want := []StageTrackerMergeTrainStack{{
		Repo: "acme/widget", BaseRef: "main", Enabled: true,
		RequiredChecks: []string{"build", "test"}, Depth: 2,
		Slots: []StageTrackerMergeTrainStackSlot{
			{Number: 11, Position: 1, Ref: "hive-train/main/9/1", Proven: true, BuiltAt: built},
			{Number: 12, Position: 2, Ref: "hive-train/main/9/2", Waiting: "build", BuiltAt: built},
		},
		Rounds: 4, Merged: 6, RefsBuilt: 10, RefsWasted: 3, Ejected: 1, HeadsPushed: 0,
		MergesPerCycle: 1.5, HeadsPerMerged: 0,
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("readout:\n got %+v\nwant %+v", got, want)
	}
}

// TestStageTrackerMergeTrainStacksOptedOutAndPaused keeps the totals of a
// repository that is no longer opted in (Enabled false, no checks) and a
// pause that has lapsed (the next pass builds again, so the reason goes).
func TestStageTrackerMergeTrainStacksOptedOutAndPaused(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	s := stackReadoutServer(t, []automerge.MergeTrainStackLedger{
		{Repo: "acme/gone", BaseRef: "main", Stack: mergestack.Stack{
			Base: "main", Metrics: mergestack.Metrics{Rounds: 1, Merged: 2, RefsBuilt: 2},
		}},
		{Repo: "acme/widget", BaseRef: "dev", Stack: mergestack.Stack{
			Base: "dev", PausedUntil: now.Add(-time.Minute), PausedWhy: "no proof within 1h30m0s: build",
			Metrics: mergestack.Metrics{Rounds: 1, Merged: 1, RefsBuilt: 1},
		}},
	})
	s.deps.Config.AutoMerge.MergeTrain.Stack = config.MergeTrainStackConfig{}
	got := s.stageTrackerMergeTrainStacks(now)
	if len(got) != 2 {
		t.Fatalf("readout: %+v", got)
	}
	if got[0].Enabled || got[0].RequiredChecks != nil || got[0].Depth != 0 || got[0].MergesPerCycle != 2 {
		t.Fatalf("opted-out row: %+v", got[0])
	}
	if got[1].PausedWhy != "" {
		t.Fatalf("lapsed pause still named: %+v", got[1])
	}
	if got[1].MergesPerCycle != 1 {
		t.Fatalf("paused row: %+v", got[1])
	}
}

// TestStageTrackerMergeTrainStacksWithoutReader keeps the readout absent
// when no ledger reader is wired (a bare hive, or a test Dependencies): the
// monitor shows nothing rather than guessing.
func TestStageTrackerMergeTrainStacksWithoutReader(t *testing.T) {
	s := covApiServer(t)
	if got := s.stageTrackerMergeTrainStacks(time.Now()); got != nil {
		t.Fatalf("readout without reader: %+v", got)
	}
	s.deps.MergeTrainStacks = func() ([]automerge.MergeTrainStackLedger, error) {
		return nil, errors.New("ledger unreadable")
	}
	if got := s.stageTrackerMergeTrainStacks(time.Now()); got != nil {
		t.Fatalf("readout on unreadable state: %+v", got)
	}
}

package dashboard

import (
	"reflect"
	"testing"
)

// Two pairs that share files and three pull requests that share none are two
// trains of two and three on their own, not one train of seven
// (hivecommons/hive#28277).
func TestMergeWaitingSplitsTheLineIntoItsRealTrains(t *testing.T) {
	items := []StageTrackerItem{
		trainRow(1, "v6"), trainRow(2, "v6"), trainRow(3, "v6"), trainRow(4, "v6"),
		trainRow(5, "v6"), trainRow(6, "v6"), trainRow(7, "v6"), trainRow(8, "v5"), trainRow(9, "v6"),
	}
	items[8].ciRed = true                                                  // not waiting to merge
	items[3].MergeTrain = &StageTrackerMergeTrain{ID: "v6#3", Position: 2} // drawn in its own train, still waiting on the base
	files := map[int][]string{1: {"a", "b"}, 2: {"a", "b"}, 3: {"c"}, 4: {"c"}, 5: {"d"}, 6: {"e"}, 7: {"f"}, 8: {"a"}, 9: {"d"}}
	q := trainLine(2, 5, 1, 3, 6)
	q.refreshing, q.slots = []int{2, 5}, 6
	settle := func(files map[int][]string) *StageTrackerMergeWaiting {
		modes := []StageTrackerMergeTrainMode{{Repo: "acme/api", BaseRef: "v6"}}
		stageTrackerSettleTrains(modes, []StageTrackerPreparationQueue{q}, items, &fakeSharedFiles{files: files, why: "being read"}, nil)
		return modes[0].Waiting
	}
	want := &StageTrackerMergeWaiting{PRs: 7, Refreshing: []int{2, 5}, Slots: 6,
		Trains: []StageTrackerWaitingTrain{
			{PRs: []int{2, 1}, Total: 2, Files: []TrainSharedFile{{Path: "a", PRs: []int{1, 2}}, {Path: "b", PRs: []int{1, 2}}}},
			{PRs: []int{3, 4}, Total: 1, Files: []TrainSharedFile{{Path: "c", PRs: []int{3, 4}}}},
		}, Alone: []int{5, 6, 7}}
	if got := settle(files); !reflect.DeepEqual(got, want) {
		t.Fatalf("waiting = %+v\nwant      %+v", got, want)
	}
	// A shared member joins two pairs into one train, and a pull request whose
	// files are not known is said to be neither.
	files[5] = []string{"b", "c"}
	delete(files, 6)
	got := settle(files)
	if len(got.Trains) != 1 || !reflect.DeepEqual(got.Trains[0].PRs, []int{2, 5, 1, 3, 4}) || got.Trains[0].Total != 3 {
		t.Fatalf("trains = %+v, want one of five over three files", got.Trains)
	}
	if !reflect.DeepEqual(got.Alone, []int{7}) || len(got.Unread) != 1 || got.Unread[0].PR != 6 {
		t.Fatalf("alone = %v unread = %v, want 7 alone and 6 not known", got.Alone, got.Unread)
	}
}

package dashboard

import (
	"reflect"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// The mode comes from what the merge engine reported, never from a setting
// (hivecommons/hive#27656): no report reads one at a time, a served base
// with no train pull request open says so, and an open train pull request
// names its batch.
func TestMergeTrainModeOf(t *testing.T) {
	tests := []struct {
		name string
		live github.TrainLive
		want StageTrackerMergeTrainMode
	}{
		{"nothing reported", github.TrainLive{Repo: "acme/api", Base: "v6"},
			StageTrackerMergeTrainMode{Repo: "acme/api", BaseRef: "v6", Mode: mergeTrainModeOneAtATime, Text: "one at a time"}},
		{"reported, not served", github.TrainLive{Repo: "acme/api", Base: "v6", Reported: true, NotServedWhy: "not in auto_merge.train_pull_request", BatchSize: 2},
			StageTrackerMergeTrainMode{Repo: "acme/api", BaseRef: "v6", Mode: mergeTrainModeOneAtATime, Text: "one at a time"}},
		{"served, none open", github.TrainLive{Repo: "acme/api", Base: "v6", Reported: true, Served: true, BatchSize: 2},
			StageTrackerMergeTrainMode{Repo: "acme/api", BaseRef: "v6", Mode: mergeTrainModeBatchWaiting, Text: "tested together on a temporary branch · no batch under test now", BatchSize: 2}},
		{"batch under test", github.TrainLive{Repo: "acme/api", Base: "v6", Reported: true, Served: true, BatchSize: 5, Train: 90, Members: []int{7, 8}},
			StageTrackerMergeTrainMode{Repo: "acme/api", BaseRef: "v6", Mode: mergeTrainModeBatch, Text: "tested together on a temporary branch · batch of 2 · testing #7 + #8", TrainPR: 90, Members: []int{7, 8}, BatchSize: 2}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := mergeTrainModeOf(tc.live); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("mode = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// With an open train pull request the payload names the batch, marks its
// members and no other row, and links the train pull request; a base
// without one reads one at a time and marks nothing.
func TestStageTrackerMergeTrainModesMarksBatchMembers(t *testing.T) {
	client := github.NewClient("token", "acme", []string{"api"}, nil, "")
	client.SetTrainServing("acme/api", "v6", true, "", 2)
	client.SetOpenTrain("acme/api", "v6", 90, map[int]string{7: "h7", 8: "h8"})
	s := &Server{deps: &Dependencies{GHClient: client}}
	items := []StageTrackerItem{
		{Kind: "pr", Repo: "acme/api", Number: 7, BaseRef: "v6", URL: "https://github.com/acme/api/pull/7"},
		{Kind: "pr", Repo: "acme/api", Number: 8, BaseRef: "v6", URL: "https://github.com/acme/api/pull/8"},
		{Kind: "pr", Repo: "acme/api", Number: 9, BaseRef: "v6", URL: "https://github.com/acme/api/pull/9"},
		{Kind: "pr", Repo: "acme/api", Number: 3, BaseRef: "v5", URL: "https://github.com/acme/api/pull/3"},
		{Kind: "issue", Repo: "acme/api", Number: 1},
	}
	modes := s.stageTrackerMergeTrainModes(items)
	if len(modes) != 2 {
		t.Fatalf("modes = %+v, want one per base with a pull request", modes)
	}
	v6, v5 := modes[0], modes[1]
	if v6.Mode != mergeTrainModeBatch || v6.TrainPR != 90 || !reflect.DeepEqual(v6.Members, []int{7, 8}) || v6.URL != "https://github.com/acme/api/pull/90" {
		t.Fatalf("v6 mode = %+v, want the batch #7 + #8 in train pull request #90 with its link", v6)
	}
	if v5.Mode != mergeTrainModeOneAtATime || v5.TrainPR != 0 {
		t.Fatalf("v5 mode = %+v, want one at a time", v5)
	}
	for i, want := range []int{90, 90, 0, 0, 0} {
		if items[i].TrainBatch != want {
			t.Fatalf("item #%d train_batch = %d, want %d", items[i].Number, items[i].TrainBatch, want)
		}
	}
	client.SetOpenTrain("acme/api", "v6", 0, nil)
	if got := s.stageTrackerMergeTrainModes(items)[0]; got.Mode != mergeTrainModeBatchWaiting {
		t.Fatalf("v6 mode after the train = %+v, want served with no batch under test", got)
	}
}

// The board carries the engine's sentence on trains or one at a time
// (hivecommons/hive#28920).
func TestMergeTrainModeCarriesTheEnginesChoice(t *testing.T) {
	const says = "Merging one at a time: checks take about 22 minutes, so a train would be slower (measured on the last 10 green pull requests)."
	client := github.NewClient("token", "acme", []string{"api"}, nil, "")
	client.SetTrainServing("acme/api", "v6", false, says, 5)
	client.SetTrainChoice("acme/api", "v6", says)
	if m := mergeTrainModeOf(client.TrainLive("acme/api", "v6")); m.Choice != says || m.Mode != mergeTrainModeOneAtATime {
		t.Fatalf("mode = %+v, want one at a time with the reason", m)
	}
}

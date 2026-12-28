package automerge

// hivecommons/hive#27720: on a base the hive lands with merge trains, the
// self-satisfaction pass never writes the labels Tide merges on — an
// approval that writes them hands the pull request to Tide, whose merge
// moves the base and voids every train on it. The approval the pass stands
// for becomes the Tide hold label instead, and the label comes off when
// the pull request leaves the merge stages or the setting no longer serves
// the base.

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// trainHoldPolicy is a train pull request policy serving acme/widget.
func trainHoldPolicy() func() TrainPullRequestPolicy {
	return func() TrainPullRequestPolicy {
		return TrainPullRequestPolicy{Enabled: true, Repos: map[string]bool{"acme/widget": true}}
	}
}

func TestSelfSatisfyPassAppliesTideHoldOnTrainBase(t *testing.T) {
	engine, transport, _, events := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{
		{Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean"},
		// #8 already wears the hold label: the pass must not write it again.
		{Number: 8, Labels: []string{"author/hive", selfSatisfyTestStage, github.TrainPRTideHoldLabel}, Mergeable: "clean"},
	}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
	engine.trainPullRequestPolicy = trainHoldPolicy()

	result, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("pass error = %v", err)
	}
	if result.Applied != 1 || result.Skipped != 1 {
		t.Fatalf("applied = %d, skipped = %d, want 1 applied and 1 already holding", result.Applied, result.Skipped)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.calls) != 1 {
		t.Fatalf("label writes = %d, want one", len(transport.calls))
	}
	call := transport.calls[0]
	if call.Repo != "acme/widget" || call.Number != 7 || len(call.Labels) != 1 || call.Labels[0] != github.TrainPRTideHoldLabel {
		t.Fatalf("label call = %+v, want acme/widget#7 [%s]", call, github.TrainPRTideHoldLabel)
	}
	if len(*events) != 1 || (*events)[0].Number != 7 || len((*events)[0].Labels) != 1 || (*events)[0].Labels[0] != github.TrainPRTideHoldLabel {
		t.Fatalf("audit events = %+v, want one naming the tide hold", *events)
	}
}

// selfSatisfyRemovedTideHold returns the pull requests whose tide hold
// label the pass took off.
func selfSatisfyRemovedTideHold(api *selfSatisfyAPI) []int {
	var out []int
	for _, path := range api.labelRemovals {
		// DELETE /repos/acme/widget/issues/<n>/labels/hive%2Fmerge-train
		rest := strings.TrimPrefix(path, "/repos/acme/widget/issues/")
		number, _ := strconv.Atoi(strings.Cut(rest, "/"))
		if number > 0 {
			out = append(out, number)
		}
	}
	return out
}

func TestSelfSatisfyPassHygieneTakesTideHoldOff(t *testing.T) {
	tests := []struct {
		name    string
		served  bool
		labels  []string
		removed []int
	}{
		{
			name:    "left the merge stages",
			served:  true,
			labels:  []string{"author/hive", "stage/050-review-pending", github.TrainPRTideHoldLabel},
			removed: []int{7},
		},
		{
			name:    "the setting no longer serves the base",
			served:  false,
			labels:  []string{"author/hive", selfSatisfyTestStage, github.TrainPRTideHoldLabel},
			removed: []int{7},
		},
		{
			name:   "at the merge stages on a served base the label stays",
			served: true,
			labels: []string{"author/hive", selfSatisfyTestStage, github.TrainPRTideHoldLabel},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			engine, _, api, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{
				{Number: 7, Labels: tc.labels, Mergeable: "clean"},
			}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
			if tc.served {
				engine.trainPullRequestPolicy = trainHoldPolicy()
			}
			if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
				t.Fatalf("pass error = %v", err)
			}
			api.mu.Lock()
			defer api.mu.Unlock()
			removed := selfSatisfyRemovedTideHold(api)
			if len(removed) != len(tc.removed) {
				t.Fatalf("tide hold taken off %v, want %v", removed, tc.removed)
			}
			for i, number := range tc.removed {
				if removed[i] != number {
					t.Fatalf("tide hold taken off %v, want %v", removed, tc.removed)
				}
			}
		})
	}
}

// The hygiene must leave the label on a member of the base's open train
// pull request even when its stage label lags behind the session.
func TestSelfSatisfyPassHygieneKeepsTrainMemberLabel(t *testing.T) {
	engine, _, api, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{
		{Number: 7, Labels: []string{"author/hive", "stage/050-review-pending", github.TrainPRTideHoldLabel}, Mergeable: "clean"},
	}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
	engine.trainPullRequestPolicy = trainHoldPolicy()
	engine.trainPRSetSession(trainPRSessionKey("acme", "widget", "v5"), &trainPRSession{
		Number: 90, Base: "v5", Members: []trainPRMemberRef{{PR: 7, Head: "head7"}},
	})

	if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
		t.Fatalf("pass error = %v", err)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if removed := selfSatisfyRemovedTideHold(api); len(removed) != 0 {
		t.Fatalf("tide hold taken off %v, want none: the open train carries #%d", removed, 7)
	}
}

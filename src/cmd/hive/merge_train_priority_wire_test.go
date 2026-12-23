package main

import (
	"io"
	"log/slog"
	"testing"
)

// Both stage drivers hand the merge train the hive's one priority-items
// classifier (hivecommons/hive#26438). If only one did, the two would
// write different classes on the tickets of one base's line.
func TestStageDriversWirePriorityItems(t *testing.T) {
	engine, _ := optionsFieldsSet(t, "main.go", "bootAgentsWith", "autoMergeOpts")
	if !engine["PriorityItems"] {
		t.Fatalf("bootAgentsWith does not set autoMergeOpts.PriorityItems: the engine loop's merge train cannot see priority items")
	}
	governor, _ := optionsFieldsSet(t, "main_sweeps.go", "governorAutoMergeOptions", "opts")
	if !governor["PriorityItems"] {
		t.Fatalf("governorAutoMergeOptions does not set opts.PriorityItems: the governor sweep's merge train cannot see priority items")
	}
	redirectReviewPaths(t)
	opts := governorAutoMergeOptions(bootAgentsConfig(), nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if opts.PriorityItems == nil {
		t.Fatal("governorAutoMergeOptions returned a nil PriorityItems")
	}
	// No dashboard server: the classifier is nil, which is inactive, not a panic.
	if opts.PriorityItems().Active() {
		t.Fatal("with no dashboard server the priority-items classifier must be inactive")
	}
}

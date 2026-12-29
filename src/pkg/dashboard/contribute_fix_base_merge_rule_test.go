package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/github"
)

// TestFixPRInstructionBaseMergeOnlyWhenNeeded pins hivecommons/hive#28198:
// every fix-pr task tells the worker to leave a pull request that is only
// behind its base alone, and still to resolve a real conflict.
func TestFixPRInstructionBaseMergeOnlyWhenNeeded(t *testing.T) {
	own := WSFixPR{Repo: "o/r", Number: 1, HeadSHA: "0123456789abcdef", FailingChecks: []string{"build"}}
	rerouted := own
	rerouted.RerouteFrom = "alice"
	released := rerouted
	released.ReleasedToQueue = true
	for name, prs := range map[string][]WSFixPR{
		"own": {own}, "rerouted": {rerouted}, "released": {released}, "several": {own, {Repo: "o/r", Number: 2}},
	} {
		for _, mode := range []fixqueue.Mode{fixqueue.ModeBoundary, fixqueue.ModeSpawn, fixqueue.ModePreempt} {
			text := fixPRInstruction(prs, mode)
			for _, want := range []string{
				"do NOT merge or rebase onto the base only because the PR is behind it",
				"the PR conflicts with it (GitHub reports `mergeable_state` `dirty`), and then resolve the conflicts",
				"a failing check on the PR is already fixed on the base",
			} {
				if !strings.Contains(text, want) {
					t.Errorf("%s/%s: missing %q", name, mode, want)
				}
			}
		}
	}
	if text := fixPRLentPushInstruction(own); strings.Contains(text, "to pick up the base branch, merge it") {
		t.Errorf("the lent-push task still invites a base merge without a reason: %s", text)
	}
}

// TestFixPRInstructionKeepsConflictAndQueueAsks: a conflict ask still reaches
// the worker, the rule lets it through, and the merge-queue line stays.
func TestFixPRInstructionKeepsConflictAndQueueAsks(t *testing.T) {
	const conflict = "the branch conflicts with its base: merge the base in and resolve the conflicts"
	text := fixPRInstruction([]WSFixPR{{Repo: "o/r", Number: 1, BaseRef: "main", QueueGated: true, ReviewAsks: []string{conflict}}}, fixqueue.ModeBoundary)
	for _, want := range []string{conflict, github.QueueGatedBaseSyncNote("main"), "a line of this task about this PR asks for it"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q", want)
		}
	}
}

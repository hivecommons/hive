package automerge

// The workflow-path fence's standing on a head, and the ruling that keeps
// its owner-approval ask alive over a red optional check
// (hivecommons/hive#29149, Danathar/arch-bootc#923): a check the base does
// not require often cannot pass before the merge at all, so it must not
// send the head to the fixing stage and hide the ask behind "the hive is
// fixing this head" — the owner asked to approve the head is the one who
// can weigh it.

import (
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// workflowFenceManual reports whether a workflow-path PR at this head is
// one a person must merge: the owner-approval release is off, or the lane
// has learnt the App cannot merge the head (unauthorized merge-workflow-path).
func (c *Engine) workflowFenceManual(owner, repo string, number int, headSHA string) bool {
	if c == nil {
		return true
	}
	if !c.currentContributorLanePolicy().OwnerApprovalReleasesWorkflowFence {
		return true
	}
	return c.unauthorizedStep(owner, repo, number, headSHA) == unauthorizedStepMergeWorkflowPath
}

// approvalOverOptionalRed reports whether every red check the route would
// send the head to its author for is one the base's required set does not
// hold, so the workflow-fence approval ask can keep the PR. A base that
// requires no check by name has no optional one either: every red check counts
// there and is fixed first (hivecommons/hive#29211). A required set or a digest
// that could not be read keep today's fixing route, and a fork-guard or held
// check is skipped the way the route itself skips it. A head with no red
// check needs no flag: nothing sends it to a repair stage.
func approvalOverOptionalRed(e stagelabels.Evidence, required map[string]bool) bool {
	if !e.Checks.Known || len(required) == 0 {
		return false
	}
	sawRed := false
	for _, name := range e.Checks.Red {
		if slices.Contains(e.ForkGuard, name) || slices.Contains(e.HeldChecks, name) {
			continue
		}
		sawRed = true
		if required[strings.TrimSpace(name)] {
			return false
		}
	}
	return sawRed
}

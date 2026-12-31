package automerge

// The workflow-path fence's standing on a head. Its owner-approval ask stays
// alive over a red optional check (hivecommons/hive#29149): the ruling is
// stagelabels.Evidence.OnlyOptionalRed, which since #29211 also counts a base
// that requires no check by name as having no optional red either.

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

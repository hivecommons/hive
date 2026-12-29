package dashboard

import (
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// OwnershipReasonWorkflowRunsHeld: a PR the stage pass parked at
// stage/085-needs-decision because GitHub holds the workflow runs on its
// head behind its approve-workflows gate and the hive's approval policy did
// not approve them (stage reason prstage.WorkflowRunsHeldPrefix). No
// required check reports until a maintainer reviews the change and clicks
// Approve and run, so the row names that step where parked_needs_decision
// would only say "parked" (hivecommons/hive#22870).
const OwnershipReasonWorkflowRunsHeld = "workflow_runs_held"

func init() {
	ownershipReasonVerbs[OwnershipReasonWorkflowRunsHeld] = OwnershipVerbDecide
}

// workflowRunsHeldOwnership is the your-turn decision of a PR whose 085
// park reason (the stage record's, for its current head) names held
// workflow runs; ok is false for any other reason.
func workflowRunsHeldOwnership(reason string) (Ownership, bool) {
	base, _ := stagelabels.HumanApprovedReason(reason)
	ids, ok := stageengineprstage.ParseWorkflowRunsHeld(base)
	if !ok {
		return Ownership{}, false
	}
	return yourTurn(OwnershipReasonWorkflowRunsHeld, "GitHub is holding "+decisionHeldRunsWords(ids)+" on this head for a maintainer's approval, and the hive does not approve them on its own. Review the change, then press Allow CI to run on the Activity monitor (or Approve and run on GitHub), or close it."), true
}

// prWorkflowRunsHeldOwnership decides a non-draft PR carrying the 085
// label whose stage reason names held workflow runs (env.prParkReason).
func prWorkflowRunsHeldOwnership(pr github.PullRequest, env ownershipEnv) (Ownership, bool) {
	if pr.Draft || env.prParkReason == nil || !labelSet(pr.Labels)[config.PRNeedsDecisionStageLabel] {
		return Ownership{}, false
	}
	return workflowRunsHeldOwnership(env.prParkReason(pr))
}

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
	return yourTurn(OwnershipReasonWorkflowRunsHeld, "GitHub is holding "+decisionHeldRunsWords(ids)+" on this head for a maintainer's approval, and the hive does not approve them on its own. Review the change, then click Approve and run on GitHub (or approve it on the Activity monitor), or close it."), true
}

// prWorkflowRunsHeldOwnership decides a non-draft PR carrying the 085
// label whose stage reason names held workflow runs (env.prParkReason).
func prWorkflowRunsHeldOwnership(pr github.PullRequest, env ownershipEnv) (Ownership, bool) {
	if pr.Draft || env.prParkReason == nil || !labelSet(pr.Labels)[config.PRNeedsDecisionStageLabel] {
		return Ownership{}, false
	}
	return workflowRunsHeldOwnership(env.prParkReason(pr))
}

// restageParkedPROwnership re-decides, on a repository a webhook patch just
// changed, every open PR whose patched labels now carry
// stage/085-needs-decision while its stored decision is neither your turn
// nor waiting elsewhere. The decisions were made when the snapshot was
// built; a PR the stage pass moved to 085 after that (it re-parks a PR
// whose runs GitHub still holds minutes after each review pass) kept the
// earlier stage's "not your turn", and the Overview card read
// unexplained:stage_085_not_your_turn until the next full refresh
// (hivecommons/hive#22870). The full pass gives such a PR the parking
// label's decision, so this gives the same: the held-runs or bot
// optional-red decision its stage reason names, else parked_needs_decision.
// parkReason is the stage store's reason for a PR at 085 on its current
// head (prParkReasonFor). The map is copied before it is written: the
// previous snapshot shares it. Returns the number of decisions changed.
func restageParkedPROwnership(repo *FrontendRepo, parkReason func(github.PullRequest) string) int {
	if repo == nil {
		return 0
	}
	repoName := overviewRepoName(*repo)
	var next map[string]Ownership
	changed := 0
	for _, entry := range frontendRepoPRs(*repo, false) {
		pr := entry.pr
		if pr.Draft || !labelSet(pr.Labels)[config.PRNeedsDecisionStageLabel] {
			continue
		}
		key := ownershipKey(ownershipKindPR, pr.Number)
		if cur, ok := repo.Ownership[key]; ok && (cur.YourTurn || cur.WaitingElsewhere) {
			continue
		}
		pr.Repo = nonEmpty(pr.Repo, repoName)
		reason := ""
		if parkReason != nil {
			reason = parkReason(pr)
		}
		decision := parkedOwnership(config.DefaultNeedsDecisionLabel)
		if held, ok := workflowRunsHeldOwnership(reason); ok {
			decision = held
		} else if check, ok := botPROptionalRedHandoff(pr, stagelabels.NeedsDecision, reason, pr.HeadSHA); ok {
			decision = yourTurn(OwnershipReasonBotPROptionalRed, botPROptionalRedReason(check))
		}
		if next == nil {
			next = make(map[string]Ownership, len(repo.Ownership)+1)
			for k, v := range repo.Ownership {
				next[k] = v
			}
		}
		next[key] = withSuppressedStageNote(decision, entry.wire.SuppressedStage)
		changed++
	}
	if next != nil {
		repo.Ownership = next
	}
	return changed
}

// prParkReasonLive is prParkReasonFor over the server's configured org.
func (s *Server) prParkReasonLive() func(github.PullRequest) string {
	org := ""
	if s != nil && s.deps != nil && s.deps.Config != nil {
		org = s.deps.Config.Project.Org
	}
	return prParkReasonFor(org)
}

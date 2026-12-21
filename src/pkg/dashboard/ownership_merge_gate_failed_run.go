package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The merge step's CI gate (auto_merge.ci_awareness, block_on_failed_runs on
// by default) holds a pull request while the latest run of any workflow on its
// head failed, required or not (reason ci-failed-run:<workflow>=<conclusion>).
// The stage pass reads that reason as no CI problem and leaves the PR at
// stage/080-awaiting-merge-admission, which the Overview card files under
// "Will merge on its own". Nothing in the hive moves it: the transient re-run
// and the fix loop act only on a failing required check, a trusted bot's
// branch is never pushed to, and the bot_pr_optional_red hand-off covers only
// a bot PR a person merges (projectbluefin/utah-packages#1580 on knuckle,
// hivecommons/hive#25791). This rule puts that PR in the your-turn inbox.
// It is display only: no stage, gate, verdict or agent pass reads it, and it
// writes nothing.

// OwnershipReasonMergeGateFailedRun: the stage store has the PR at 080 on its
// current head with a ci-failed-run reason.
const OwnershipReasonMergeGateFailedRun = "merge_gate_failed_run"

func init() {
	ownershipReasonVerbs[OwnershipReasonMergeGateFailedRun] = OwnershipVerbReview
}

// prMergeGateReasonFor is prParkReasonFor for stage 080: the stage store's
// reason for a PR it has at stage/080-awaiting-merge-admission, or "" for any
// other stage, an unknown PR, or a record from an older head.
func prMergeGateReasonFor(org string) func(pr github.PullRequest) string {
	return func(pr github.PullRequest) string {
		store := adoptedPushStore()
		if store == nil || pr.Number <= 0 {
			return ""
		}
		repo := strings.TrimSpace(pr.Repo)
		if !strings.Contains(repo, "/") && strings.TrimSpace(org) != "" {
			repo = strings.TrimSpace(org) + "/" + repo
		}
		rec, ok := store.Get(stagelabels.Key(repo, pr.Number))
		if !ok || rec.Stage != stagelabels.AwaitingMergeAdmission {
			return ""
		}
		seen, head := strings.TrimSpace(rec.ActivityHead), strings.TrimSpace(pr.HeadSHA)
		if seen != "" && head != "" && !strings.EqualFold(seen, head) {
			return ""
		}
		return rec.Reason
	}
}

// mergeGateFailedRunOwnership is the your-turn decision for a PR the merge
// gate holds at 080 on a failed workflow run. A draft, or a PR with a hold or
// needs-human label, keeps its own decision.
func mergeGateFailedRunOwnership(pr github.PullRequest, env ownershipEnv) (Ownership, bool) {
	if env.prMergeGateReason == nil || pr.Draft {
		return Ownership{}, false
	}
	if escalation.HasNeedsHumanLabel(pr.Labels) || github.HasHoldLabel(pr.Labels) {
		return Ownership{}, false
	}
	runs, ok := strings.CutPrefix(strings.TrimSpace(env.prMergeGateReason(pr)), stageengineprstage.CIAwarenessReasonFailedRun+":")
	runs = strings.TrimSpace(runs)
	if !ok || runs == "" {
		return Ownership{}, false
	}
	return yourTurn(OwnershipReasonMergeGateFailedRun, mergeGateFailedRunText(runs)), true
}

// mergeGateFailedRunText is the decision's reason, naming the failed runs as
// the gate recorded them.
func mergeGateFailedRunText(runs string) string {
	return "The merge gate holds this PR: the latest run of a workflow on its head failed (`" + runs + "`), and the hive merges only once every run on the head is green. No required check is red, so the hive will not re-run or fix it. Open the failed run on GitHub: if the failure is not this change's (an outage or a flaky job), re-run its failed jobs; otherwise push a fix, or close or hold the PR."
}

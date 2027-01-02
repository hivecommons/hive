package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// OwnershipReasonBotPROptionalRed: another bot's PR (a dependency bump, a
// workflow's promotion PR) that only a person merges, which the stage pass
// parked at stage/085-needs-decision because the only red checks on its
// head failed and are ones the base branch does not require (stage reason
// stagelabels.LaneReasonBotAuthorOptionalRedPrefix). The person has to
// merge it, the merge-request relay refuses a PR with any failed check,
// and the hive won't fix a bot's branch, so a person decides: merge it by hand
// if the failure is acceptable, or close or hold the update.
//
// The row follows the stage pass's decision for the current head, never
// the raw CI facts: a bot's PR the sweep lanes merge on their own (they
// gate on required checks only) is not a person's work. It names the
// check where parked_needs_decision would not, and it stays the same
// decision while the check re-runs on that head, as the stage pass keeps
// the park then.
const OwnershipReasonBotPROptionalRed = "bot_pr_optional_red"

func init() {
	ownershipReasonVerbs[OwnershipReasonBotPROptionalRed] = OwnershipVerbDecide
}

// botPROptionalRedReason is the decision's reason, naming the red check.
func botPROptionalRedReason(check string) string {
	what := "Only a check the base branch does not require is red"
	if check = strings.TrimSpace(check); check != "" {
		what = "Only the non-required check `" + check + "` is red"
	}
	return what + "; this PR needs a person to merge it, the merge-request relay refuses a PR with any failed check, and the hive won't fix a bot's branch. Merge it by hand if the failure is acceptable, or close or hold the update."
}

// botPROptionalRedHandoff returns the check the stage pass named when it
// parked pr for this rule. stage and reason are the stage record's, and
// head is the head the pass last saw ("" when unknown). The your-turn row
// and the Overview card both use it, so they apply the same exclusions.
// The stage pass vetted the author (another bot, by its dependency-bot,
// review.bot_authors and trusted_bot_authors rules) before it wrote the
// reason, so only cheap exclusions are read here:
//   - the record is at 085 with a stagelabels.LaneReasonBotAuthorOptionalRedPrefix
//     reason for this head;
//   - not this hive's App, agents or a contributor agent, and not
//     hive-attributed;
//   - not a draft, not parked with needs-human, hold or do-not-merge, not
//     conflicting, and no required check reported red on the head.
func botPROptionalRedHandoff(pr github.PullRequest, stage stagelabels.Stage, reason, head string) (string, bool) {
	if stage != stagelabels.NeedsDecision {
		return "", false
	}
	check, ok := stagelabels.ParseBotAuthorOptionalRed(reason)
	if !ok {
		return "", false
	}
	if seen, current := strings.TrimSpace(head), strings.TrimSpace(pr.HeadSHA); seen != "" && current != "" && !strings.EqualFold(seen, current) {
		return "", false
	}
	if pr.Draft || prAgentRole(pr) != "" || pr.AppAuthored || pr.HiveAttributed {
		return "", false
	}
	if kind, _ := stageTrackerAuthorKind(pr.Labels, pr.Author, pr.AppAuthored, pr.HiveAttributed, stageTrackerRelayPushed(pr)); kind == authorKindHive || kind == authorKindClanker {
		return "", false
	}
	labels := labelSet(pr.Labels)
	if escalation.HasNeedsHumanLabel(pr.Labels) || github.HasHoldLabel(pr.Labels) || labels["do-not-merge"] || labels["needs-rebase"] {
		return "", false
	}
	if pr.Mergeable == github.MergeableNo || (pr.Protection != nil && len(pr.Protection.FailingRequiredChecks) > 0) {
		// A conflict, or a required check now reported red on the head:
		// the pass ends the park on its next look, and the red required
		// check keeps its own row meanwhile.
		return "", false
	}
	switch strings.ToLower(strings.TrimSpace(pr.MergeableState)) {
	case "dirty", "conflicting":
		return "", false
	}
	return check, true
}

// botPROptionalRedOwnership is the your-turn decision for such a PR, read
// from the stage store's reason for its current head (env.prParkReason,
// which answers only for a PR the store has at 085 on that head). Another
// 085 park (a fork guard, an unauthorized step, a reviewer's question)
// carries another reason and is left to its own rule.
func botPROptionalRedOwnership(pr github.PullRequest, env ownershipEnv) (Ownership, bool) {
	if env.prParkReason == nil {
		return Ownership{}, false
	}
	check, ok := botPROptionalRedHandoff(pr, stagelabels.NeedsDecision, env.prParkReason(pr), pr.HeadSHA)
	if !ok {
		return Ownership{}, false
	}
	return yourTurn(OwnershipReasonBotPROptionalRed, botPROptionalRedReason(check)), true
}

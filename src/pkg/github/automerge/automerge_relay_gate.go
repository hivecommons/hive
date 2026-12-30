package automerge

// Merge-request relay gate.
//
// Agents land PRs through the merge-request relay (hive-merge → the
// merge-request watcher → MergePR as the App). The relay's own gates are the
// agent's authority, the governor's merge-eligible list at a pinned head,
// labels and positive CI confirmation. None of those is the CONTRIBUTOR-LANE
// policy: who the author is, which tier the operator granted them, whether
// the head soaked. Live on hivecommons/docs#401 (2026-10-20) an
// untrusted-tier contributor's PR, green at stage/060 with
// contributor-lane:claim-tier-untrusted on it, was merged within minutes
// because a scanner asked the relay — the lane that would have refused it
// never got a say. RelayMergeRefusal gives it one: the relay asks this
// engine, and the engine answers with the same evaluation the sweep runs.

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

// RelayMergeRefusalPrefix starts every contributor-lane refusal the relay
// records, so the result file, the audit trail and the log can be grepped
// for one thing.
const RelayMergeRefusalPrefix = "contributor-lane policy refuses the merge relay"

// RelayLaneReasonDisabled / RelayLaneReasonRepoNotAllowed are the relay-only
// skip reasons for a lane the operator turned off or scoped to other repos:
// the sweep never evaluates such a PR, so it has no reason of its own. They
// are exported so the merge classifier can tell these permanent refusals
// (no Hive lane merges the PR) from temporary ones.
const (
	RelayLaneReasonDisabled       = contributorLaneReasonPrefix + "disabled"
	RelayLaneReasonRepoNotAllowed = contributorLaneReasonPrefix + "repo-not-allowed"
)

const (
	relayLaneReasonDisabled = RelayLaneReasonDisabled
	relayLaneReasonRepo     = RelayLaneReasonRepoNotAllowed
	relayLaneReasonHead     = "head-changed-since-request"
)

// The queue rejected this head again on the same base tip.
const relayQueueRejectedDetail = " (the merge queue rejected this head again on the same base; push a fix or wait for the retry)"

// RelayMergeRefusal decides whether the merge-request relay may land
// displayRepo#number at expectSHA under the lane policy the auto-merge
// sweeps apply. It returns "" when the merge may proceed, a refusal naming
// the gate otherwise, and an error when the evidence could not be read (the
// relay fails closed on it through its bounded retry path). An error that is a
// *hgithub.TrainHoldError is a wait: the merge would void the open train.
//
// A head the merge queue rejected repeatedly is refused whoever wrote it, as
// every lane holds it until the slow retry, a new head or an approval.
//
// When the PR author is the App itself, an operator-listed trusted bot, or
// holds the trusted-author role in the dashboard allowlist, the merge may
// proceed once no linked issue holds it, no decision is owed on the head and
// an owner approved any workflow-file edit on it (relayPersonGateRefusal) and the head satisfies
// auto_merge.require_current_base (relayCurrentBaseRefusal); the relay's own
// checks cover the rest.
// Any other author is a contributor, and the request is allowed only when
// evaluateContributorLanePR — tier admission, author association, diff
// fences, labels, review verdict, CI with min_head_age, soak, human-merge
// paths — finds nothing outstanding, exactly as the contributor-lane sweep
// would have merged it on its next tick.
func (c *Engine) RelayMergeRefusal(ctx context.Context, displayRepo string, number int, expectSHA string) (string, error) {
	if !c.ready() {
		return "", hgithub.ErrNoGitHubClient
	}
	owner, repo := c.transport.SplitRepo(displayRepo)
	caller := hgithub.WithRESTCaller(ctx, "hive:merge_relay_lane_gate")
	pr, _, err := c.gh.PullRequests.Get(caller, owner, repo, number)
	if err != nil {
		return "", fmt.Errorf("%s#%d could not be fetched to check the lane policy (fail closed): %w", displayRepo, number, err)
	}
	refusal, err := c.relayLaneRefusal(ctx, displayRepo, owner, repo, number, expectSHA, pr)
	if err != nil || refusal != "" {
		return refusal, err
	}
	return "", c.relayTrainHold(ctx, owner, repo, pr)
}

// relayTrainHold holds a relayed merge that would void the train open on its
// base, by the rule the lanes apply (trainPRLandsBeside). The lanes waited
// while the relay merged such pull requests, and the train was thrown away
// (hivecommons/hive#28780). It is a wait and not a refusal: the caller gets a
// *hgithub.TrainHoldError and keeps the request queued.
func (c *Engine) relayTrainHold(ctx context.Context, owner, repo string, pr *gh.PullRequest) error {
	base := pr.GetBase().GetRef()
	s := c.trainPRSessionFor(trainPRSessionKey(owner, repo, base))
	if s == nil || !c.trainPRServesBase(owner, repo, base) || c.trainPRLandsBeside(ctx, nil, owner, repo, s, pr) {
		return nil
	}
	return &hgithub.TrainHoldError{Train: s.Number, Number: pr.GetNumber(), Outside: c.trainPRHoldReason(owner, repo, pr.GetNumber(), "") == ""}
}

// relayLaneRefusal is RelayMergeRefusal's lane policy on the pull request it
// read.
func (c *Engine) relayLaneRefusal(ctx context.Context, displayRepo, owner, repo string, number int, expectSHA string, pr *gh.PullRequest) (string, error) {
	if c.integrationExecution != nil {
		decision, routeErr := c.integrationExecution(ctx, owner+"/"+repo, pr, nil)
		if routeErr != nil {
			return decision.Reason, routeErr
		}
		if decision.Authority != "" {
			reason := decision.Reason
			if reason == "" {
				reason = "selected execution authority handles admission; relay cannot merge or jump the queue"
			}
			return reason, nil
		}
	}
	author := hgithub.SafeGetLogin(pr.GetUser())
	if r, ok := c.nativeQueueRejection(owner+"/"+repo, number, pr.GetHead().GetSHA()); ok && r.repeated {
		return RelayMergeRefusalPrefix + " for @" + author + "'s PR: " + nativeQueueReasonRejectedRepeatedly + relayQueueRejectedDetail, nil
	}
	// CI awareness (auto_merge.ci_awareness) applies to every author: a
	// relay merge of the hive's own or a trusted author's PR must not land
	// while a workflow run on the head is running or failed either.
	if reason, err := c.ciAwarenessMergeGate(ctx, owner, repo, pr, pr.GetHead().GetSHA()); err != nil {
		return "", fmt.Errorf("%s#%d workflow runs could not be read (%s; fail closed): %w", displayRepo, number, reason, err)
	} else if reason != "" {
		return relayMergeRefusal(author, "", c.currentContributorLanePolicy(), reason, 0, ""), nil
	}
	if _, hiveAuthored := c.sweepLaneForAuthor(author); hiveAuthored {
		if refusal, err := c.relayPersonGateRefusal(ctx, displayRepo, owner, repo, author, pr); err != nil || refusal != "" {
			return refusal, err
		}
		return c.relayCurrentBaseRefusal(ctx, displayRepo, owner, repo, author, pr, stageLaneSelf, c.selfAuthoredLaneRunning())
	}
	if c.promotionLaneOwns(ctx, owner, repo, pr) {
		// The promotion lane merges it, through its own checks; the relay
		// does not, and the refusal says the hive will (not a hand merge).
		return relayMergeRefusal(author, "", c.currentContributorLanePolicy(), promotionLaneSkipReason, 0, ""), nil
	}
	trusted := c.currentTrustedAuthorPolicy()
	if decision := c.trustedAuthorDecision(author, trusted.RequireRole); decision.Allowed {
		c.info("merge relay lane gate: trusted-author role admits PR", "repo", displayRepo, "pr", number, "author", author, "role", decision.Role)
		if refusal, err := c.relayPersonGateRefusal(ctx, displayRepo, owner, repo, author, pr); err != nil || refusal != "" {
			return refusal, err
		}
		return c.relayCurrentBaseRefusal(ctx, displayRepo, owner, repo, author, pr, stageLaneTrusted, c.trustedSweepTakes(trusted, owner, repo))
	}
	policy := c.currentContributorLanePolicy()
	switch {
	case !policy.Enabled:
		return relayMergeRefusal(author, "", policy, relayLaneReasonDisabled, 0, ""), nil
	case !policy.repoAllowed(displayRepo):
		return relayMergeRefusal(author, "", policy, relayLaneReasonRepo, 0, ""), nil
	}
	ctx = contextWithExpectedCheckCache(ctx, newExpectedCheckCache())
	eval, reason, err := c.evaluateContributorLanePR(ctx, displayRepo, owner, repo, number, policy, true)
	if err != nil {
		return "", fmt.Errorf("%s#%d lane evidence unavailable (%s; fail closed): %w", displayRepo, number, reason, err)
	}
	if reason == "" && strings.TrimSpace(expectSHA) != "" && eval.headSHA != expectSHA {
		reason = relayLaneReasonHead
	}
	if reason == "" {
		c.info("merge relay lane gate: contributor lane admits PR", "repo", displayRepo, "pr", number, "author", author, "admitted_by", contributorLaneAdmitPath(eval.claim))
		return "", nil
	}
	if eval.soak > policy.Soak {
		policy.Soak = eval.soak
	}
	return relayMergeRefusal(author, eval.claim.ObservedTier, policy, reason, eval.soakRemaining, eval.soakNote), nil
}

// relayPersonGateRefusal runs the linked-issue gate, the decision gate and
// the workflow-file fence on a relayed merge of the hive's own, a trusted bot's or a trusted author's
// pull request, as the sweeps do before they merge one. The relay used to
// rely on the stage/085-needs-decision label these gates lead to, so a pull
// request not yet labelled could land (hivecommons/hive#27803). It returns
// "" when every gate passes, and an error when one could not be read.
func (c *Engine) relayPersonGateRefusal(ctx context.Context, displayRepo, owner, repo, author string, pr *gh.PullRequest) (string, error) {
	number := pr.GetNumber()
	ctx = hgithub.WithPRCommitList(ctx, owner, repo, number)
	reason, err := c.linkedIssueGate(ctx, owner, repo, pr)
	if err != nil {
		return "", fmt.Errorf("%s#%d linked issues could not be read (%s; fail closed): %w", displayRepo, number, reason, err)
	}
	if reason != "" {
		return RelayMergeRefusalPrefix + " for @" + author + "'s PR: " + reason +
			" (linked-issue gate: the auto-merge sweep refuses this head for the same reason)", nil
	}
	reason, err = c.decisionGate(ctx, displayRepo, owner, repo, pr, pr.GetHead().GetSHA())
	if err != nil {
		return "", fmt.Errorf("%s#%d decision gate could not be read (%s; fail closed): %w", displayRepo, number, reason, err)
	}
	if reason != "" {
		return RelayMergeRefusalPrefix + " for @" + author + "'s PR: " + reason +
			" (" + decisionGateConfigKey + ": a trusted merger must decide on this exact head)", nil
	}
	reason, err = c.workflowFenceGate(ctx, displayRepo, owner, repo, pr, pr.GetHead().GetSHA())
	if err != nil {
		return "", fmt.Errorf("%s#%d workflow-file fence could not be read (%s; fail closed): %w", displayRepo, number, reason, err)
	}
	if reason != "" {
		return RelayMergeRefusalPrefix + " for @" + author + "'s PR: " + reason +
			" (" + workflowFenceConfigKey + ": the PR edits " + contributorLaneFencedFileList + "; an owner must approve this exact head)", nil
	}
	return "", nil
}

// relayMergeRefusal renders the refusal the relay records: the lane's own
// skip reason first (so it matches the sweep log and the stage label), then
// what the operator can act on — the author, the tier the lane saw against
// require_tiers, and the soak — and that the lane merges the PR itself once
// every gate passes, so nobody re-requests it. soakLeft is the soak time
// left when reason is the soaking skip (the reason itself carries no
// countdown), 0 otherwise.
func relayMergeRefusal(author, observedTier string, policy ContributorLanePolicy, reason string, soakLeft time.Duration, soakNote string) string {
	var b strings.Builder
	b.WriteString(RelayMergeRefusalPrefix)
	if author != "" {
		b.WriteString(" for @" + author + "'s PR")
	}
	b.WriteString(": " + reason)
	switch {
	case reason == relayLaneReasonDisabled:
		b.WriteString(" (auto_merge.contributor_lane.enabled is false; a person must merge contributor PRs)")
	case reason == relayLaneReasonRepo:
		b.WriteString(" (this repo is outside auto_merge.contributor_lane.repos)")
	case strings.HasPrefix(reason, contributorLaneReasonSoaking):
		fmt.Fprintf(&b, " (auto_merge.contributor_lane soak is %s", policy.Soak)
		if soakNote != "" {
			// The adaptive soak (auto_merge.ci_awareness) set it.
			b.WriteString(", waiting: " + soakNote)
		}
		if soakLeft > 0 {
			fmt.Fprintf(&b, ", %s remaining", soakLeft.Round(time.Minute))
		}
		b.WriteString("; the lane merges it itself once the soak elapses)")
	case reason == promotionLaneSkipReason:
		b.WriteString(" (a branch-promotion pull request whose head tree is the protected source branch's; the self-authored sweep's promotion lane merges it itself)")
	case strings.HasPrefix(reason, "pending: head pushed "):
		b.WriteString(" (auto_merge.min_head_age; the lane merges it itself once the head is old enough)")
	case ciAwarenessRefusalDetail(reason) != "":
		b.WriteString(ciAwarenessRefusalDetail(reason))
	default:
		tier := strings.TrimSpace(observedTier)
		if tier == "" {
			tier = "none"
		}
		fmt.Fprintf(&b, " (author tier %q, require_tiers %s)", tier, strings.Join(sortedTierList(policy.RequireTiers), ", "))
	}
	return b.String()
}

func sortedTierList(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for tier, ok := range set {
		if ok {
			out = append(out, tier)
		}
	}
	sort.Strings(out)
	if len(out) == 0 {
		return []string{"(none)"}
	}
	return out
}

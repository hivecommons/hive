package main

import (
	"github.com/hivecommons/hive/pkg/cipressure"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// OPEN-PR BACKPRESSURE (hivecommons/hive#21371, pattern 8 of #21365).
//
// Agents file PRs faster than the review lane merges them, so the open queue
// only grows. When governor.max_open_hive_prs is set and the number of open
// hive-authored PRs has reached it, the cadence (governor) kicks of the
// filing agents are withheld, so targets converge on the review lane's merge
// rate. Reviewer-lane and adjudication-lane agents are exempt because they
// drain the queue (an adjudication ruling unparks the PRs holding the count
// up), and review-swarm, fix and workflow hand-off kicks are never gated:
// they are planned from existing PRs and are not new filing. Withheld kicks
// stay due and go out once merges bring the count back under the limit.

// countOpenHivePRs counts the open, non-draft PRs hive agents authored,
// whether under the App's login or a person's credentials (attribution
// trailer).
func countOpenHivePRs(actionable *github.ActionableResult) int {
	if actionable == nil {
		return 0
	}
	n := 0
	for _, pr := range actionable.PRs.Items {
		if pr.AppAuthored || pr.HiveAttributed {
			n++
		}
	}
	return n
}

// gateKickMessagesForOpenPRBackpressure withholds the kicks of non-exempt
// agents while open >= limit. A limit of zero or less turns the gate off.
// Order is preserved; withheld names agents once per withheld message.
func gateKickMessagesForOpenPRBackpressure(messages []scheduler.KickMessage, open, limit int, exempt func(agent string) bool) (kept []scheduler.KickMessage, withheld []string) {
	if limit <= 0 || open < limit {
		return messages, nil
	}
	for _, msg := range messages {
		if exempt != nil && exempt(msg.Agent) {
			kept = append(kept, msg)
			continue
		}
		withheld = append(withheld, msg.Agent)
	}
	return kept, withheld
}

// openPRBackpressureExempt reports the reviewer-lane and adjudication-lane
// agents under cfg. The adjudication lane is exempt beside the reviewers
// because it drains the queue too: its rulings unpark the PRs that hold the
// open count at the limit, so withholding its kicks would starve exactly the
// queue the gate protects (hivecommons/hive#28781).
func openPRBackpressureExempt(cfg *config.Config) func(agent string) bool {
	set := review.ReviewerAgentSet(cfg.Review.ReviewerAgents)
	return func(agent string) bool {
		capability := reviewAgentCapability(cfg, agent)
		return review.ReviewCapable(capability, set) || capability.Adjudicates
	}
}

// gateKickMessagesForCIPressure withholds new-PR kicks for repos whose CI is
// saturated in enforce mode (hivecommons/hive#22651): each kick for such a
// repo goes through gateKickMessagesForOpenPRBackpressure as if the open-PR
// limit were reached, so the same reviewer- and adjudication-lane exemption
// applies. A kick
// with no repo is gated while any enforced repo is saturated. Withheld kicks
// stay due and go out once the level drops.
func gateKickMessagesForCIPressure(messages []scheduler.KickMessage, saturated func(repo string) bool, exempt func(agent string) bool) (kept []scheduler.KickMessage, withheld []string) {
	if saturated == nil {
		return messages, nil
	}
	for _, msg := range messages {
		if !saturated(msg.Repo) {
			kept = append(kept, msg)
			continue
		}
		k, w := gateKickMessagesForOpenPRBackpressure([]scheduler.KickMessage{msg}, 1, 1, exempt)
		kept = append(kept, k...)
		withheld = append(withheld, w...)
	}
	return kept, withheld
}

// ciPressureSaturatedGate is the gate the eval cycle reads; a seam for tests.
var ciPressureSaturatedGate = cipressure.Default.Saturated

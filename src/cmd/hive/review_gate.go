package main

import (
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/evidence"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/review"
)

// reviewEvaluatedAuditAction is the audit-log action written once per review
// gate evaluation on the self-merge lane (hivecommons/hive#12592).
// Observation only.
const reviewEvaluatedAuditAction = "review_evaluated"

// reviewEvaluatedAuditDetail renders the audit-log detail for one evaluation:
// lane, would-hold, outcome code and enforce state.
func reviewEvaluatedAuditDetail(e automerge.ReviewGateEvaluation) string {
	detail := fmt.Sprintf("lane=%s would_hold=%t reason=%s enforce=%t head=%s", e.Lane, e.WouldHold, e.Outcome, e.Enforced, e.HeadSHA)
	if strings.TrimSpace(e.HumanApprover) != "" {
		detail += fmt.Sprintf(" human_approver=%s", e.HumanApprover)
	}
	if strings.TrimSpace(e.Overrode) != "" {
		detail += fmt.Sprintf(" overrode=%s", e.Overrode)
	}
	return detail
}

// selfMergeReviewGateVerdictFunc answers the self-merge review gate from the
// same durable review-verdicts.json the merge-eligibility gate reads
// (review.LoadArtifact + Artifact.HasAggregateApproval). An unreadable
// artifact reports Loaded=false, which the gate treats as no review bundle.
func selfMergeReviewGateVerdictFunc(logger *slog.Logger) automerge.ReviewGateVerdictFunc {
	return func(repo string, number int, headSHA string) automerge.ReviewGateVerdict {
		artifact, err := review.LoadArtifact("")
		if err != nil {
			if logger != nil {
				logger.Warn("self-merge review gate: review-verdicts.json unavailable; reading as no review bundle", "error", err)
			}
			return automerge.ReviewGateVerdict{}
		}
		return selfMergeReviewGateVerdictFromArtifact(artifact, repo, number, headSHA)
	}
}

// selfMergeReviewGateVerdictFromArtifact reads the head's aggregate with the
// one lookup the review queue, the reviewer lane and the Review track use
// (review.Artifact.AggregateFor: newest aggregate for the head, head SHAs
// compared with review.SameHeadSHA, then the repository's short name as the
// queue falls back to it), carries its normalized aggregate verdict (the same
// one contributorLaneVerdictFromArtifact routes on) and lists the
// perspectives that requested changes or rejected it.
//
// Sharing the lookup is what keeps the lane and the gate on one answer: the
// lane withholds a head as review_settled when AggregateFor finds a settled
// aggregate, so a gate that matched heads by a stricter rule could call the
// same head no-review-bundle while no reviewer was allowed to claim it
// (hivecommons/hive#26132).
func selfMergeReviewGateVerdictFromArtifact(artifact review.Artifact, repo string, number int, headSHA string) automerge.ReviewGateVerdict {
	match, found := artifact.AggregateFor(repo, number, headSHA)
	if !found {
		if _, short, ok := strings.Cut(strings.TrimSpace(repo), "/"); ok && short != "" {
			match, found = artifact.AggregateFor(short, number, headSHA)
		}
	}
	v := automerge.ReviewGateVerdict{Loaded: true, Found: found}
	if !found {
		return v
	}
	v.Approved = match.Verdict == review.VerdictApprove && match.MergeEligible
	v.Verdict = string(match.Verdict)
	for p, verdict := range match.Perspectives {
		if verdict == review.VerdictChangesRequested || verdict == review.VerdictReject {
			v.ChangesRequested = append(v.ChangesRequested, string(p))
		}
	}
	sort.Strings(v.ChangesRequested)
	return v
}

// reviewGateCollector builds ReviewGate.Collect: before the gate calls a head
// unreviewed it folds the perspective reports recorded for that head since
// the last artifact refresh into review-verdicts.json, with the same refresh
// the eval cycle runs (refreshReviewVerdictsForPRs) narrowed to the one PR.
//
// It refreshes only when a report for the head is on file that the artifact
// has not folded in (review.UncollectedReportArrival), and once per such
// report: a head whose reports do not change is not collected again on every
// sweep. Two PRs are left to the eval cycle, which knows more about them than
// the gate does: one the clanker-requested close policy is still deciding on
// (the cycle refreshes no verdict for it), and one the hive adopted in place,
// whose fix cycle cap the cycle scopes by the PR's author. For every other
// PR the single-PR refresh aggregates exactly as the cycle's does.
// reviewGateCollectMemoMax bounds the collector's per-head memo. Heads leave
// it only by being forgotten wholesale, and forgetting costs one extra
// refresh of a head whose reports did not change.
const reviewGateCollectMemoMax = 4096

// reviewGateCollectMemo remembers, per head, the newest report the collector
// already refreshed for.
type reviewGateCollectMemo struct {
	mu   sync.Mutex
	max  int
	seen map[string]time.Time
}

// admit reports whether arrived is newer than the newest report already
// collected for key, and records it when it is.
func (m *reviewGateCollectMemo) admit(key string, arrived time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if last, ok := m.seen[key]; ok && !arrived.After(last) {
		return false
	}
	if m.seen == nil || len(m.seen) >= m.max {
		m.seen = map[string]time.Time{}
	}
	m.seen[key] = arrived
	return true
}

func reviewGateCollector(cfg *config.Config, logger *slog.Logger) func(repo string, number int, head string, labels []string) bool {
	memo := &reviewGateCollectMemo{max: reviewGateCollectMemoMax}
	return func(repo string, number int, head string, labels []string) bool {
		if cfg == nil || !shouldRefreshReviewVerdicts(cfg) {
			return false
		}
		if reviewClankerBlocked(repo, number, labels) || adoptedInPlace(repo, number) {
			return false
		}
		arrived, ok := review.UncollectedReportArrival("", "", repo, number, head)
		if !ok {
			return false
		}
		if !memo.admit(github.ReviewQueueKey(repo, number)+"@"+strings.ToLower(strings.TrimSpace(head)), arrived) {
			return false
		}
		logger.Info("self-merge review gate: collecting reports recorded since the last verdict refresh",
			"repo", repo, "number", number, "head", head, "newest_report", arrived)
		refreshReviewVerdictsForPRs(cfg, []review.PullRequest{{Repo: repo, Number: number}}, logger)
		return true
	}
}

// selfMergeReviewGate builds the swarm-review gate the App self-merge sweep
// evaluates immediately before merging its own PR (#12592). Every knob is
// read through cfg on every evaluation so a config reload applies without a
// restart: governor.review_gate.mode, review.require_approval and
// review.shadow. Shadow observations go into the head's evidence bundle;
// audit receives one review_evaluated line per evaluation.
func selfMergeReviewGate(cfg *config.Config, logger *slog.Logger, audit func(automerge.ReviewGateEvaluation)) *automerge.ReviewGate {
	if logger == nil {
		logger = slog.Default()
	}
	return &automerge.ReviewGate{
		Mode: func() string {
			if cfg == nil {
				return config.ReviewGateModeShadow
			}
			return cfg.Governor.ReviewGate.ModeOrDefault()
		},
		RequireApproval: func() bool { return cfg != nil && cfg.Review.RequireApproval },
		Shadow:          func() bool { return cfg != nil && cfg.Review.Shadow },
		Verdict:         selfMergeReviewGateVerdictFunc(logger),
		Collect:         reviewGateCollector(cfg, logger),
		DispatchEnabled: func() bool { return cfg != nil && cfg.Review.ReviewDispatchEnabled() },
		RecordShadow: func(fullRepo string, number int, head string, gate evidence.ShadowGate) {
			logger.Info("review shadow gate", "lane", gate.Lane, "repo", fullRepo, "number", number, "head", head,
				"would_have_held", *gate.WouldHaveHeld, "reason", gate.Reason, "confidence", gate.Confidence)
			writeShadowEvidence(cfg, logger, "review", fullRepo, number, head, evidence.Shadow{ReviewGate: &gate})
		},
		RecordEvaluation: func(e automerge.ReviewGateEvaluation) {
			logger.Info("self-merge review gate evaluated", "repo", e.Repo, "number", e.Number, "head", e.HeadSHA,
				"outcome", e.Outcome, "would_hold", e.WouldHold, "enforce", e.Enforced, "human_approver", e.HumanApprover, "overrode", e.Overrode)
			if audit != nil {
				audit(e)
			}
		},
	}
}

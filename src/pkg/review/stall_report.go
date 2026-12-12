package review

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Review self-report (hivecommons/hive#<issue>).
//
// An enforcing review gate holds a head with no verdict as no-review-bundle.
// That reason is only truthful while the review planner is dispatching for the
// head. Two states make it a lie:
//
//   - dispatch is off entirely (fan-out off, or event-driven resolving off),
//     so no verdict artifact can ever be written for any head;
//   - a head has waited ReviewStallSelfReportCycles consecutive cycles with
//     every eligible reviewer busy (the no-free-reviewer wait), so no kick has
//     reached it and none is scheduled by anything the operator can see.
//
// Both are "work is held and no path exists to clear it": the hive must file
// its own issue through the sanctioned observation channel rather than sit
// mute (the self-report lesson of the recurring-tracker family). This file is
// the pure detector; the caller renders the finding and appends it to the
// fleet-report result, whose fingerprint dedupe and observation ledger keep
// one issue open and close it when the condition clears.

const (
	// ReviewStallCauseDispatchDisabled: the gate is enforcing while the review
	// planner cannot dispatch.
	ReviewStallCauseDispatchDisabled = "review-dispatch-disabled"
	// ReviewStallCauseNoReviewer: every eligible reviewer stayed busy for the
	// threshold, so the head never got a kick.
	ReviewStallCauseNoReviewer = "no-free-reviewer"

	// DefaultReviewStallSelfReportCycles is how many consecutive cycles a head
	// may wait for a free reviewer before the hive reports it. Six cycles at
	// the default eval interval is about twelve minutes: long enough that an
	// ordinary busy cycle never files, short enough that an operator hears
	// before a green PR has sat for hours.
	DefaultReviewStallSelfReportCycles = 6

	// ReviewStallFingerprintPrefix names the self-report fingerprint family:
	// review-stall:<cause>:<repo>. One open issue per cause and repository.
	ReviewStallFingerprintPrefix = "review-stall"

	// autoscaleEnabledKey is the real hive.yaml key for reviewer autoscaling.
	autoscaleEnabledKey = "review.reviewers.autoscale.enabled"
)

// ReviewStallPR is one held head named in a stall report.
type ReviewStallPR struct {
	Number      int
	HeadSHA     string
	WaitReason  string
	WaitCycles  int
	WaitSince   time.Time
	Green       bool
	CIState     string
	ReviewQueue string
}

// ReviewStall is one self-report the hive owes: a cause, a repository, and the
// heads it is holding.
type ReviewStall struct {
	Cause       string
	Repo        string
	PRs         []ReviewStallPR
	DispatchOff bool
	// Cycles is the largest wait count among the named heads (0 when dispatch
	// is off and no per-head wait exists).
	Cycles int
	// Enforcers names the config knobs that still require a verdict while
	// dispatch is off. Set by the caller; empty for a no-free-reviewer stall.
	Enforcers []string
	// ResolvedConfig is the operator-facing rendering of the knobs that decide
	// this gate, with their resolved values. The caller sets it from the live
	// config; the key-name-only line is kept for pure callers that have no
	// config to read.
	ResolvedConfig string
}

// Key identifies the self-report across cycles: cause plus repo. It is the
// fingerprint suffix the caller stamps on the observation.
func (s ReviewStall) Key() string {
	return strings.ToLower(strings.TrimSpace(s.Cause)) + ":" + strings.ToLower(strings.TrimSpace(s.Repo))
}

// Fingerprint is the stable observation fingerprint for this stall.
func (s ReviewStall) Fingerprint() string {
	return ReviewStallFingerprintPrefix + ":" + s.Key()
}

// StallCandidate is one open PR the self-report considers.
type StallCandidate struct {
	Repo    string
	Number  int
	HeadSHA string
	CIState string
	// Green is true when the PR is CI-green and mergeable, so the review gate
	// is the only thing holding it.
	Green bool
}

// PlanReviewStalls decides which self-reports this cycle owes.
//
// dispatchEnabled must be the resolved value (ReviewConfig.ReviewDispatchEnabled),
// not the literal YAML key, and threshold must be positive (0 uses the
// default). candidates are this cycle's open PRs; plan is the dispatch plan
// the same cycle computed (its State.Waits carries the per-head counters).
//
// When dispatch is off every candidate on a repository is reported once. When
// it is on, only heads the planner left waiting for a free reviewer at or past
// the threshold are reported, and only while they still have no verdict (the
// caller passes the still-owed heads; a settled head is not in plan.Waiting).
func PlanReviewStalls(dispatchEnabled bool, candidates []StallCandidate, plan DispatchPlan, threshold int) []ReviewStall {
	if threshold <= 0 {
		threshold = DefaultReviewStallSelfReportCycles
	}
	if !dispatchEnabled {
		byRepo := map[string]*ReviewStall{}
		for _, c := range candidates {
			repo := strings.TrimSpace(c.Repo)
			if repo == "" || (!c.Green && strings.ToLower(strings.TrimSpace(c.CIState)) != "success") {
				continue
			}
			s := byRepo[repo]
			if s == nil {
				s = &ReviewStall{Cause: ReviewStallCauseDispatchDisabled, Repo: repo, DispatchOff: true}
				byRepo[repo] = s
			}
			s.PRs = append(s.PRs, ReviewStallPR{Number: c.Number, HeadSHA: c.HeadSHA, Green: true, CIState: c.CIState})
		}
		return sortedStalls(byRepo)
	}
	// The plan already knows which heads it left waiting; the wait record in
	// state carries how many consecutive cycles each has waited.
	byHead := map[string]ReviewWaitRecord{}
	for _, w := range plan.State.Waits {
		byHead[waitKey(w.Repo, w.Number, w.HeadSHA)] = w
	}
	byRepo := map[string]*ReviewStall{}
	for _, w := range plan.Waiting {
		if w.Reason != ReviewWaitNoFreeReviewer {
			continue
		}
		rec, ok := byHead[waitKey(w.Repo, w.Number, w.HeadSHA)]
		if !ok || rec.Cycles < threshold {
			continue
		}
		repo := strings.TrimSpace(w.Repo)
		if repo == "" {
			continue
		}
		s := byRepo[repo]
		if s == nil {
			s = &ReviewStall{Cause: ReviewStallCauseNoReviewer, Repo: repo}
			byRepo[repo] = s
		}
		s.PRs = append(s.PRs, ReviewStallPR{
			Number: w.Number, HeadSHA: w.HeadSHA, WaitReason: w.Reason,
			WaitCycles: rec.Cycles, WaitSince: rec.FirstAt,
		})
		if rec.Cycles > s.Cycles {
			s.Cycles = rec.Cycles
		}
	}
	return sortedStalls(byRepo)
}

func sortedStalls(byRepo map[string]*ReviewStall) []ReviewStall {
	out := make([]ReviewStall, 0, len(byRepo))
	for _, s := range byRepo {
		sort.Slice(s.PRs, func(i, j int) bool {
			if s.PRs[i].Number != s.PRs[j].Number {
				return s.PRs[i].Number < s.PRs[j].Number
			}
			return s.PRs[i].HeadSHA < s.PRs[j].HeadSHA
		})
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		return out[i].Cause < out[j].Cause
	})
	return out
}

func waitKey(repo string, number int, head string) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number) + "@" + strings.ToLower(strings.TrimSpace(head))
}

// ReviewStallTitle is the observation title for a stall: what is wrong, where,
// and how many heads it holds.
func (s ReviewStall) ReviewStallTitle() string {
	cause := "review dispatch is disabled"
	if s.Cause == ReviewStallCauseNoReviewer {
		cause = "no reviewer became free"
	}
	return fmt.Sprintf("Review gate holding %d green PR(s) in %s: %s", len(s.PRs), s.Repo, cause)
}

// ReviewStallEvidence renders the diagnostics an operator needs in one place:
// the gate reason, the heads, the dispatch state, the resolved config keys and
// the exact action.
func (s ReviewStall) ReviewStallEvidence(dispatchEnabled bool, queueDepth int) string {
	var b strings.Builder
	if s.Cause == ReviewStallCauseDispatchDisabled {
		b.WriteString("gate reason: review-dispatch-disabled (no verdict can be produced: review dispatch is off)\n")
	} else {
		b.WriteString("gate reason: no-review-bundle (head owes a verdict; the planner never dispatched one)\n")
	}
	fmt.Fprintf(&b, "dispatch enabled: %t\n", dispatchEnabled)
	fmt.Fprintf(&b, "review queue depth: %d\n", queueDepth)
	if s.Cycles > 0 {
		fmt.Fprintf(&b, "longest wait: %d dispatch cycles\n", s.Cycles)
	}
	if len(s.Enforcers) > 0 {
		fmt.Fprintf(&b, "verdict required by: %s\n", strings.Join(s.Enforcers, ", "))
	}
	if resolved := strings.TrimSpace(s.ResolvedConfig); resolved != "" {
		fmt.Fprintf(&b, "resolved config: %s\n", resolved)
	} else {
		b.WriteString("resolved config: review.require_approval, review.fan_out, review.reviewer_agents, " + autoscaleEnabledKey + ", governor.review_gate.mode, auto_merge.contributor_lane.require_reviewer_verdict\n")
	}
	b.WriteString("held heads:\n")
	for _, p := range s.PRs {
		fmt.Fprintf(&b, "  - #%d @ %s", p.Number, shortSHA(p.HeadSHA))
		if p.WaitReason != "" {
			fmt.Fprintf(&b, " (reason=%s cycles=%d)", p.WaitReason, p.WaitCycles)
		}
		if p.CIState != "" {
			fmt.Fprintf(&b, " ci=%s", p.CIState)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "action: %s\n", s.ReviewStallAction())
	return b.String()
}

// ReviewStallAction is the single thing an operator can do to clear this
// stall. The observation's next step uses it instead of repeating the whole
// evidence block, so the report says what to change as well as what is wrong.
func (s ReviewStall) ReviewStallAction() string {
	if s.Cause == ReviewStallCauseDispatchDisabled {
		return "set review.require_approval: true (it implies review.fan_out; review.fan_out alone dispatches no reviewer) so the swarm can review these heads, or turn off the knob that requires the verdict; the gate cannot clear without a verdict."
	}
	return "free reviewer capacity for this repository: add a replica to a fixed reviewer pool or set " + autoscaleEnabledKey + ": true."
}

// ReviewStallCauseLabel is the observation kind for a stall, stable per cause
// so the fleet report groups them.
func (s ReviewStall) ReviewStallCauseLabel() string {
	if s.Cause == ReviewStallCauseDispatchDisabled {
		return "review_dispatch_disabled"
	}
	return "review_no_free_reviewer"
}

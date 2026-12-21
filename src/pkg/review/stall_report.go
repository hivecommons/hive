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
	// review-stall:<cause>. One open issue per cause for the whole fleet; the
	// affected-hives block on the issue names which hives it covers.
	ReviewStallFingerprintPrefix = "review-stall"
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
	Cause string
	Repo  string
	// Hive is the id of the hive reporting this repository. The fleet issue is
	// filed once per cause, so the aggregate names how many hives are affected;
	// the issue's affected-hives block carries the fleet-wide set.
	Hive        string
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

// Key identifies the self-report across cycles: the cause alone. One issue per
// cause is filed for the whole fleet, so two repositories stalled for the same
// cause share a fingerprint and one issue. The repository is still named in
// the title and the per-repo breakdown.
func (s ReviewStall) Key() string {
	return stallCauseKey(s.Cause)
}

// Fingerprint is the stable observation fingerprint for this stall.
func (s ReviewStall) Fingerprint() string {
	return ReviewStallFingerprintPrefix + ":" + s.Key()
}

func stallCauseKey(cause string) string {
	return strings.ToLower(strings.TrimSpace(cause))
}

// ReviewStallGroup is every stall of one cause in this cycle, aggregated into
// the single fleet issue the hub files per cause. PlanReviewStalls still
// returns one ReviewStall per repository; GroupReviewStalls folds them by
// cause for the title, body and fingerprint.
type ReviewStallGroup struct {
	Cause  string
	Stalls []ReviewStall
}

// GroupReviewStalls folds per-repository stalls into one group per cause,
// ordered by cause. The order is stable so a cycle's reports are deterministic.
func GroupReviewStalls(stalls []ReviewStall) []ReviewStallGroup {
	byCause := map[string]*ReviewStallGroup{}
	for _, s := range stalls {
		key := stallCauseKey(s.Cause)
		g := byCause[key]
		if g == nil {
			g = &ReviewStallGroup{Cause: strings.TrimSpace(s.Cause)}
			byCause[key] = g
		}
		g.Stalls = append(g.Stalls, s)
	}
	out := make([]ReviewStallGroup, 0, len(byCause))
	for _, g := range byCause {
		sort.Slice(g.Stalls, func(i, j int) bool {
			if g.Stalls[i].Repo != g.Stalls[j].Repo {
				return g.Stalls[i].Repo < g.Stalls[j].Repo
			}
			return g.Stalls[i].Hive < g.Stalls[j].Hive
		})
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool { return stallCauseKey(out[i].Cause) < stallCauseKey(out[j].Cause) })
	return out
}

// Key identifies the aggregate across cycles: the cause alone.
func (g ReviewStallGroup) Key() string { return stallCauseKey(g.Cause) }

// Fingerprint is the stable observation fingerprint for the cause's fleet
// issue.
func (g ReviewStallGroup) Fingerprint() string {
	return ReviewStallFingerprintPrefix + ":" + g.Key()
}

// Repos is the sorted, de-duplicated set of repositories this group holds.
func (g ReviewStallGroup) Repos() []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range g.Stalls {
		repo := strings.TrimSpace(s.Repo)
		if repo == "" || seen[strings.ToLower(repo)] {
			continue
		}
		seen[strings.ToLower(repo)] = true
		out = append(out, repo)
	}
	sort.Strings(out)
	return out
}

// PRCount is the total number of held heads across every repository.
func (g ReviewStallGroup) PRCount() int {
	total := 0
	for _, s := range g.Stalls {
		total += len(s.PRs)
	}
	return total
}

// HiveCount is the number of distinct hives named by the group. A caller that
// has not stamped a hive id (the pure detector and its tests) still reports
// the one hive that is filing.
func (g ReviewStallGroup) HiveCount() int {
	seen := map[string]bool{}
	for _, s := range g.Stalls {
		if hive := strings.TrimSpace(s.Hive); hive != "" {
			seen[hive] = true
		}
	}
	if len(seen) == 0 {
		return 1
	}
	return len(seen)
}

// Cycles is the longest per-head wait across every repository.
func (g ReviewStallGroup) Cycles() int {
	longest := 0
	for _, s := range g.Stalls {
		if s.Cycles > longest {
			longest = s.Cycles
		}
	}
	return longest
}

// Enforcers is the merge-gate knob list, identical across the group's stalls.
func (g ReviewStallGroup) Enforcers() []string {
	for _, s := range g.Stalls {
		if len(s.Enforcers) > 0 {
			return s.Enforcers
		}
	}
	return nil
}

func (g ReviewStallGroup) resolvedConfig() string {
	for _, s := range g.Stalls {
		if v := strings.TrimSpace(s.ResolvedConfig); v != "" {
			return v
		}
	}
	return ""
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

// ReviewStallTitle is the observation title for a stall: what is wrong, how
// much it holds, and where. It delegates to the one-stall group so the title
// always names the aggregate counts.
func (s ReviewStall) ReviewStallTitle() string {
	return ReviewStallGroup{Cause: s.Cause, Stalls: []ReviewStall{s}}.ReviewStallTitle()
}

// ReviewStallTitle is the fleet-issue title: the cause, the number of affected
// repositories and hives, and the total number of held heads.
func (g ReviewStallGroup) ReviewStallTitle() string {
	return fmt.Sprintf("Review gate holding %d green PR(s) across %d repo(s) and %d hive(s): %s",
		g.PRCount(), len(g.Repos()), g.HiveCount(), stallCausePhrase(g.Cause))
}

func stallCausePhrase(cause string) string {
	if cause == ReviewStallCauseNoReviewer {
		return "no reviewer became free"
	}
	return "review dispatch is disabled"
}

// ReviewStallEvidence is the single-stall rendering, kept for pure callers and
// tests that hold one repository. It renders the same aggregate shape.
func (s ReviewStall) ReviewStallEvidence(dispatchEnabled bool, queueDepth int) string {
	return ReviewStallGroup{Cause: s.Cause, Stalls: []ReviewStall{s}}.ReviewStallEvidence(dispatchEnabled, queueDepth)
}

// ReviewStallEvidence renders the diagnostics an operator needs in one place:
// the gate reason, the aggregate counts, the per-repository breakdown with the
// held heads, the dispatch state, the resolved config values and the action.
func (g ReviewStallGroup) ReviewStallEvidence(dispatchEnabled bool, queueDepth int) string {
	var b strings.Builder
	if g.Cause == ReviewStallCauseDispatchDisabled {
		b.WriteString("gate reason: review-dispatch-disabled (no verdict can be produced: review dispatch is off)\n")
	} else {
		b.WriteString("gate reason: no-review-bundle (head owes a verdict; the planner never dispatched one)\n")
	}
	fmt.Fprintf(&b, "dispatch enabled: %t\n", dispatchEnabled)
	fmt.Fprintf(&b, "review queue depth: %d\n", queueDepth)
	if cycles := g.Cycles(); cycles > 0 {
		fmt.Fprintf(&b, "longest wait: %d dispatch cycles\n", cycles)
	}
	if enforcers := g.Enforcers(); len(enforcers) > 0 {
		fmt.Fprintf(&b, "verdict required by: %s\n", strings.Join(enforcers, ", "))
	}
	if resolved := g.resolvedConfig(); resolved != "" {
		fmt.Fprintf(&b, "resolved config: %s\n", resolved)
	} else {
		b.WriteString("resolved config: review.require_approval, review.fan_out, review.reviewer_agents, review.reviewers.autoscale.enabled, review.trusted_approval_satisfies, governor.review_gate.mode, auto_merge.contributor_lane.require_reviewer_verdict\n")
	}
	fmt.Fprintf(&b, "affected cause: %s\n", strings.TrimSpace(g.Cause))
	fmt.Fprintf(&b, "affected hives: %d\n", g.HiveCount())
	fmt.Fprintf(&b, "affected repos: %d\n", len(g.Repos()))
	fmt.Fprintf(&b, "held green PRs: %d\n", g.PRCount())
	b.WriteString("per-repo breakdown:\n")
	for _, s := range g.Stalls {
		hive := strings.TrimSpace(s.Hive)
		if hive == "" {
			hive = "this hive"
		}
		fmt.Fprintf(&b, "  - %s (hive %s): %d held\n", strings.TrimSpace(s.Repo), hive, len(s.PRs))
		for _, p := range s.PRs {
			fmt.Fprintf(&b, "    - #%d @ %s", p.Number, shortSHA(p.HeadSHA))
			if p.WaitReason != "" {
				fmt.Fprintf(&b, " (reason=%s cycles=%d)", p.WaitReason, p.WaitCycles)
			}
			if p.CIState != "" {
				fmt.Fprintf(&b, " ci=%s", p.CIState)
			}
			b.WriteString("\n")
		}
	}
	fmt.Fprintf(&b, "action: %s\n", g.ReviewStallAction())
	return b.String()
}

// ReviewStallAction is the single thing an operator can do to clear this
// stall. The observation's next step uses it instead of repeating the whole
// evidence block, so the report says what to change as well as what is wrong.
func (s ReviewStall) ReviewStallAction() string {
	return ReviewStallGroup{Cause: s.Cause}.ReviewStallAction()
}

// ReviewStallAction is the single next action for the cause.
func (g ReviewStallGroup) ReviewStallAction() string {
	if g.Cause == ReviewStallCauseDispatchDisabled {
		return "set review.require_approval: true (it implies review.fan_out; review.fan_out alone dispatches no reviewer) so the swarm can review these heads, or turn off the knob that requires the verdict; the gate cannot clear without a verdict."
	}
	// review.trusted_approval_satisfies (#24888, added after this action text
	// was written) is a third remedy that costs no reviewer capacity: a trusted
	// merger's APPROVED review on a held head stands in for the missing
	// verdict, and the planner stops asking the swarm about that head. Name it
	// so an operator with an already-approved head does not add capacity to
	// clear a stall one config key clears (hivecommons/hive#25614).
	return "free reviewer capacity for these repositories: add a replica to a fixed reviewer pool or set review.reviewers.autoscale.enabled: true; for heads a maintainer already approved, review.trusted_approval_satisfies: true lets that approval stand in for the verdict."
}

// ReviewStallCauseLabel is the observation kind for a stall, stable per cause
// so the fleet report groups them.
func (s ReviewStall) ReviewStallCauseLabel() string {
	return ReviewStallGroup{Cause: s.Cause}.ReviewStallCauseLabel()
}

// ReviewStallCauseLabel is the observation kind for the cause's fleet issue.
func (g ReviewStallGroup) ReviewStallCauseLabel() string {
	if g.Cause == ReviewStallCauseDispatchDisabled {
		return "review_dispatch_disabled"
	}
	return "review_no_free_reviewer"
}

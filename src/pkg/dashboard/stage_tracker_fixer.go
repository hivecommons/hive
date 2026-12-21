package dashboard

import (
	"slices"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Fixer standing on a hive PR row (hivecommons/hive#15744). Hive's own
// #15308 read "Fixing · @hivecommons-hive[bot]" for 13h while the fix
// dispatcher refused it every cycle (fix-attempts-exhausted, 6 attempts):
// the row borrowed the author as the actor. A 070 row now says why nobody
// is fixing when the dispatcher bars a fix, and the 085 row the stage
// engine parks an exhausted PR on captions the reviewer's last finding.

const stageTrackerFixerExhaustedSummaryMax = 140

// stageTrackerFixerStatus is the fixer's standing on repo#number at head as
// the dispatcher will act on it: an exhausted head with a person's
// direction still to be kicked reads fixable, as it does to the stage
// engine, so the row does not say "the hive will not re-kick it" right
// after Give direction (hivecommons/hive#23538). With the verdict artifact
// (nil where none is read), a head holding the regression grant reads
// fixable too (review.RegressionGrantFor, hivecommons/hive#23643), and a
// head the reroute policy can still hand to an untried fixer agent reads
// fixable the same way (review.WithRerouteGrant).
func stageTrackerFixerStatus(state review.DispatchState, artifact *review.Artifact, reroute review.RerouteView, repo string, number int, head string) review.FixDispatchStatus {
	status := review.FixDispatchStatusFor(state, repo, number, head).WithDirectionGrant(repoItemDecisionChangeRequests(), repo, number, head)
	if artifact != nil {
		status = status.WithRegressionGrant(state, *artifact, repo, number, head)
	}
	return status.WithRerouteGrant(state, reroute, repo, number, head)
}

// stageTrackerApplyFixerStatus rewrites the caption and stage actor of a
// hive-authored PR row when the fix dispatcher has no job on its head and
// refuses to start one. Rows with an agent on them, non-hive rows and rows
// off the fixing stage are left alone.
func stageTrackerApplyFixerStatus(it *StageTrackerItem, fixer review.FixDispatchStatus, workers map[string]stageTrackerWorker) {
	if it == nil || it.Kind != "pr" || it.Stage != trackerNumberFixing || !fixer.Excluded() {
		return
	}
	if it.StageActor == nil || it.StageActor.Kind != StageActorHive {
		return
	}
	if _, busy := stageTrackerWorkerOn(workers, it.Repo, it.Number); busy {
		return
	}
	why := review.FixDispatchExclusionText(fixer)
	if why == "" {
		return
	}
	if slices.Contains(it.Modifiers, modNeedsRebase) {
		why += "; conflicting with the base branch"
	}
	it.Caption = "Remediation paused — " + why + "; no fix job is dispatched"
	it.StageActor.Kind = StageActorNone
	it.StageActor.Login = ""
	it.StageActor.Why = "nobody — " + why + "; the hive will not re-kick it"
	if fixer.Exhausted() {
		it.Actor = "maintainer"
		it.StageActor.Why += " — a person decides"
	}
}

// stageTrackerFixerExhaustedCaption is the 085 caption for a PR parked on
// stagelabels.FixerExhaustedReason: "fixer gave up after N attempts — <first
// line of the reviewer's finding>". summary "" drops the dash clause.
func stageTrackerFixerExhaustedCaption(attempts int, summary string) string {
	c := "fixer gave up after " + strconv.Itoa(attempts) + " attempts"
	if summary = stageTrackerFirstLine(summary); summary != "" {
		c += " — " + summary
	}
	return c
}

// stageTrackerFixerExhaustedSummary is the reviewer's one-line finding for
// the exhausted caption and blocker, read from the head's review aggregate.
// When any perspective requested changes or rejected, its summaries and
// findings take precedence over approving or unrelated perspectives.
func stageTrackerFixerExhaustedSummary(agg *review.Aggregate) string {
	if agg == nil {
		return ""
	}
	if blocking := stageTrackerBlockingPerspectives(agg); len(blocking) > 0 {
		if s := stageTrackerBlockingAggregateSummary(agg, blocking); s != "" {
			return s
		}
	}
	if s := stageTrackerFirstMatchingLine(agg.HumanSummaries, nil); s != "" {
		return s
	}
	if q := strings.TrimSpace(agg.DecisionQuestion); q != "" {
		return stageTrackerFirstLine(q)
	}
	if s := stageTrackerFirstFindingSummary(agg.Findings, nil); s != "" {
		return s
	}
	if s := stageTrackerFirstMatchingLine(agg.BlockSummaries, nil); s != "" {
		return s
	}
	return stageTrackerFirstMatchingLine(agg.Reasons, nil)
}

func stageTrackerBlockingPerspectives(agg *review.Aggregate) map[review.Perspective]bool {
	if agg == nil || len(agg.Perspectives) == 0 {
		return nil
	}
	blocking := map[review.Perspective]bool{}
	for p, v := range agg.Perspectives {
		if v == review.VerdictChangesRequested || v == review.VerdictReject {
			blocking[p] = true
		}
	}
	return blocking
}

func stageTrackerBlockingAggregateSummary(agg *review.Aggregate, blocking map[review.Perspective]bool) string {
	matchesBlocking := func(s string) bool { return stageTrackerSummaryMatchesPerspectiveMap(s, blocking) }
	if s := stageTrackerFirstMatchingLine(agg.HumanSummaries, matchesBlocking); s != "" {
		return s
	}
	if s := stageTrackerFirstFindingSummary(agg.Findings, blocking); s != "" {
		return s
	}
	if s := stageTrackerFirstMatchingLine(agg.BlockSummaries, matchesBlocking); s != "" {
		return s
	}
	unattributedBlock := func(s string) bool { return !stageTrackerSummaryMatchesPerspectiveMap(s, agg.Perspectives) }
	if s := stageTrackerFirstMatchingLine(agg.BlockSummaries, unattributedBlock); s != "" {
		return s
	}
	return stageTrackerFirstMatchingLine(agg.Reasons, matchesBlocking)
}

func stageTrackerFirstMatchingLine(items []string, match func(string) bool) string {
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item != "" && (match == nil || match(item)) {
			return stageTrackerFirstLine(item)
		}
	}
	return ""
}

func stageTrackerFirstFindingSummary(findings []review.PerspectiveFinding, allowed map[review.Perspective]bool) string {
	for _, inScopeOnly := range []bool{true, false} {
		for _, useSummary := range []bool{false, true} {
			for _, f := range findings {
				if allowed != nil && !allowed[f.Perspective] {
					continue
				}
				if inScopeOnly && !review.InScopeFinding(f.Finding) {
					continue
				}
				text := f.Finding.Title
				if useSummary {
					text = f.Finding.Summary
				}
				if text = strings.TrimSpace(text); text != "" {
					return stageTrackerFirstLine(text)
				}
			}
		}
	}
	return ""
}

func stageTrackerSummaryMatchesPerspectiveMap[V any](text string, perspectives map[review.Perspective]V) bool {
	for p := range perspectives {
		if stageTrackerSummaryMatchesPerspective(text, p) {
			return true
		}
	}
	return false
}

func stageTrackerSummaryMatchesPerspective(text string, p review.Perspective) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	name := strings.ToLower(strings.TrimSpace(string(p)))
	if name == "" {
		return false
	}
	return strings.HasPrefix(lower, name+review.RequiresHumanSummarySeparator) ||
		strings.HasPrefix(lower, name+":") ||
		strings.HasPrefix(lower, name+" ")
}

func stageTrackerFirstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if len(s) > stageTrackerFixerExhaustedSummaryMax {
		s = strings.TrimSpace(s[:stageTrackerFixerExhaustedSummaryMax-1]) + "…"
	}
	return s
}

// stageTrackerFixerExhaustedAttempts reads the attempt count from a row's
// 085 reason; ok is false for any other reason.
func stageTrackerFixerExhaustedAttempts(reason string) (int, bool) {
	return stagelabels.ParseFixerExhausted(reason)
}

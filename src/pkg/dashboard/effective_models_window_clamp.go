package dashboard

import (
	"fmt"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The PR-history window clamp behind both ranking endpoints (#22324, part of
// hivecommons/hive#22313). Run history reaches back further than closed-PR
// coverage (knuckle held runs since 2026-09-05 but closed-PR coverage only
// since 2026-10-21, so five models with 50+ runs showed 0 merged PRs), so a
// run older than the PRs that could possibly be counted against it is never
// scored. The handlers in contribute_effective_models.go and
// api_governor_pr_models.go clamp the run slice BEFORE aggregation, right
// after applyAttributedPRHistoryCoverage sets the coverage block the clamp
// reports on.

// effectiveModelsScoredRunsSince returns the timestamp scoring starts from:
// the later of the run history's oldest retained run and the closed-PR
// coverage start. Without a persisted history the live scan's lookback
// (AttributedClosedPRLookback) stands in for the PR side, so a run older
// than the PRs that could possibly be counted against it is never scored
// (#22324, part of #22313: knuckle held runs since 2026-09-05 but closed-PR
// coverage only since 2026-10-21, so five models with 50+ runs showed 0
// merged PRs). RFC3339 UTC strings compare chronologically, the convention
// readEffectiveModelRuns and effectiveModelsCoverage already use.
func effectiveModelsScoredRunsSince(cov contributeEffectiveModelsCoverage, now time.Time) string {
	start := cov.RunsSince
	prStart := cov.ClosedPRsSince
	if prStart == "" {
		prStart = now.UTC().Add(-ghpkg.AttributedClosedPRLookback()).Format(time.RFC3339)
	}
	if prStart > start {
		return prStart
	}
	return start
}

// clampRunsToPRHistory drops the runs older than
// effectiveModelsScoredRunsSince and reports the exclusion on cov: the count
// (RunsExcludedBeforePRHistory), the scoring start (ScoredRunsSince) and a
// one-sentence Note. With full PR coverage nothing is dropped and the output
// matches today's, apart from the additive coverage fields.
func clampRunsToPRHistory(runs []TaskRunRecord, cov *contributeEffectiveModelsCoverage, now time.Time) []TaskRunRecord {
	if cov == nil {
		return runs
	}
	start := effectiveModelsScoredRunsSince(*cov, now)
	if start == "" || len(runs) == 0 {
		return runs
	}
	out := make([]TaskRunRecord, 0, len(runs))
	excluded := 0
	for _, rec := range runs {
		if rec.TS != "" && rec.TS < start {
			excluded++
			continue
		}
		out = append(out, rec)
	}
	cov.ScoredRunsSince = start
	if excluded > 0 {
		since := start
		if len(since) > 10 {
			since = since[:10]
		}
		cov.RunsExcludedBeforePRHistory = excluded
		cov.Note = fmt.Sprintf("%d run(s) before %s are excluded from scoring: closed-PR history does not reach back that far", excluded, since)
	}
	return out
}

package dashboard

import (
	"math"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

// Optional recency half-life weighting on the effective-models score
// (hivecommons/hive#22346, part of #22314). Weighting is OFF by default:
// without ?half_life= (and without a saved dashboard.effective_models
// half_life_days default) every count and score is byte-identical to today.
// When it is on, each merged PR and each run contributes weight
// 0.5^(age/half_life) to the counts behind the score, and the Wilson bounds
// read the weighted sums as the effective sample size, so weighting cannot
// inflate confidence: an old perfect record shrinks toward half a sample per
// half-life rather than out-ranking a smaller fresh one.

// effectiveRecencyWeight is the weight one PR or run contributes at age
// (now minus at): 0.5^(age/halfLife), 1 when the age is unknown or in the
// future, and exactly 1 for a fresh record (#22346).
func effectiveRecencyWeight(at, now time.Time, halfLife time.Duration) float64 {
	if halfLife <= 0 || at.IsZero() {
		return 1
	}
	age := now.Sub(at)
	if age <= 0 {
		return 1
	}
	return math.Pow(effectiveModelsHalfLifeBase, age.Hours()/halfLife.Hours())
}

// effectiveRecencyPRModelKey keys a PR's recency weights in the model-only
// rollup: the canonical attribution model (#22318 keeps the same keying as
// aggregateGovernorPRModels).
func effectiveRecencyPRModelKey(pr ghpkg.PullRequest) string {
	return modelfamily.Canonical(pr.HiveModel)
}

// effectiveRecencyRunModelKey keys a run's recency weights in the model-only
// rollup: the canonical model, the same key aggregateEffectiveRunStats uses.
func effectiveRecencyRunModelKey(rec TaskRunRecord) string {
	return modelfamily.Canonical(rec.Model)
}

// addEffectiveRecencyWeights fills the half-life weighted counts on runStats
// (#22346), keyed like the caller's own aggregation: keyPR for the merged PRs
// in prs, keyRun for the run log's records. A model whose only evidence is
// merged PRs gets a runStats entry of its own, so its weighted first-pass
// counts reach its row; the entry carries no runs, exactly as before. The
// counting rules mirror aggregateEffectiveRunStatsKeyed: environment
// failures are skipped, and the failed runs split by kind so the model
// attribution modes weight the same counts the raw score reads. A no-op when
// halfLife <= 0, so the default path never touches the rows.
func addEffectiveRecencyWeights(runStats map[string]*effectiveRunStats, runs []TaskRunRecord, prs []ghpkg.PullRequest, filter string, halfLife time.Duration, now time.Time, keyPR func(ghpkg.PullRequest) string, keyRun func(TaskRunRecord) string) {
	if halfLife <= 0 {
		return
	}
	entry := func(key string) *effectiveRunStats {
		st := runStats[key]
		if st == nil {
			st = &effectiveRunStats{backends: map[string]bool{}, sources: map[string]*governorPRModelSource{}, modelVersions: map[string]bool{}}
			runStats[key] = st
		}
		return st
	}
	for _, pr := range prs {
		if !pr.HiveAttributed || pr.MergedAt.IsZero() {
			continue
		}
		st := entry(keyPR(pr))
		st.recencyWeighted = true
		w := effectiveRecencyWeight(pr.MergedAt, now, halfLife)
		st.wMergedPRs += w
		if reworkEffectiveFirstPass(pr.Rework) {
			st.wFirstPassMerged += w
		}
	}
	if normalizeEffectiveModelsFilter(filter) == effectiveModelsFilterHive {
		// The hive filter has no contributor runs, exactly as in
		// aggregateEffectiveRunStatsKeyed; only the PR side is weighted.
		return
	}
	for _, rec := range runs {
		ts, err := time.Parse(time.RFC3339, strings.TrimSpace(rec.TS))
		if err != nil {
			continue
		}
		st := runStats[keyRun(rec)]
		if st == nil {
			continue
		}
		st.recencyWeighted = true
		if taskRunEnvironmentFailure(rec) {
			continue
		}
		w := effectiveRecencyWeight(ts, now, halfLife)
		// A rework record (#24302) weighs only the rework factor: the
		// rework runs that pushed or missed a fix (reworkPushKnown), and
		// those that missed one.
		if isFixTaskRun(rec) {
			if reworkPushKnown(rec) {
				st.wReworkRuns += w
				if rec.FixPush == fixPushNone {
					st.wReworkNoPushRuns += w
				}
			}
			continue
		}
		st.wRuns += w
		if rec.Outcome == outcomeFailed {
			st.wFailedRuns += w
			switch NormalizeTaskFailureKind(rec.FailureKind) {
			case TaskFailureKindTask:
				st.wTaskFailedRuns += w
			case TaskFailureKindUnspecified:
				st.wUnspecifiedFailedRuns += w
			}
		}
		if rec.Outcome == outcomeCompleted && !rec.PRVerified && effectiveNoPRRunCharged(effectiveNoPRRunClass(rec)) {
			st.wNothingToShipRuns += w
		}
	}
}

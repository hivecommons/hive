package dashboard

import (
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

const (
	effectiveModelsDefaultMinMergedPRs = 5
	// effectiveModelsWilsonZ is the 95% two-sided normal quantile used for
	// the Wilson lower bound on first-pass merge rate.
	effectiveModelsWilsonZ   = 1.96
	effectiveModelsMinPRsEnv = "HIVE_CONTRIBUTE_EFFECTIVE_MODELS_MIN_PRS"

	effectiveModelsFilterAll         = "all"
	effectiveModelsFilterContributor = "contributor"
	effectiveModelsFilterHive        = "hive"

	// Failure attribution modes (#22323, part of #22313): "model" charges a
	// row only with failures the model caused (task failures, plus
	// nothing-to-ship where the agent ran); environment and unspecified
	// failures move to the setup-reliability column. "all" restores the old
	// behavior for anyone who wants every failure charged to the model.
	effectiveModelsFailureAttributionModel = "model"
	effectiveModelsFailureAttributionAll   = "all"
)

// normalizeEffectiveModelsFailureAttribution maps the ?failures= query value
// onto the two attribution modes; absent or unknown values mean "model", the
// default the parent issue asked for.
func normalizeEffectiveModelsFailureAttribution(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case effectiveModelsFailureAttributionAll:
		return effectiveModelsFailureAttributionAll
	default:
		return effectiveModelsFailureAttributionModel
	}
}

type contributeEffectiveModelsResponse struct {
	Window       string `json:"window"`
	Filter       string `json:"filter"`
	MinMergedPRs int    `json:"min_merged_prs"`
	MinRuns      int    `json:"min_runs"`
	// FailureAttribution echoes the resolved ?failures= mode (#22323):
	// "model" (default) or "all". See normalizeEffectiveModelsFailureAttribution.
	FailureAttribution string                            `json:"failure_attribution"`
	Ranked             []contributeEffectiveModelRow     `json:"ranked"`
	Insufficient       []contributeEffectiveModelRow     `json:"insufficient"`
	Coverage           contributeEffectiveModelsCoverage `json:"coverage"`
	// ModelRollup labels Ranked and Insufficient as the model-only rollup
	// ("model_only"): each row mixes every run configuration of its model.
	// Configurations ranks run configurations on their own (#21933).
	ModelRollup    string                            `json:"model_rollup"`
	Configurations contributeEffectiveConfigurations `json:"configurations"`
	// The applied sample rule (#22317): min_sample, sample_basis,
	// sample_fallback and hidden_rows.
	effectiveModelsSampleReport
	// Sort is the order Ranked, its ranks and its tiers follow: "raw"
	// (Score, the default) or "adjusted" (AdjustedScore). ConcentrationThreshold
	// is the share above which a row is flagged as one setup (#22314).
	Sort                   string  `json:"sort,omitempty"`
	ConcentrationThreshold float64 `json:"concentration_threshold,omitempty"`
}

// contributeEffectiveModelsCoverage reports how much history fed the table.
// Closed attributed PRs come from the persisted attributed PR history (or,
// without one, the bounded rolling scan) and runs from the task-run log plus
// its single rotated predecessor, so a 30d/All window can ask for more than
// is retained; the *_partial flags say so explicitly. ClosedPRsSince is the
// history's coverage start (applyAttributedPRHistoryCoverage), omitted
// without a history.
//
// ScoredRunsSince, RunsExcludedBeforePRHistory and Note report the PR-history
// window clamp (#22324, part of #22313): a run older than the later of
// runs_since and closed_prs_since (or, without a history, the live scan's
// lookback) is never scored, because no PR outcome can exist for it.
type contributeEffectiveModelsCoverage struct {
	ClosedPRLookbackDays int    `json:"closed_pr_lookback_days"`
	ClosedPRsPartial     bool   `json:"closed_prs_partial"`
	ClosedPRsSince       string `json:"closed_prs_since,omitempty"`
	RunsSince            string `json:"runs_since,omitempty"`
	RunsPartial          bool   `json:"runs_partial"`
	// ScoredRunsSince is the timestamp scoring actually starts from: the
	// later of RunsSince and the closed-PR coverage start (see
	// effectiveModelsScoredRunsSince).
	ScoredRunsSince string `json:"scored_runs_since,omitempty"`
	// RunsExcludedBeforePRHistory counts the runs the clamp dropped, and is
	// omitted when nothing was excluded.
	RunsExcludedBeforePRHistory int `json:"runs_excluded_before_pr_history,omitempty"`
	// Note explains the exclusion in one short sentence when it happened.
	Note string `json:"note,omitempty"`
}

// contributeEffectiveModelRow is one canonical model. Score is the rank key:
// the Wilson 95% lower bound of first-pass merges over merged PRs, multiplied
// by (1 − upper Wilson bound of the failure rate) and (1 − upper Wilson bound
// of the nothing-to-ship rate) from the run log (a row with no runs keeps the
// bound as-is). Unattributed rows (model unknown) are never ranked.
type contributeEffectiveModelRow struct {
	Model              string                       `json:"model"`
	Backend            string                       `json:"backend"`
	Backends           []string                     `json:"backends,omitempty"`
	Sources            []governorPRModelSource      `json:"sources,omitempty"`
	Runtime            string                       `json:"runtime"`
	EffectivenessRank  int                          `json:"effectiveness_rank,omitempty"`
	Unattributed       bool                         `json:"unattributed,omitempty"`
	Score              float64                      `json:"score"`
	PRs                int                          `json:"prs"`
	MergedPRs          int                          `json:"merged_prs"`
	FirstPassMerged    int                          `json:"first_pass_merged"`
	FirstPassMergeRate float64                      `json:"first_pass_merge_rate"`
	AvgReviewRounds    float64                      `json:"avg_review_rounds"`
	AvgFixAttempts     float64                      `json:"avg_fix_attempts"`
	RunCount           int                          `json:"runs"`
	VerifiedPRRuns     int                          `json:"verified_pr_runs"`
	VerifiedPRRunRate  float64                      `json:"verified_pr_run_rate"`
	FailedRuns         int                          `json:"failed_runs"`
	FailureRate        float64                      `json:"failure_rate"`
	NothingToShipRuns  int                          `json:"nothing_to_ship_runs"`
	NothingToShipRate  float64                      `json:"nothing_to_ship_rate"`
	MostReworked       []governorPRMostReworkedItem `json:"most_reworked,omitempty"`
	// EnvironmentFailedRuns are runs the contributor's own runtime or AI
	// account refused (quota, login). They are kept out of RunCount, the
	// rates and Score: the model never got to work (#21751).
	EnvironmentFailedRuns int `json:"environment_failed_runs"`
	// Failure attribution (#22323, part of #22313): the failed runs split by
	// what caused them, so a broken setup can no longer sink a model that
	// does well elsewhere. TaskFailedRuns are failures the work earned on
	// its merits (failure_kind "task"); UnspecifiedFailedRuns are failures
	// no relay classified — shown as their own count so gaps in
	// classification stay visible; SetupFailedRuns is the sum of environment
	// and unspecified failures, the setup-reliability numerator.
	TaskFailedRuns        int `json:"task_failed_runs"`
	UnspecifiedFailedRuns int `json:"unspecified_failed_runs"`
	SetupFailedRuns       int `json:"setup_failed_runs"`
	// SetupReliability is the share of all attempted runs (every terminal
	// run record: Runs plus environment and unspecified failures) that did
	// not fail for setup reasons. 0 when nothing was attempted.
	SetupReliability float64 `json:"setup_reliability"`
	// failureAttribution is the resolved scoring mode (see
	// normalizeEffectiveModelsFailureAttribution); it picks which failed-run
	// count and denominator effectiveModelScore reads. Unexported: it is a
	// scoring knob, not row data.
	failureAttribution string
	// Sample size (n) and Wilson 95% interval [low, high] behind each
	// primary rate (#22319): merged PRs for first pass, runs for the three
	// run rates. A *_ci field is omitted when its n is 0. Filled by
	// annotateEffectiveModelRateIntervals.
	FirstPassMergeRateN  int       `json:"first_pass_merge_rate_n"`
	FirstPassMergeRateCI []float64 `json:"first_pass_merge_rate_ci,omitempty"`
	VerifiedPRRunRateN   int       `json:"verified_pr_run_rate_n"`
	VerifiedPRRunRateCI  []float64 `json:"verified_pr_run_rate_ci,omitempty"`
	FailureRateN         int       `json:"failure_rate_n"`
	FailureRateCI        []float64 `json:"failure_rate_ci,omitempty"`
	NothingToShipRateN   int       `json:"nothing_to_ship_rate_n"`
	NothingToShipRateCI  []float64 `json:"nothing_to_ship_rate_ci,omitempty"`

	// Evidence breadth (#22314): distinct contributors, repos and run
	// configurations behind the row, and the largest single contributor and
	// configuration shares. Contributors and configurations come from the
	// run log when the row has runs, else from its PRs. Concentrated is set
	// when either share exceeds the response's concentration_threshold.
	DistinctContributors   int     `json:"distinct_contributors,omitempty"`
	DistinctRepos          int     `json:"distinct_repos,omitempty"`
	DistinctConfigurations int     `json:"distinct_configurations,omitempty"`
	TopContributorShare    float64 `json:"top_contributor_share,omitempty"`
	TopConfigurationShare  float64 `json:"top_configuration_share,omitempty"`
	Concentrated           bool    `json:"concentrated,omitempty"`
	// DifficultyMix counts merged PRs per difficulty bucket; the counts sum
	// to MergedPRs.
	DifficultyMix *effectiveDifficultyMix `json:"difficulty_mix,omitempty"`
	// AdjustedScore is Score times DifficultyFactor (capped at 1): how much
	// harder this row's mix of easy, medium and hard PRs was than the
	// population's. AdjustedFallback marks a row with no merged PR of known
	// difficulty, whose adjusted score equals its raw score.
	AdjustedScore    float64 `json:"adjusted_score,omitempty"`
	DifficultyFactor float64 `json:"difficulty_factor,omitempty"`
	AdjustedFallback bool    `json:"adjusted_fallback,omitempty"`
	// Tier groups ranked rows whose ScoreInterval overlaps the tier leader's
	// (assignEffectiveModelTiers); unranked rows have neither.
	Tier          int       `json:"tier,omitempty"`
	ScoreInterval []float64 `json:"score_interval,omitempty"`
	// First-push CI, maintainer edits, closed-unmerged and timing (#22347).
	effectiveModelQualityColumns
}

type effectiveRunStats struct {
	Runs                  int
	VerifiedPRRuns        int
	FailedRuns            int
	TaskFailedRuns        int
	UnspecifiedFailedRuns int
	NothingToShipRuns     int
	EnvironmentFailedRuns int
	// claimToPRMinutes are the verified-PR runs' claim-to-PR times, filled
	// by addEffectiveClaimToPR (#22347).
	claimToPRMinutes []int
	backends         map[string]bool
	sources          map[string]*governorPRModelSource
}

func (s *Server) handleContributeEffectiveModels(w http.ResponseWriter, r *http.Request) {
	window := normalizeGovernorPRModelsWindow(r.URL.Query().Get("window"))
	filter := normalizeEffectiveModelsFilter(r.URL.Query().Get("filter"))
	attribution := normalizeEffectiveModelsFailureAttribution(r.URL.Query().Get("failures"))
	sample := s.effectiveModelsSample().withQuery(r.URL.Query())
	order := normalizeEffectiveModelsSort(r.URL.Query().Get("sort"))

	actionable := s.lastActionableForPRModels()
	prs, history := s.prModelsAttributedPRs(actionable)
	windowDur := governorPRModelsWindowDuration(window)
	runs, rotated, _ := readEffectiveModelRuns(s.effectiveModelTaskRunLogPath(), windowDur)
	now := time.Now()
	// #22324: the PR-history window clamp must run BEFORE aggregation, so no
	// row is scored on runs older than its PR history. Coverage is therefore
	// computed first and carried into the response below.
	cov := effectiveModelsCoverage(windowDur, ghpkg.AttributedClosedPRLookback(), runs, rotated, now)
	applyAttributedPRHistoryCoverage(&cov, history, prs, windowDur, now)
	runs = clampRunsToPRHistory(runs, &cov, now)
	resp := aggregateContributeEffectiveModelsSuperseded(prs, runs, window, filter, sample, order, governorPRModelsSupersededKeys(prs, actionable.PRs.Items), now, attribution)
	resp.Coverage = cov
	annotateEffectiveModelRateIntervals(&resp)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// annotateEffectiveModelRateIntervals fills the sample size and Wilson
// interval of every primary rate on the model rows and the run
// configuration rows (#22319).
func annotateEffectiveModelRateIntervals(resp *contributeEffectiveModelsResponse) {
	for _, list := range [][]contributeEffectiveModelRow{resp.Ranked, resp.Insufficient} {
		for i := range list {
			list[i].setRateIntervals()
		}
	}
	for _, list := range [][]contributeEffectiveConfigRow{resp.Configurations.Ranked, resp.Configurations.Insufficient} {
		for i := range list {
			list[i].setRateIntervals()
		}
	}
}

// setRateIntervals sets each primary rate's n and Wilson interval from the
// row's counts: merged PRs for first pass, the attribution mode's run
// denominator for the run rates (#22323 — in model mode the unspecified
// failures leave the denominator, so the interval brackets the rate the row
// actually displays).
func (row *contributeEffectiveModelRow) setRateIntervals() {
	row.FirstPassMergeRateN = row.MergedPRs
	row.FirstPassMergeRateCI = wilsonCI(row.FirstPassMerged, row.MergedPRs)
	runs, failed := row.RunCount, row.FailedRuns
	if normalizeEffectiveModelsFailureAttribution(row.failureAttribution) == effectiveModelsFailureAttributionModel {
		runs -= row.UnspecifiedFailedRuns
		failed = row.TaskFailedRuns
	}
	row.VerifiedPRRunRateN = runs
	row.VerifiedPRRunRateCI = wilsonCI(row.VerifiedPRRuns, runs)
	row.FailureRateN = runs
	row.FailureRateCI = wilsonCI(failed, runs)
	row.NothingToShipRateN = runs
	row.NothingToShipRateCI = wilsonCI(row.NothingToShipRuns, runs)
}

func effectiveModelsMinMergedPRs() int {
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(effectiveModelsMinPRsEnv))); err == nil && n >= 1 && n <= 1000 {
		return n
	}
	return effectiveModelsDefaultMinMergedPRs
}

func normalizeEffectiveModelsFilter(filter string) string {
	switch strings.ToLower(strings.TrimSpace(filter)) {
	case effectiveModelsFilterContributor:
		return effectiveModelsFilterContributor
	case effectiveModelsFilterHive:
		return effectiveModelsFilterHive
	default:
		return effectiveModelsFilterAll
	}
}

func governorPRModelsWindowDuration(window string) time.Duration {
	switch normalizeGovernorPRModelsWindow(window) {
	case governorPRModelsWindow7d:
		return governorPRModelsDays7 * 24 * time.Hour
	case governorPRModelsWindow30d:
		return governorPRModelsDays30 * 24 * time.Hour
	default:
		return 0
	}
}

func (s *Server) effectiveModelTaskRunLogPath() string {
	if s != nil && s.contributeHub != nil {
		return s.contributeHub.taskRunLogPath()
	}
	if s != nil {
		return filepath.Join(s.contributorsDirOrDefault(), taskRunLogFileName)
	}
	return taskRunLogPath
}

// readEffectiveModelRuns reads the rotated ".1" predecessor and the live
// task-run log (oldest first) so 30d/All windows see every retained run, not
// just the records written since the last rotation. rotated reports whether a
// rotation has happened, i.e. whether older history may have been discarded.
func readEffectiveModelRuns(path string, window time.Duration) ([]TaskRunRecord, bool, error) {
	taskRunMu.Lock()
	prev, prevErr := os.ReadFile(path + ".1")
	data, err := os.ReadFile(path)
	taskRunMu.Unlock()
	rotated := prevErr == nil
	if prevErr != nil && !os.IsNotExist(prevErr) {
		return nil, false, prevErr
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, rotated, err
	}
	cutoff := ""
	if window > 0 {
		cutoff = time.Now().UTC().Add(-window).Format(time.RFC3339)
	}
	var out []TaskRunRecord
	for _, line := range strings.Split(string(prev)+"\n"+string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec TaskRunRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		if cutoff != "" && rec.TS < cutoff {
			continue
		}
		out = append(out, rec)
	}
	return out, rotated, nil
}

// effectiveModelsCoverage describes the history behind a response. Closed PRs
// are partial whenever the window (All = unbounded) reaches past the scan's
// lookback. Runs are partial only once the log has rotated and the oldest
// retained run is newer than the window start.
func effectiveModelsCoverage(window, closedPRLookback time.Duration, runs []TaskRunRecord, rotated bool, now time.Time) contributeEffectiveModelsCoverage {
	cov := contributeEffectiveModelsCoverage{
		ClosedPRLookbackDays: int(closedPRLookback / (24 * time.Hour)),
		ClosedPRsPartial:     window <= 0 || window > closedPRLookback,
	}
	for _, rec := range runs {
		if rec.TS != "" && (cov.RunsSince == "" || rec.TS < cov.RunsSince) {
			cov.RunsSince = rec.TS
		}
	}
	if rotated {
		if window <= 0 || cov.RunsSince == "" {
			cov.RunsPartial = true
		} else {
			cov.RunsPartial = cov.RunsSince > now.UTC().Add(-window).Format(time.RFC3339)
		}
	}
	return cov
}

func aggregateContributeEffectiveModels(prs []ghpkg.PullRequest, runs []TaskRunRecord, window, filter string, minMergedPRs int, now time.Time) contributeEffectiveModelsResponse {
	return aggregateContributeEffectiveModelsSample(prs, runs, window, filter, effectiveModelsSample{MinMergedPRs: minMergedPRs}, now, effectiveModelsFailureAttributionModel)
}

func aggregateContributeEffectiveModelsSample(prs []ghpkg.PullRequest, runs []TaskRunRecord, window, filter string, sample effectiveModelsSample, now time.Time, attribution string) contributeEffectiveModelsResponse {
	return aggregateContributeEffectiveModelsSorted(prs, runs, window, filter, sample, effectiveModelsSortRaw, now, attribution)
}

func aggregateContributeEffectiveModelsSorted(prs []ghpkg.PullRequest, runs []TaskRunRecord, window, filter string, sample effectiveModelsSample, order string, now time.Time, attribution string) contributeEffectiveModelsResponse {
	return aggregateContributeEffectiveModelsSuperseded(prs, runs, window, filter, sample, order, governorPRModelsSupersededKeys(prs), now, attribution)
}

// aggregateContributeEffectiveModelsSuperseded is the aggregation with the
// superseded-PR keys the close-reason split uses, so the handler can pass the
// same set /api/governor/pr-models does (#22347).
func aggregateContributeEffectiveModelsSuperseded(prs []ghpkg.PullRequest, runs []TaskRunRecord, window, filter string, sample effectiveModelsSample, order string, superseded map[string]bool, now time.Time, attribution string) contributeEffectiveModelsResponse {
	window = normalizeGovernorPRModelsWindow(window)
	filter = normalizeEffectiveModelsFilter(filter)
	attribution = normalizeEffectiveModelsFailureAttribution(attribution)
	contributorPRs := contributorPRKeysFromRuns(runs)
	filtered := make([]ghpkg.PullRequest, 0, len(prs))
	for _, pr := range prs {
		key := effectivePRKey(effectivePRRepo(pr), pr.Number)
		isContributor := contributorPRs[key]
		if filter == effectiveModelsFilterContributor && !isContributor {
			continue
		}
		if filter == effectiveModelsFilterHive && isContributor {
			continue
		}
		filtered = append(filtered, pr)
	}
	prAgg := aggregateGovernorPRModels(filtered, window, now)
	applyGovernorPRModelCloseReasons(&prAgg, filtered, superseded, now)
	resp, sample := rankEffectiveModels(prAgg, filtered, runs, filter, sample, attribution)
	applyEffectiveModelsEvidence(&resp, collectEffectiveModelEvidence(filtered, runs, window, filter, now), order)
	resp.ModelRollup = runStatsModelRollup
	resp.Configurations = aggregateEffectiveConfigurations(filtered, runs, window, filter, sample, now, attribution)
	return resp
}

// rankEffectiveModels is the one model-level aggregation path behind both
// /api/contribute/effective-models and /api/governor/pr-models (#22317): it
// rolls the run log up for filter, resolves the sample rule against it (the
// runs basis falls back to merged PRs when there is no run data) and ranks
// the rows. prs supply the PR creation times behind claim-to-PR (#22347).
// The resolved sample is returned so the per-effort and
// per-configuration splits apply the same rule.
func rankEffectiveModels(prAgg governorPRModelsResponse, prs []ghpkg.PullRequest, runs []TaskRunRecord, filter string, sample effectiveModelsSample, attribution string) (contributeEffectiveModelsResponse, effectiveModelsSample) {
	runStats := aggregateEffectiveRunStats(runs, filter)
	addEffectiveClaimToPR(runStats, runs, prs, effectiveRunStatsModelKey)
	sample = sample.resolved(runStats)
	return aggregateEffectiveModelsFromPRAggregationSample(prAgg, runStats, filter, sample, attribution), sample
}

// aggregateEffectiveRunStats is the model-only rollup of the run log, keyed
// by canonical model; aggregateEffectiveRunStatsByConfig is the split by run
// configuration (#21933).
func aggregateEffectiveRunStats(runs []TaskRunRecord, filter string) map[string]*effectiveRunStats {
	return aggregateEffectiveRunStatsKeyed(runs, filter, effectiveRunStatsModelKey)
}

// effectiveRunStatsModelKey keys the model-only rollup: the canonical model.
func effectiveRunStatsModelKey(_ TaskRunRecord, model string) string { return model }

// aggregateEffectiveRunStatsKeyed groups the run log by key(rec, canonical
// model): the model alone, or the model plus effort for split rows (#21605).
func aggregateEffectiveRunStatsKeyed(runs []TaskRunRecord, filter string, key func(TaskRunRecord, string) string) map[string]*effectiveRunStats {
	runStats := map[string]*effectiveRunStats{}
	if normalizeEffectiveModelsFilter(filter) == effectiveModelsFilterHive {
		return runStats
	}
	for _, rec := range runs {
		rawModel := ghpkg.NormalizeAttributionModel(rec.Model)
		model := modelfamily.Canonical(rec.Model)
		backend := ghpkg.NormalizeAttributionValue(rec.Backend)
		k := key(rec, model)
		st := runStats[k]
		if st == nil {
			st = &effectiveRunStats{backends: map[string]bool{}, sources: map[string]*governorPRModelSource{}}
			runStats[k] = st
		}
		st.backends[backend] = true
		srcKey := rawModel + "\x00" + backend
		if st.sources[srcKey] == nil {
			st.sources[srcKey] = &governorPRModelSource{Model: rawModel, Backend: backend}
		}
		if taskRunEnvironmentFailure(rec) {
			st.EnvironmentFailedRuns++
			continue
		}
		st.Runs++
		if rec.PRVerified {
			st.VerifiedPRRuns++
		}
		if rec.Outcome == outcomeFailed {
			st.FailedRuns++
			// #22323: the failed runs split by what caused them. FailedRuns
			// keeps its old meaning (every non-environment failure) so the
			// "all" attribution mode is exactly today's numbers; the split
			// feeds the model-attributable score and the setup-reliability
			// column.
			switch NormalizeTaskFailureKind(rec.FailureKind) {
			case TaskFailureKindTask:
				st.TaskFailedRuns++
			case TaskFailureKindUnspecified:
				st.UnspecifiedFailedRuns++
			}
		}
		if rec.Outcome == outcomeCompleted && !rec.PRVerified {
			st.NothingToShipRuns++
		}
	}
	return runStats
}

func aggregateEffectiveModelsFromPRAggregationSample(prAgg governorPRModelsResponse, runStats map[string]*effectiveRunStats, filter string, sample effectiveModelsSample, attribution string) contributeEffectiveModelsResponse {
	filter = normalizeEffectiveModelsFilter(filter)
	sample = sample.resolved(runStats)
	attribution = normalizeEffectiveModelsFailureAttribution(attribution)
	rows := map[string]*contributeEffectiveModelRow{}
	for _, b := range prAgg.Buckets {
		row := effectiveRowForModel(rows, b.Model)
		row.Backends = append([]string(nil), b.Backends...)
		row.Backend = b.Backend
		row.Sources = append([]governorPRModelSource(nil), b.Sources...)
		row.PRs = b.PRs
		row.MergedPRs = b.Merged
		row.FirstPassMerged = b.Rework.FirstPassMerged
		row.FirstPassMergeRate = b.Rework.FirstPassMergeRate
		row.AvgReviewRounds = b.Rework.AvgReviewRounds
		row.AvgFixAttempts = b.Rework.AvgFixAttempts
		row.setBucketQuality(b)
	}
	for model, st := range runStats {
		row := effectiveRowForModel(rows, model)
		row.failureAttribution = attribution
		if row.Backend == "" {
			row.Backends, row.Backend = joinedBackends(st.backends)
			for _, src := range st.sources {
				row.Sources = append(row.Sources, *src)
			}
			sort.Slice(row.Sources, func(i, j int) bool {
				if row.Sources[i].Model != row.Sources[j].Model {
					return row.Sources[i].Model < row.Sources[j].Model
				}
				return row.Sources[i].Backend < row.Sources[j].Backend
			})
		}
		row.setRunStats(st)
	}
	for _, item := range prAgg.MostReworked {
		row := effectiveRowForModel(rows, item.Model)
		row.MostReworked = append(row.MostReworked, item)
	}

	resp := contributeEffectiveModelsResponse{Window: prAgg.Window, Filter: filter, MinMergedPRs: sample.MinMergedPRs, MinRuns: sample.MinRuns, FailureAttribution: attribution}
	hidden := 0
	for _, row := range rows {
		row.Runtime = effectiveModelRuntimeForSources(row.Model, row.Backend, row.Sources)
		row.Unattributed = row.Model == modelfamily.Unknown
		row.failureAttribution = attribution
		row.Score = effectiveModelScore(*row)
		if sample.ranks(*row) {
			resp.Ranked = append(resp.Ranked, *row)
		} else {
			resp.Insufficient = append(resp.Insufficient, *row)
			if !row.Unattributed {
				hidden++
			}
		}
	}
	resp.effectiveModelsSampleReport = sample.report(hidden)
	sortEffectiveModelRows(resp.Ranked, true)
	sortEffectiveModelRows(resp.Insufficient, false)
	for i := range resp.Ranked {
		resp.Ranked[i].EffectivenessRank = i + 1
	}
	return resp
}

func effectiveRowForModel(rows map[string]*contributeEffectiveModelRow, model string) *contributeEffectiveModelRow {
	row := rows[model]
	if row == nil {
		row = &contributeEffectiveModelRow{Model: model}
		rows[model] = row
	}
	return row
}

// setRunStats copies a run-log aggregate onto the row; nil leaves it unmeasured.
// The rates follow the row's failure attribution (#22323): in the default
// "model" mode they are computed over the model-attributable runs (unspecified
// failures leave the denominator, the same way environment failures already
// do), in "all" mode over every non-environment run, exactly today's values.
func (row *contributeEffectiveModelRow) setRunStats(st *effectiveRunStats) {
	if st == nil {
		return
	}
	row.RunCount = st.Runs
	row.VerifiedPRRuns = st.VerifiedPRRuns
	row.FailedRuns = st.FailedRuns
	row.TaskFailedRuns = st.TaskFailedRuns
	row.UnspecifiedFailedRuns = st.UnspecifiedFailedRuns
	row.EnvironmentFailedRuns = st.EnvironmentFailedRuns
	row.SetupFailedRuns = st.EnvironmentFailedRuns + st.UnspecifiedFailedRuns
	row.NothingToShipRuns = st.NothingToShipRuns
	// Attempted runs: every terminal run record. Runs already holds the
	// completed runs and the task and unspecified failures; only the
	// environment failures were skipped, so they are added back. Setup
	// reliability is the share of attempted runs that did not fail for
	// setup reasons (#22313).
	attempted := st.Runs + st.EnvironmentFailedRuns
	if attempted > 0 {
		row.SetupReliability = float64(attempted-row.SetupFailedRuns) / float64(attempted)
	}
	row.setClaimToPR(st.claimToPRMinutes)
	if st.Runs > 0 {
		denom := st.Runs
		failed := st.FailedRuns
		if normalizeEffectiveModelsFailureAttribution(row.failureAttribution) == effectiveModelsFailureAttributionModel {
			// Unspecified failures are neither charged nor counted: the
			// relay could not prove whose fault they were (#22323 decision).
			denom -= st.UnspecifiedFailedRuns
			failed = st.TaskFailedRuns
		}
		if denom > 0 {
			row.VerifiedPRRunRate = float64(st.VerifiedPRRuns) / float64(denom)
			row.FailureRate = float64(failed) / float64(denom)
			row.NothingToShipRate = float64(st.NothingToShipRuns) / float64(denom)
		}
	}
}

// wilsonLowerBound is the lower end of the Wilson score interval for
// successes/n at effectiveModelsWilsonZ: 5/5 reads ~0.57, 21/22 ~0.78,
// 203/313 ~0.60, so a perfect score on a handful of PRs cannot out-rank a
// near-perfect score on many.
func wilsonLowerBound(successes, n int) float64 {
	if n <= 0 || successes <= 0 {
		return 0
	}
	low, _, _ := wilsonInterval(successes, n)
	return low
}

// wilsonInterval is the Wilson score interval for successes/n at
// effectiveModelsWilsonZ. ok is false when n <= 0 (no denominator, so no
// interval). successes is clamped into [0, n].
func wilsonInterval(successes, n int) (low, high float64, ok bool) {
	if n <= 0 {
		return 0, 0, false
	}
	if successes < 0 {
		successes = 0
	}
	if successes > n {
		successes = n
	}
	z := effectiveModelsWilsonZ
	nf := float64(n)
	p := float64(successes) / nf
	denom := 1 + z*z/nf
	centre := p + z*z/(2*nf)
	margin := z * math.Sqrt(p*(1-p)/nf+z*z/(4*nf*nf))
	low = math.Max(0, math.Min(p, (centre-margin)/denom))
	high = math.Min(1, math.Max(p, (centre+margin)/denom))
	return low, high, true
}

// wilsonCI returns [low, high] for the JSON *_ci fields, or nil (omitted)
// when n <= 0.
func wilsonCI(successes, n int) []float64 {
	low, high, ok := wilsonInterval(successes, n)
	if !ok {
		return nil
	}
	return []float64{low, high}
}

// effectiveModelScore is the composite rank key: Wilson lower bound of
// first-pass merges over merged PRs × (1 − upper Wilson bound of the failure
// rate) × (1 − upper Wilson bound of the nothing-to-ship rate). The run
// factors are scored pessimistically like first pass, so 0 failures in 3 runs
// is not worth a full 1.0 (#21606). A row with no runs keeps the first-pass
// bound alone: hive-agent PRs never have contributor runs.
//
// Failure attribution (#22323, part of #22313): in the default "model" mode
// the failure factor charges only TaskFailedRuns, over the
// model-attributable runs (RunCount minus the unspecified failures), so a
// setup that crashes before the agent starts cannot sink the model's rank;
// environment failures were already excluded (#21751) and unspecified ones
// are left out the same way rather than charged, because the relay cannot
// prove they are the model's fault. Nothing-to-ship stays charged: the agent
// ran and shipped nothing. "all" restores the previous behavior.
func effectiveModelScore(row contributeEffectiveModelRow) float64 {
	score := wilsonLowerBound(row.FirstPassMerged, row.MergedPRs)
	if row.RunCount > 0 {
		runs := row.RunCount
		failed := row.FailedRuns
		nothingToShip := row.NothingToShipRuns
		if normalizeEffectiveModelsFailureAttribution(row.failureAttribution) == effectiveModelsFailureAttributionModel {
			runs -= row.UnspecifiedFailedRuns
			failed = row.TaskFailedRuns
		}
		if runs > 0 {
			score *= math.Max(0, 1-wilsonUpperBound(failed, runs))
			score *= math.Max(0, 1-wilsonUpperBound(nothingToShip, runs))
		}
	}
	return score
}

// wilsonUpperBound is the upper end of the Wilson score interval for
// successes/n; 0 when n <= 0.
func wilsonUpperBound(successes, n int) float64 {
	_, high, ok := wilsonInterval(successes, n)
	if !ok {
		return 0
	}
	return high
}

// effectiveModelRuntimeForSources classifies a canonical row from its raw
// spellings (the provider prefix that marks a Pi row hosted or local is
// stripped from the canonical id): one verdict when every source agrees,
// "mixed" when hosted and local both appear.
func effectiveModelRuntimeForSources(model, backend string, sources []governorPRModelSource) string {
	if len(sources) == 0 {
		return effectiveModelRuntime(model, backend)
	}
	seen := map[string]bool{}
	for _, src := range sources {
		seen[effectiveModelRuntime(src.Model, src.Backend)] = true
	}
	switch {
	case seen["hosted"] && seen["local"]:
		return "mixed"
	case seen["hosted"]:
		return "hosted"
	case seen["local"]:
		return "local"
	default:
		return "unknown"
	}
}

func contributorPRKeysFromRuns(runs []TaskRunRecord) map[string]bool {
	out := map[string]bool{}
	for _, rec := range runs {
		if !rec.PRVerified {
			continue
		}
		repo, number := parsePRURL(rec.PRURL)
		if repo == "" || number == 0 {
			continue
		}
		out[effectivePRKey(repo, number)] = true
	}
	return out
}

func parsePRURL(raw string) (string, int) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", 0
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 4 || parts[2] != "pull" {
		return "", 0
	}
	n, err := strconv.Atoi(parts[3])
	if err != nil || n <= 0 {
		return "", 0
	}
	return parts[0] + "/" + parts[1], n
}

// effectivePRRepo returns the canonical owner/repo for a PR record. pr.Repo
// may be a short configured name ("documentation") while run-log keys come
// from full PR URLs, so the URL is authoritative when it parses; it also keeps
// same-named repositories under different owners distinct.
func effectivePRRepo(pr ghpkg.PullRequest) string {
	if repo, n := parsePRURL(pr.URL); repo != "" && n == pr.Number {
		return repo
	}
	return pr.Repo
}

func effectivePRKey(repo string, number int) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
}

// effectiveModelHostedProviders are Pi provider prefixes ("provider/model")
// whose inference runs on a hosted API even though the Pi CLI runs locally.
var effectiveModelHostedProviders = map[string]bool{
	"anthropic":      true,
	"azure-openai":   true,
	"github-copilot": true,
	"google":         true,
	"groq":           true,
	"mistral":        true,
	"openai":         true,
	"openai-codex":   true,
	"openrouter":     true,
	"xai":            true,
}

// effectiveModelRuntime classifies where inference runs, not where the CLI
// runs: a Pi row is local only when its model names a local provider, hosted
// when it names a hosted one, and unknown otherwise.
func effectiveModelRuntime(model, backend string) string {
	b := strings.ToLower(strings.TrimSpace(backend))
	m := strings.ToLower(strings.TrimSpace(model))
	provider := ""
	if i := strings.Index(m, "/"); i > 0 {
		provider = m[:i]
	}
	switch {
	case strings.Contains(m, "gguf") || strings.Contains(m, "lemonade/") || strings.Contains(m, "ollama"):
		return "local"
	case b == "copilot" || b == "claude" || b == "openai" || b == "gemini":
		return "hosted"
	case b == "pi" && effectiveModelHostedProviders[provider]:
		return "hosted"
	default:
		return "unknown"
	}
}

func sortEffectiveModelRows(rows []contributeEffectiveModelRow, ranked bool) {
	sort.SliceStable(rows, func(i, j int) bool { return effectiveModelRowLess(rows[i], rows[j], ranked) })
}

// effectiveModelRowLess orders rows for ranking: attributed first, then score
// (when ranked), merged PRs, fewer review rounds and fix attempts, and name.
func effectiveModelRowLess(a, b contributeEffectiveModelRow, ranked bool) bool {
	if a.Unattributed != b.Unattributed {
		return !a.Unattributed
	}
	if ranked && a.Score != b.Score {
		return a.Score > b.Score
	}
	if a.MergedPRs != b.MergedPRs {
		return a.MergedPRs > b.MergedPRs
	}
	if a.AvgReviewRounds != b.AvgReviewRounds {
		return a.AvgReviewRounds < b.AvgReviewRounds
	}
	if a.AvgFixAttempts != b.AvgFixAttempts {
		return a.AvgFixAttempts < b.AvgFixAttempts
	}
	if a.Model != b.Model {
		return a.Model < b.Model
	}
	return a.Backend < b.Backend
}

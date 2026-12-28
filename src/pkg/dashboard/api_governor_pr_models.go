package dashboard

import (
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

const (
	governorPRModelsWindow7d  = "7d"
	governorPRModelsWindow30d = "30d"
	governorPRModelsWindowAll = "all"

	governorPRModelsDays7  = 7
	governorPRModelsDays30 = 30
)

type governorPRModelsResponse struct {
	Window       string                               `json:"window"`
	MinMergedPRs int                                  `json:"min_merged_prs"`
	MinRuns      int                                  `json:"min_runs"`
	Total        int                                  `json:"total"`
	Buckets      []governorPRModelBucket              `json:"buckets"`
	Unknown      int                                  `json:"unknown"`
	MostReworked []governorPRMostReworkedItem         `json:"most_reworked,omitempty"`
	FixerQueue   map[string]governor.FixerQueueStatus `json:"fixer_queue,omitempty"`
	// Coverage discloses how much history the counts rest on (same shape as
	// /api/contribute/effective-models). EarliestPRCreatedAt is the oldest
	// created_at among the PRs counted, omitted when there are none.
	Coverage            contributeEffectiveModelsCoverage `json:"coverage"`
	EarliestPRCreatedAt string                            `json:"earliest_pr_created_at,omitempty"`
	// HiveCostCoverage describes the launch-cost snapshot behind each
	// bucket's hive_cost (#18717). Always present; Ready=false means no
	// bucket carries hive_cost.
	HiveCostCoverage governorPRModelsHiveCostCoverage `json:"hive_cost_coverage"`
	// ModelRollup labels Buckets as the model-only rollup ("model_only"):
	// each bucket mixes every run configuration of its model. Each bucket's
	// Configurations is the per-configuration split (#21933).
	ModelRollup string `json:"model_rollup,omitempty"`
	// The applied sample rule (#22317), as the model-level rank
	// (rankEffectiveModels) resolved it from the request.
	effectiveModelsSampleReport
	// Sort is the order each bucket's effectiveness rank and tier follow
	// ("raw" or "adjusted", ?sort=); ConcentrationThreshold is the share
	// above which a row is flagged as one setup (#22314).
	Sort                   string  `json:"sort,omitempty"`
	ConcentrationThreshold float64 `json:"concentration_threshold,omitempty"`
	// FailureAttribution echoes the resolved ?failures= mode behind the
	// effectiveness scores (#22323, part of #22313): "model" (default) or
	// "all". Same field and values as /api/contribute/effective-models.
	FailureAttribution string `json:"failure_attribution,omitempty"`
	// EffortSource echoes the resolved ?effort_source= filter behind the
	// per-effort effectiveness ranking (#22398): "measured" (default),
	// "all", or one stored provenance (observed, explicit_override,
	// inferred_default, unknown).
	EffortSource string `json:"effort_source,omitempty"`
	// RankBy / HalfLife / GroupBy echo the resolved ?rank_by=, ?half_life=
	// and ?group_by= knobs behind the effectiveness scores (#22335/#22346/
	// #22318), the same values and defaults as
	// /api/contribute/effective-models.
	RankBy   string `json:"rank_by,omitempty"`
	HalfLife string `json:"half_life,omitempty"`
	GroupBy  string `json:"group_by,omitempty"`
	// ConfigComparison is each executor model's run configurations side by
	// side with the delta against its solo configuration (#22356): the same
	// rows /api/contribute/effective-models serves as executor_comparison.
	ConfigComparison []effectiveModelsExecutorComparison `json:"config_comparison,omitempty"`
	// SplitRows is the model x effort x run configuration view (#22318),
	// present only when ?group_by=model_effort_config.
	SplitRows *governorPRModelSplitRows `json:"split_rows,omitempty"`
	// Applied dimension filters and segmentation breakdowns (#24046).
	effectiveModelsQueryFilter
	modelStatsSource
	Segments *effectiveModelsSegments `json:"segments,omitempty"`
}

// governorPRModelSplitRows is the split view of the PRs-by-model
// effectiveness ranking (#22318): the same rows
// /api/contribute/effective-models ranks in that mode.
type governorPRModelSplitRows struct {
	Ranked       []contributeEffectiveModelRow `json:"ranked"`
	Insufficient []contributeEffectiveModelRow `json:"insufficient"`
}

// governorPRModelBucket is one canonical model (modelfamily.Canonical folds
// "openai-codex/gpt-6.1-sol", "gpt-6.1-sol" and "gpt-6.1-sol:high" into one
// row). Backend lists the distinct backends that drove it, comma-joined;
// Sources keeps the raw model/backend spellings and their counts so the
// dashboard can show them in a tooltip.
type governorPRModelBucket struct {
	Model          string                  `json:"model"`
	Backend        string                  `json:"backend"`
	Backends       []string                `json:"backends,omitempty"`
	Sources        []governorPRModelSource `json:"sources,omitempty"`
	PRs            int                     `json:"prs"`
	Merged         int                     `json:"merged"`
	ClosedUnmerged int                     `json:"closed_unmerged"`
	Open           int                     `json:"open"`
	// OutsideQueuePRs / OutsideQueueShare track PRs opened by registered
	// contributors outside the hive queue (#24055). Concrete models are 0
	// by construction; only unattributed buckets can be non-zero.
	OutsideQueuePRs   int                          `json:"outside_queue_prs"`
	OutsideQueueShare float64                      `json:"outside_queue_share"`
	Rework            governorPRModelRework        `json:"rework"`
	Effectiveness     governorPRModelEffectiveness `json:"effectiveness"`
	Agents            []governorPRModelAgentBucket `json:"agents,omitempty"`
	// Quality is the first-push CI and maintainer-edit split (#22347).
	Quality governorPRModelQuality `json:"quality"`
	// Efforts splits the bucket by the trailer's effort= value ("unknown"
	// when absent), sorted by PRs descending (hivecommons/hive#18715).
	Efforts []governorPRModelEffort `json:"efforts,omitempty"`
	// Configurations splits the bucket by run configuration identity (solo,
	// prewalk, advisor, prewalk+advisor, or legacy/unknown), each PR in
	// exactly one, PRs descending (#21933).
	Configurations []governorPRModelConfiguration `json:"configurations,omitempty"`
	// HiveCost is what this model's PRs cost the hive to review and repair
	// (#18717); omitted when the launch-cost snapshot is not ready.
	HiveCost *governorPRModelHiveCost `json:"hive_cost,omitempty"`

	// ClosedUnmergedReasons splits ClosedUnmerged by why the PR was closed
	// (#18719); the three counts always sum to ClosedUnmerged.
	ClosedUnmergedReasons governorPRModelCloseReasons `json:"closed_unmerged_reasons"`
	// Repos splits the bucket by canonical owner/repo (effectivePRRepo), PRs
	// descending. Weeks splits it by ISO week (Monday, UTC) of created_at,
	// oldest first, and is omitted for window=7d. Rework figures in both
	// cover merged PRs only, as Rework does.
	Repos []governorPRModelRepoBucket `json:"repos,omitempty"`
	Weeks []governorPRModelWeekBucket `json:"weeks,omitempty"`
}

// governorPRModelRepoBucket is one repository's share of a model bucket.
type governorPRModelRepoBucket struct {
	Repo               string  `json:"repo"`
	PRs                int     `json:"prs"`
	Merged             int     `json:"merged"`
	ClosedUnmerged     int     `json:"closed_unmerged"`
	Open               int     `json:"open"`
	FirstPassMerged    int     `json:"first_pass_merged"`
	FirstPassMergeRate float64 `json:"first_pass_merge_rate"`
	AvgReviewRounds    float64 `json:"avg_review_rounds"`
	AvgFixAttempts     float64 `json:"avg_fix_attempts"`
}

// governorPRModelWeekBucket is one ISO week's share of a model bucket.
// WeekStart is the Monday (UTC) as YYYY-MM-DD.
type governorPRModelWeekBucket struct {
	WeekStart          string  `json:"week_start"`
	PRs                int     `json:"prs"`
	Merged             int     `json:"merged"`
	FirstPassMerged    int     `json:"first_pass_merged"`
	FirstPassMergeRate float64 `json:"first_pass_merge_rate"`
	AvgReviewRounds    float64 `json:"avg_review_rounds"`
	AvgFixAttempts     float64 `json:"avg_fix_attempts"`
}

// governorPRModelWeekStart returns the Monday 00:00 UTC that starts t's ISO
// week, as YYYY-MM-DD.
func governorPRModelWeekStart(t time.Time) string {
	t = t.UTC()
	offset := (int(t.Weekday()) + 6) % 7 // Monday = 0
	return time.Date(t.Year(), t.Month(), t.Day()-offset, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
}

// governorPRModelRepoSlices finishes the per-repo slices, PRs descending.
func governorPRModelRepoSlices(repos map[string]*governorPRModelSliceState, names map[string]string) []governorPRModelRepoBucket {
	out := make([]governorPRModelRepoBucket, 0, len(repos))
	for key, st := range repos {
		rw := st.rework.finish()
		out = append(out, governorPRModelRepoBucket{
			Repo: names[key], PRs: st.prs, Merged: st.merged, ClosedUnmerged: st.closedUnmerged, Open: st.open,
			FirstPassMerged: rw.FirstPassMerged, FirstPassMergeRate: rw.FirstPassMergeRate,
			AvgReviewRounds: rw.AvgReviewRounds, AvgFixAttempts: rw.AvgFixAttempts,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PRs != out[j].PRs {
			return out[i].PRs > out[j].PRs
		}
		return out[i].Repo < out[j].Repo
	})
	return out
}

// governorPRModelWeekSlices finishes the per-week slices, oldest first.
func governorPRModelWeekSlices(weeks map[string]*governorPRModelSliceState) []governorPRModelWeekBucket {
	out := make([]governorPRModelWeekBucket, 0, len(weeks))
	for week, st := range weeks {
		rw := st.rework.finish()
		out = append(out, governorPRModelWeekBucket{
			WeekStart: week, PRs: st.prs, Merged: st.merged,
			FirstPassMerged: rw.FirstPassMerged, FirstPassMergeRate: rw.FirstPassMergeRate,
			AvgReviewRounds: rw.AvgReviewRounds, AvgFixAttempts: rw.AvgFixAttempts,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].WeekStart < out[j].WeekStart })
	return out
}

// governorPRModelSource is one raw attribution spelling folded into a bucket.
// The outcome and rework fields are computed over this source's PRs the same
// way the bucket's Rework is computed over merged PRs (hivecommons/hive#18715).
type governorPRModelSource struct {
	Model   string `json:"model"`
	Backend string `json:"backend"`
	PRs     int    `json:"prs"`
	Merged  int    `json:"merged"`
	governorPRModelSliceStats
}

// governorPRModelEffort is one effort= value within a bucket. Effectiveness
// ranks the (model, effort) pair on its own, with run stats from run records
// at that effort, under the same sample rule as the bucket (#21605).
type governorPRModelEffort struct {
	Effort      string `json:"effort"`
	EffortLabel string `json:"effort_label"`
	PRs         int    `json:"prs"`
	Merged      int    `json:"merged"`
	governorPRModelSliceStats
	Rework        governorPRModelRework         `json:"rework"`
	Effectiveness *governorPRModelEffectiveness `json:"effectiveness,omitempty"`
	// InferredRuns / UnknownRuns (#22398) count this row's run records
	// whose effort provenance is inferred_default or unknown. Filled only
	// in the combined view (?effort_source=all), where such runs are shown
	// alongside measured ones; a measured ranking counts neither.
	InferredRuns int `json:"inferred_runs,omitempty"`
	UnknownRuns  int `json:"unknown_runs,omitempty"`
}

// governorPRModelSliceStats are the outcome and rework figures shared by a
// bucket's per-source and per-effort slices.
type governorPRModelSliceStats struct {
	ClosedUnmerged     int     `json:"closed_unmerged"`
	Open               int     `json:"open"`
	SamplePRs          int     `json:"sample_prs"`
	FirstPassMerged    int     `json:"first_pass_merged"`
	FirstPassMergeRate float64 `json:"first_pass_merge_rate"`
	AvgReviewRounds    float64 `json:"avg_review_rounds"`
	AvgFixAttempts     float64 `json:"avg_fix_attempts"`
}

// governorPRModelSliceState accumulates one per-source or per-effort slice.
type governorPRModelSliceState struct {
	prs, merged, closedUnmerged, open int
	rework                            reworkAccumulator
}

func (st *governorPRModelSliceState) add(outcome string, rework ghpkg.PRReworkStats) {
	addOutcome(&st.prs, &st.merged, &st.closedUnmerged, &st.open, outcome)
	if outcome == "merged" {
		st.rework.add(rework)
	}
}

func (st *governorPRModelSliceState) finish() governorPRModelSliceStats {
	r := st.rework.finish()
	return governorPRModelSliceStats{
		ClosedUnmerged:     st.closedUnmerged,
		Open:               st.open,
		SamplePRs:          r.SamplePRs,
		FirstPassMerged:    r.FirstPassMerged,
		FirstPassMergeRate: r.FirstPassMergeRate,
		AvgReviewRounds:    r.AvgReviewRounds,
		AvgFixAttempts:     r.AvgFixAttempts,
	}
}

type governorPRModelRework struct {
	SamplePRs          int     `json:"sample_prs"`
	FirstPassMerged    int     `json:"first_pass_merged"`
	FirstPassMergeRate float64 `json:"first_pass_merge_rate"`
	// FirstPassMergeRateCI is the Wilson 95% interval [low, high]; omitted
	// when no merged PRs were sampled.
	FirstPassMergeRateCI []float64 `json:"first_pass_merge_rate_ci,omitempty"`
	AvgReviewRounds      float64   `json:"avg_review_rounds"`
	WorstReviewRounds    int       `json:"worst_review_rounds"`
	AvgFixAttempts       float64   `json:"avg_fix_attempts"`
	WorstFixAttempts     int       `json:"worst_fix_attempts"`
	AvgFollowUpCommits   float64   `json:"avg_follow_up_commits"`
	HumanChangeRequests  int       `json:"human_change_requests"`
	MedianTimeToMergeMin int       `json:"median_time_to_merge_minutes"`
	// TimeToMergeSamples is how many merged PRs had a time to merge, the
	// sample behind MedianTimeToMergeMin (#22347).
	TimeToMergeSamples      int `json:"time_to_merge_samples"`
	ReviewerPauseDelayedPRs int `json:"reviewer_pause_delayed_prs,omitempty"`
}

type governorPRModelEffectiveness struct {
	Rank               int     `json:"rank,omitempty"`
	Eligible           bool    `json:"eligible"`
	Unattributed       bool    `json:"unattributed,omitempty"`
	Score              float64 `json:"score"`
	MergedPRs          int     `json:"merged_prs"`
	OutsideQueuePRs    int     `json:"outside_queue_prs"`
	OutsideQueueShare  float64 `json:"outside_queue_share"`
	FirstPassMerged    int     `json:"first_pass_merged"`
	FirstPassMergeRate float64 `json:"first_pass_merge_rate"`
	RunCount           int     `json:"runs"`
	VerifiedPRRunRate  float64 `json:"verified_pr_run_rate"`
	FailureRate        float64 `json:"failure_rate"`
	NothingToShipRate  float64 `json:"nothing_to_ship_rate"`
	// VerifiedPRRuns / NothingToShipRuns and the run outcome split (#24302):
	// the counts the summary's run split reads, the same values as the
	// contributeEffectiveModelRow fields of the same names.
	VerifiedPRRuns    int `json:"verified_pr_runs"`
	NothingToShipRuns int `json:"nothing_to_ship_runs"`
	effectiveRunOutcomeSplit
	// Failure attribution (#22323, part of #22313): the failed-run split and
	// setup reliability behind the rates, so the governor view shows the
	// same columns as the contributor Operations card (#22325).
	TaskFailedRuns        int     `json:"task_failed_runs"`
	UnspecifiedFailedRuns int     `json:"unspecified_failed_runs"`
	EnvironmentFailedRuns int     `json:"environment_failed_runs"`
	SetupFailedRuns       int     `json:"setup_failed_runs"`
	SetupReliability      float64 `json:"setup_reliability"`
	// Wilson 95% intervals [low, high]; omitted when the denominator is 0
	// (merged PRs for the first-pass rate, runs for the three run rates).
	FirstPassMergeRateCI []float64 `json:"first_pass_merge_rate_ci,omitempty"`
	VerifiedPRRunRateCI  []float64 `json:"verified_pr_run_rate_ci,omitempty"`
	FailureRateCI        []float64 `json:"failure_rate_ci,omitempty"`
	NothingToShipRateCI  []float64 `json:"nothing_to_ship_rate_ci,omitempty"`
	// Sample size (n) behind each interval above (#22319).
	FirstPassMergeRateN int `json:"first_pass_merge_rate_n"`
	VerifiedPRRunRateN  int `json:"verified_pr_run_rate_n"`
	FailureRateN        int `json:"failure_rate_n"`
	NothingToShipRateN  int `json:"nothing_to_ship_rate_n"`

	// Evidence breadth, difficulty, adjusted score and tier: the same values
	// as the contributeEffectiveModelRow fields of the same names (#22314).
	DistinctContributors   int                     `json:"distinct_contributors,omitempty"`
	DistinctRepos          int                     `json:"distinct_repos,omitempty"`
	DistinctConfigurations int                     `json:"distinct_configurations,omitempty"`
	TopContributorShare    float64                 `json:"top_contributor_share,omitempty"`
	TopConfigurationShare  float64                 `json:"top_configuration_share,omitempty"`
	Concentrated           bool                    `json:"concentrated,omitempty"`
	DifficultyMix          *effectiveDifficultyMix `json:"difficulty_mix,omitempty"`
	// FirstPassByDifficulty and FirstPassByIssueQuality count the merged PRs
	// of each mix that needed no fix, so models can be compared on the same
	// kind of work.
	FirstPassByDifficulty        *effectiveDifficultyMix   `json:"first_pass_by_difficulty,omitempty"`
	FirstPassByIssueQuality      *effectiveIssueQualityMix `json:"first_pass_by_issue_quality,omitempty"`
	AdjustedScore                float64                   `json:"adjusted_score,omitempty"`
	DifficultyFactor             float64                   `json:"difficulty_factor,omitempty"`
	AdjustedFallback             bool                      `json:"adjusted_fallback,omitempty"`
	IssueQualityMix              *effectiveIssueQualityMix `json:"issue_quality_mix,omitempty"`
	IssueQualityAdjustedScore    float64                   `json:"issue_quality_adjusted_score,omitempty"`
	IssueQualityFactor           float64                   `json:"issue_quality_factor,omitempty"`
	IssueQualityAdjustedFallback bool                      `json:"issue_quality_adjusted_fallback,omitempty"`
	HarnessVersions              []string                  `json:"harness_versions,omitempty"`
	ReviewerModels               []string                  `json:"reviewer_models,omitempty"`
	HiveVersions                 []string                  `json:"hive_versions,omitempty"`
	Tier                         int                       `json:"tier,omitempty"`
	ScoreInterval                []float64                 `json:"score_interval,omitempty"`
	// Quality and timing columns, the same values as the effective-models
	// row (#22347).
	effectiveModelQualityColumns
	// Per-role token totals and tokens per merged PR (#22335), the same
	// values as the effective-models row.
	TokenUsage        *RunTokenUsage `json:"token_usage,omitempty"`
	TokensPerMergedPR *float64       `json:"tokens_per_merged_pr,omitempty"`
	// Detailed per-role token and cost columns, the same values as the
	// effective-models row (#22331 family: #22334, #22353).
	effectiveModelUsageColumns
}

type governorPRMostReworkedItem struct {
	Repo                string   `json:"repo"`
	Number              int      `json:"number"`
	Title               string   `json:"title,omitempty"`
	Model               string   `json:"model"`
	Backend             string   `json:"backend"`
	URL                 string   `json:"url,omitempty"`
	ReviewRounds        int      `json:"review_rounds"`
	FixAttempts         int      `json:"fix_attempts"`
	FollowUpCommits     int      `json:"follow_up_commits"`
	FixerModels         []string `json:"fixer_models,omitempty"`
	FixCommitAuthors    []string `json:"fix_commit_authors,omitempty"`
	HumanChangeRequests int      `json:"human_change_requests,omitempty"`
}

type governorPRModelAgentBucket struct {
	Agent          string `json:"agent"`
	Backend        string `json:"backend"`
	PRs            int    `json:"prs"`
	Merged         int    `json:"merged"`
	ClosedUnmerged int    `json:"closed_unmerged"`
	Open           int    `json:"open"`
}

func (s *Server) handleGovernorPRModels(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	// The verdict summary (#22628): only the window and whose work is counted
	// decide it, so the dashboard, Operations and MCP read the same verdicts.
	if prModelsSummaryRequested(r.URL.Query()) {
		_ = json.NewEncoder(w).Encode(s.prModelsVerdictSummary(r.URL.Query()))
		return
	}
	resp, attributed, runs := s.buildGovernorPRModels(r.URL.Query())
	if model, ok := governorPRModelsQueryModel(r); ok {
		withPRs := withGovernorPRModelPRs(resp, attributed, model, time.Now())
		if withPRs.PRs != nil {
			applyGovernorPRModelPRConfigurations(*withPRs.PRs, attributed, runs)
		}
		_ = json.NewEncoder(w).Encode(withPRs)
		return
	}
	_ = json.NewEncoder(w).Encode(resp)
}

// buildGovernorPRModels computes the PRs-by-model response for query q, with
// the attributed PRs and scored runs behind it.
func (s *Server) buildGovernorPRModels(q url.Values) (governorPRModelsResponse, []ghpkg.PullRequest, []TaskRunRecord) {
	window := normalizeGovernorPRModelsWindow(q.Get("window"))
	attribution := normalizeEffectiveModelsFailureAttribution(q.Get("failures"))
	sample := s.effectiveModelsSample().withQuery(q)
	opts := s.effectiveModelsOptions(q)
	actionable := s.lastActionableForPRModels()
	// Live attributed PRs plus the persisted history's closed ones, so the
	// 30d/All windows keep PRs the bounded live scan no longer lists.
	attributed, history := s.prModelsAttributedPRs(actionable)
	windowDur := governorPRModelsWindowDuration(window)
	// Rework (fix-pr) records join the scored runs (#24302); coverage
	// describes the primary run history only.
	runs, rotated, _ := readEffectiveModelRunsWithRework(s.effectiveModelTaskRunLogPath(), windowDur)
	excuseReworkWithNothingToFix(runs)
	now := time.Now()
	opts.Now = now
	cov := effectiveModelsCoverage(windowDur, ghpkg.AttributedClosedPRLookback(), primaryTaskRuns(runs), rotated, now)
	applyAttributedPRHistoryCoverage(&cov, history, attributed, windowDur, now)
	// #22324: the same PR-history window clamp as
	// /api/contribute/effective-models, so both endpoints score the same
	// runs and never rank a row on runs older than its PR history.
	runs = clampRunsToPRHistory(runs, &cov, now)
	attributed, runs = s.modelStatsEfforts(attributed, runs)
	artifact, pauses := s.loadEffectiveModelsEnrichmentInputs()
	attributed = enrichEffectiveModelPRs(attributed, runs, artifact, pauses, now)
	// A superseded PR and its replacement count as one PR (#24969).
	attributed, moved := foldGovernorPRModelSupersededChains(attributed, actionable.PRs.Items)
	source := s.modelStatsSourceFor(q, runs)
	moved, _ = source.apply(moved, nil, window, now)
	source.Agents = nil
	attributed, runs = source.apply(attributed, runs, window, now)
	qf := parseEffectiveModelsQueryFilter(q)
	attributed, runs = filterEffectiveModelPRsAndRuns(attributed, runs, qf)
	moved, _ = filterEffectiveModelPRsAndRuns(moved, nil, qf)
	resp := aggregateGovernorPRModels(attributed, window, now)
	resp.effectiveModelsQueryFilter = qf
	resp.modelStatsSource = source
	resp.Coverage = cov
	applyGovernorPRModelCloseReasons(&resp, attributed, governorPRModelsSupersededKeys(attributed, actionable.PRs.Items), now)
	applyGovernorPRModelMovedPRs(&resp, moved, now)
	resp.FixerQueue = s.governorFixerQueue()
	resp.FailureAttribution = attribution
	effective, sample := rankEffectiveModels(resp, attributed, runs, source.Filter, sample, attribution, opts)
	order := normalizeEffectiveModelsSort(q.Get("sort"))
	applyEffectiveModelsEvidence(&effective, collectEffectiveModelEvidence(attributed, runs, window, source.Filter, now), order)
	resp.Segments = buildEffectiveModelsSegments(attributed, runs, window, source.Filter, now)
	resp.Sort, resp.ConcentrationThreshold = effective.Sort, effective.ConcentrationThreshold
	applyGovernorPRModelEffectiveness(&resp, effective, sample.MinMergedPRs)
	resp.effectiveModelsSampleReport = effective.effectiveModelsSampleReport
	effortSource := normalizeEffortSourceFilter(q.Get("effort_source"))
	resp.EffortSource = effortSource
	applyGovernorPRModelEffortEffectiveness(&resp, runs, sample, attribution, effortSource)
	applyGovernorPRModelConfigurations(&resp, attributed, runs, sample, now, attribution)
	// The per-executor configuration comparison (#22356): the same rows
	// /api/contribute/effective-models serves as executor_comparison, and
	// the split view when ?group_by=model_effort_config (#22318).
	resp.RankBy, resp.HalfLife, resp.GroupBy = opts.RankBy, effectiveModelsHalfLifeString(opts.HalfLife), opts.GroupBy
	resp.ConfigComparison = effectiveModelsConfigCompare(aggregateEffectiveConfigurations(attributed, runs, window, source.Filter, sample, now, attribution), sample)
	if opts.GroupBy == effectiveModelsGroupModelEffortConfig {
		ranked, insufficient := effectiveModelsSplitRows(attributed, runs, window, source.Filter, sample, now, attribution, opts)
		resp.SplitRows = &governorPRModelSplitRows{Ranked: ranked, Insufficient: insufficient}
	}
	launchCost, launchCostReady := s.launchCostSnapshotForPRModels()
	applyGovernorPRModelHiveCost(&resp, attributed, launchCost, launchCostReady, now)
	return resp, attributed, runs
}

func (s *Server) lastActionableForPRModels() *ghpkg.ActionableResult {
	if s == nil || s.deps == nil || s.deps.Scheduler == nil {
		return &ghpkg.ActionableResult{}
	}
	if a := s.deps.Scheduler.GetLastActionable(); a != nil {
		return a
	}
	return &ghpkg.ActionableResult{}
}

func normalizeGovernorPRModelsWindow(window string) string {
	switch strings.ToLower(strings.TrimSpace(window)) {
	case governorPRModelsWindow30d:
		return governorPRModelsWindow30d
	case governorPRModelsWindowAll:
		return governorPRModelsWindowAll
	default:
		return governorPRModelsWindow7d
	}
}

func aggregateGovernorPRModels(prs []ghpkg.PullRequest, window string, now time.Time) governorPRModelsResponse {
	window = normalizeGovernorPRModelsWindow(window)
	cutoff := governorPRModelsCutoff(window, now)
	// Which merged PRs were reverted, and when (#22348): computed once from
	// the same list so every bucket (and both endpoints) counts identically.
	reverted := revertedPRKeys(prs, effectiveModelsRevertWindow)

	type bucketState struct {
		governorPRModelBucket
		agents   map[string]*governorPRModelAgentBucket
		sources  map[string]*governorPRModelSource
		backends map[string]bool
		rework   reworkAccumulator
		quality  prQualityAccumulator
		// Per-source and per-effort slice accumulators (#18715).
		sourceStats map[string]*governorPRModelSliceState
		efforts     map[string]*governorPRModelSliceState
		// Per-repo and per-week slices (#18716); repoNames keeps the first
		// spelling seen for each case-folded repo key.
		repos     map[string]*governorPRModelSliceState
		repoNames map[string]string
		weeks     map[string]*governorPRModelSliceState
	}
	withWeeks := window != governorPRModelsWindow7d
	buckets := map[string]*bucketState{}
	resp := governorPRModelsResponse{Window: window, MinMergedPRs: effectiveModelsMinMergedPRs()}
	for _, pr := range prs {
		if !pr.HiveAttributed && !pr.OutsideQueue {
			continue
		}
		if !cutoff.IsZero() && pr.CreatedAt.Before(cutoff) {
			continue
		}
		rawModel := ghpkg.NormalizeAttributionModel(pr.HiveModel)
		model := modelfamily.Canonical(pr.HiveModel)
		// An outside-the-queue PR has no run and never names a concrete model:
		// keep it in an unattributed bucket (unresolved router alias or
		// unknown), never in a concrete model's row (#24055).
		if pr.OutsideQueue && !pr.HiveAttributed && !unattributedStatsModel(model) {
			model = modelfamily.Unknown
			rawModel = modelfamily.Unknown
		}
		backend := ghpkg.NormalizeAttributionValue(pr.HiveBackend)
		agent := ghpkg.NormalizeAttributionValue(pr.HiveAgent)
		if agent == "unknown" {
			agent = ""
		}
		b := buckets[model]
		if b == nil {
			b = &bucketState{
				governorPRModelBucket: governorPRModelBucket{Model: model},
				agents:                map[string]*governorPRModelAgentBucket{},
				sources:               map[string]*governorPRModelSource{},
				backends:              map[string]bool{},
				sourceStats:           map[string]*governorPRModelSliceState{},
				efforts:               map[string]*governorPRModelSliceState{},
				repos:                 map[string]*governorPRModelSliceState{},
				repoNames:             map[string]string{},
				weeks:                 map[string]*governorPRModelSliceState{},
			}
			buckets[model] = b
		}
		b.backends[backend] = true
		outcome := governorPRModelOutcome(pr)
		addOutcome(&b.PRs, &b.Merged, &b.ClosedUnmerged, &b.Open, outcome)
		if pr.OutsideQueue && !pr.HiveAttributed {
			b.OutsideQueuePRs++
		}
		srcKey := rawModel + "\x00" + backend
		src := b.sources[srcKey]
		if src == nil {
			src = &governorPRModelSource{Model: rawModel, Backend: backend}
			b.sources[srcKey] = src
		}
		src.PRs++
		if outcome == "merged" {
			src.Merged++
		}
		if outcome == "merged" {
			b.rework.add(pr.Rework)
		}
		b.quality.add(outcome, pr.Rework)
		if outcome == "merged" {
			b.quality.addRevert(pr, reverted[effectivePRKey(effectivePRRepo(pr), pr.Number)], now)
		}
		governorPRModelSlice(b.sourceStats, srcKey).add(outcome, pr.Rework)
		governorPRModelSlice(b.efforts, governorPRModelEffortKey(pr.HiveEffort)).add(outcome, pr.Rework)
		repoName := strings.TrimSpace(effectivePRRepo(pr))
		repoKey := strings.ToLower(repoName)
		if _, ok := b.repoNames[repoKey]; !ok {
			b.repoNames[repoKey] = repoName
		}
		governorPRModelSlice(b.repos, repoKey).add(outcome, pr.Rework)
		if withWeeks && !pr.CreatedAt.IsZero() {
			governorPRModelSlice(b.weeks, governorPRModelWeekStart(pr.CreatedAt)).add(outcome, pr.Rework)
		}
		if score := pr.Rework.ReviewRounds + pr.Rework.FixAttempts; score > 0 {
			resp.MostReworked = append(resp.MostReworked, governorPRMostReworkedItem{
				Repo:                pr.Repo,
				Number:              pr.Number,
				Title:               pr.Title,
				Model:               model,
				Backend:             backend,
				URL:                 pr.URL,
				ReviewRounds:        pr.Rework.ReviewRounds,
				FixAttempts:         pr.Rework.FixAttempts,
				FollowUpCommits:     pr.Rework.FollowUpCommits,
				FixerModels:         append([]string(nil), pr.Rework.FixerModels...),
				FixCommitAuthors:    append([]string(nil), pr.Rework.FixCommitAuthors...),
				HumanChangeRequests: pr.Rework.HumanChangeRequests,
			})
		}
		agentKey := agent + "\x00" + backend
		ab := b.agents[agentKey]
		if ab == nil {
			ab = &governorPRModelAgentBucket{Agent: agent, Backend: backend}
			b.agents[agentKey] = ab
		}
		addOutcome(&ab.PRs, &ab.Merged, &ab.ClosedUnmerged, &ab.Open, outcome)
		resp.Total++
		if !pr.CreatedAt.IsZero() {
			if ts := pr.CreatedAt.UTC().Format(time.RFC3339); resp.EarliestPRCreatedAt == "" || ts < resp.EarliestPRCreatedAt {
				resp.EarliestPRCreatedAt = ts
			}
		}
		if model == modelfamily.Unknown {
			resp.Unknown++
		}
	}

	resp.Buckets = make([]governorPRModelBucket, 0, len(buckets))
	for _, b := range buckets {
		if b.PRs > 0 {
			b.OutsideQueueShare = float64(b.OutsideQueuePRs) / float64(b.PRs)
		}
		b.Rework = b.rework.finish()
		b.Quality = b.quality.finish()
		b.Repos = governorPRModelRepoSlices(b.repos, b.repoNames)
		if withWeeks && len(b.weeks) > 0 {
			b.Weeks = governorPRModelWeekSlices(b.weeks)
		}
		b.Backends, b.Backend = joinedBackends(b.backends)
		for key, src := range b.sources {
			if st := b.sourceStats[key]; st != nil {
				src.governorPRModelSliceStats = st.finish()
			}
			b.Sources = append(b.Sources, *src)
		}
		b.Efforts = finishGovernorPRModelEfforts(b.efforts)
		sort.Slice(b.Sources, func(i, j int) bool {
			if b.Sources[i].PRs != b.Sources[j].PRs {
				return b.Sources[i].PRs > b.Sources[j].PRs
			}
			if b.Sources[i].Model != b.Sources[j].Model {
				return b.Sources[i].Model < b.Sources[j].Model
			}
			return b.Sources[i].Backend < b.Sources[j].Backend
		})
		for _, ab := range b.agents {
			b.Agents = append(b.Agents, *ab)
		}
		sort.Slice(b.Agents, func(i, j int) bool {
			if b.Agents[i].PRs != b.Agents[j].PRs {
				return b.Agents[i].PRs > b.Agents[j].PRs
			}
			return b.Agents[i].Agent < b.Agents[j].Agent
		})
		resp.Buckets = append(resp.Buckets, b.governorPRModelBucket)
	}
	sort.Slice(resp.Buckets, func(i, j int) bool {
		if resp.Buckets[i].PRs != resp.Buckets[j].PRs {
			return resp.Buckets[i].PRs > resp.Buckets[j].PRs
		}
		if resp.Buckets[i].Model != resp.Buckets[j].Model {
			return resp.Buckets[i].Model < resp.Buckets[j].Model
		}
		return resp.Buckets[i].Backend < resp.Buckets[j].Backend
	})
	sort.Slice(resp.MostReworked, func(i, j int) bool {
		a := resp.MostReworked[i].ReviewRounds + resp.MostReworked[i].FixAttempts
		b := resp.MostReworked[j].ReviewRounds + resp.MostReworked[j].FixAttempts
		if a != b {
			return a > b
		}
		if resp.MostReworked[i].FollowUpCommits != resp.MostReworked[j].FollowUpCommits {
			return resp.MostReworked[i].FollowUpCommits > resp.MostReworked[j].FollowUpCommits
		}
		return resp.MostReworked[i].Repo < resp.MostReworked[j].Repo
	})
	if len(resp.MostReworked) > 10 {
		resp.MostReworked = resp.MostReworked[:10]
	}
	return resp
}

// governorPRModelSlice returns the accumulator for key, creating it.
func governorPRModelSlice(m map[string]*governorPRModelSliceState, key string) *governorPRModelSliceState {
	st := m[key]
	if st == nil {
		st = &governorPRModelSliceState{}
		m[key] = st
	}
	return st
}

// governorPRModelEffortKey normalises a PR's effort= value; absent is "unknown".
func governorPRModelEffortKey(effort string) string {
	return ghpkg.NormalizeAttributionValue(effort)
}

// finishGovernorPRModelEfforts renders the per-effort slices sorted by PRs
// descending, then effort name.
func finishGovernorPRModelEfforts(m map[string]*governorPRModelSliceState) []governorPRModelEffort {
	out := make([]governorPRModelEffort, 0, len(m))
	for effort, st := range m {
		out = append(out, governorPRModelEffort{Effort: effort, PRs: st.prs, Merged: st.merged, governorPRModelSliceStats: st.finish(), Rework: st.rework.finish()})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PRs != out[j].PRs {
			return out[i].PRs > out[j].PRs
		}
		return out[i].Effort < out[j].Effort
	})
	return out
}

// joinedBackends returns the sorted distinct backends and their comma-joined
// display form ("codex, pi").
func joinedBackends(set map[string]bool) ([]string, string) {
	out := make([]string, 0, len(set))
	for b := range set {
		out = append(out, b)
	}
	sort.Strings(out)
	return out, strings.Join(out, ", ")
}

func applyGovernorPRModelEffectiveness(resp *governorPRModelsResponse, effective contributeEffectiveModelsResponse, minMergedPRs int) {
	if resp == nil {
		return
	}
	resp.MinMergedPRs = minMergedPRs
	rows := map[string]contributeEffectiveModelRow{}
	for _, row := range effective.Ranked {
		rows[row.Model] = row
	}
	for _, row := range effective.Insufficient {
		rows[row.Model] = row
	}
	for i := range resp.Buckets {
		row, ok := rows[resp.Buckets[i].Model]
		if !ok {
			continue
		}
		resp.Buckets[i].Effectiveness = governorPRModelEffectivenessFor(row)
	}
}

// governorPRModelEffectivenessFor renders one ranked or unranked row.
func governorPRModelEffectivenessFor(row contributeEffectiveModelRow) governorPRModelEffectiveness {
	// The run-rate intervals follow the row's failure attribution (#22323):
	// in model mode the denominators leave the unspecified failures out, the
	// same way setRateIntervals computes them, so the interval brackets the
	// rate the row displays.
	runs, failed := row.RunCount, row.FailedRuns
	if normalizeEffectiveModelsFailureAttribution(row.failureAttribution) == effectiveModelsFailureAttributionModel {
		runs -= row.UnspecifiedFailedRuns
		failed = row.TaskFailedRuns
	}
	return governorPRModelEffectiveness{
		Rank:               row.EffectivenessRank,
		Eligible:           row.EffectivenessRank > 0,
		Unattributed:       row.Unattributed,
		Score:              row.Score,
		MergedPRs:          row.MergedPRs,
		OutsideQueuePRs:    row.OutsideQueuePRs,
		OutsideQueueShare:  row.OutsideQueueShare,
		FirstPassMerged:    row.FirstPassMerged,
		FirstPassMergeRate: row.FirstPassMergeRate,
		RunCount:           row.RunCount,
		VerifiedPRRunRate:  row.VerifiedPRRunRate,
		FailureRate:        row.FailureRate,
		NothingToShipRate:  row.NothingToShipRate,

		VerifiedPRRuns:           row.VerifiedPRRuns,
		NothingToShipRuns:        row.NothingToShipRuns,
		effectiveRunOutcomeSplit: row.effectiveRunOutcomeSplit,

		TaskFailedRuns:        row.TaskFailedRuns,
		UnspecifiedFailedRuns: row.UnspecifiedFailedRuns,
		EnvironmentFailedRuns: row.EnvironmentFailedRuns,
		SetupFailedRuns:       row.SetupFailedRuns,
		SetupReliability:      row.SetupReliability,

		FirstPassMergeRateCI: wilsonCI(row.FirstPassMerged, row.MergedPRs),
		VerifiedPRRunRateCI:  wilsonCI(row.VerifiedPRRuns, runs),
		FailureRateCI:        wilsonCI(failed, runs),
		NothingToShipRateCI:  wilsonCI(row.NothingToShipRuns, runs),

		FirstPassMergeRateN:          row.MergedPRs,
		VerifiedPRRunRateN:           runs,
		FailureRateN:                 runs,
		NothingToShipRateN:           runs,
		DistinctContributors:         row.DistinctContributors,
		DistinctRepos:                row.DistinctRepos,
		DistinctConfigurations:       row.DistinctConfigurations,
		TopContributorShare:          row.TopContributorShare,
		TopConfigurationShare:        row.TopConfigurationShare,
		Concentrated:                 row.Concentrated,
		DifficultyMix:                row.DifficultyMix,
		FirstPassByDifficulty:        row.FirstPassByDifficulty,
		FirstPassByIssueQuality:      row.FirstPassByIssueQuality,
		AdjustedScore:                row.AdjustedScore,
		DifficultyFactor:             row.DifficultyFactor,
		AdjustedFallback:             row.AdjustedFallback,
		IssueQualityMix:              row.IssueQualityMix,
		IssueQualityAdjustedScore:    row.IssueQualityAdjustedScore,
		IssueQualityFactor:           row.IssueQualityFactor,
		IssueQualityAdjustedFallback: row.IssueQualityAdjustedFallback,
		HarnessVersions:              row.HarnessVersions,
		ReviewerModels:               row.ReviewerModels,
		HiveVersions:                 row.HiveVersions,
		Tier:                         row.Tier,
		ScoreInterval:                row.ScoreInterval,
		effectiveModelQualityColumns: row.effectiveModelQualityColumns,
		TokenUsage:                   row.TokenUsage,
		TokensPerMergedPR:            row.TokensPerMergedPR,
		effectiveModelUsageColumns:   row.effectiveModelUsageColumns,
	}
}

type reworkAccumulator struct {
	sample               int
	firstPass            int
	reviewRounds         int
	worstReviewRounds    int
	fixAttempts          int
	worstFixAttempts     int
	followUpCommits      int
	humanChanges         int
	timeToMergeMinutes   []int
	reviewerPauseDelayed int
}

func (a *reworkAccumulator) add(r ghpkg.PRReworkStats) {
	a.sample++
	if reworkEffectiveFirstPass(r) {
		a.firstPass++
	}
	a.reviewRounds += r.ReviewRounds
	if r.ReviewRounds > a.worstReviewRounds {
		a.worstReviewRounds = r.ReviewRounds
	}
	a.fixAttempts += r.FixAttempts
	if r.FixAttempts > a.worstFixAttempts {
		a.worstFixAttempts = r.FixAttempts
	}
	a.followUpCommits += r.FollowUpCommits
	a.humanChanges += r.HumanChangeRequests
	if r.ReviewerPauseDelayed {
		a.reviewerPauseDelayed++
	} else if r.TimeToMergeMinutes > 0 {
		a.timeToMergeMinutes = append(a.timeToMergeMinutes, r.TimeToMergeMinutes)
	}
}

func (a reworkAccumulator) finish() governorPRModelRework {
	out := governorPRModelRework{
		FirstPassMergeRateCI:    wilsonCI(a.firstPass, a.sample),
		SamplePRs:               a.sample,
		FirstPassMerged:         a.firstPass,
		WorstReviewRounds:       a.worstReviewRounds,
		WorstFixAttempts:        a.worstFixAttempts,
		HumanChangeRequests:     a.humanChanges,
		MedianTimeToMergeMin:    medianInt(a.timeToMergeMinutes),
		TimeToMergeSamples:      len(a.timeToMergeMinutes),
		ReviewerPauseDelayedPRs: a.reviewerPauseDelayed,
	}
	if a.sample > 0 {
		out.FirstPassMergeRate = float64(a.firstPass) / float64(a.sample)
		out.AvgReviewRounds = float64(a.reviewRounds) / float64(a.sample)
		out.AvgFixAttempts = float64(a.fixAttempts) / float64(a.sample)
		out.AvgFollowUpCommits = float64(a.followUpCommits) / float64(a.sample)
	}
	return out
}

func medianInt(values []int) int {
	if len(values) == 0 {
		return 0
	}
	cp := append([]int(nil), values...)
	sort.Ints(cp)
	mid := len(cp) / 2
	if len(cp)%2 == 1 {
		return cp[mid]
	}
	return (cp[mid-1] + cp[mid]) / 2
}

func governorPRModelOutcome(pr ghpkg.PullRequest) string {
	if !pr.MergedAt.IsZero() {
		return "merged"
	}
	if strings.EqualFold(pr.State, "closed") || !pr.ClosedAt.IsZero() {
		return "closed_unmerged"
	}
	return "open"
}

func addOutcome(total, merged, closedUnmerged, open *int, outcome string) {
	(*total)++
	switch outcome {
	case "merged":
		(*merged)++
	case "closed_unmerged":
		(*closedUnmerged)++
	default:
		(*open)++
	}
}

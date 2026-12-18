package dashboard

import (
	"sort"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

// runStatsModelRollup labels the model-keyed rows that run stats, Most
// effective models and PRs by model have always served (#21933). Those rows
// mix every run configuration of a model (solo, prewalk, advisor, both), so
// they are a compatibility rollup, not an unassisted-model comparison; the
// configurations rows are the per-configuration split.
const runStatsModelRollup = "model_only"

// ConfigLabel renders the configuration alone, without one run's observed
// role usage: the label of a row that aggregates many runs, e.g.
//
//	omp | executor: ollama/qwen (high) | prewalk: openai-codex/luna (max) | advisor: off
func (rc RunConfig) ConfigLabel() string {
	rc.Usage = RunConfigUsage{}
	return rc.Label()
}

// taskRunConfigKey groups runs by the read-time identity of their run
// configuration (groupedRunConfig): solo, prewalk, advisor and prewalk+advisor
// runs of one executor are four keys, spelling variants of one model share a
// key, and a record written before RunConfig existed keys under its
// legacy/unknown view, never under solo. The row is named by its executor.
func taskRunConfigKey(rec TaskRunRecord) (key, name string) {
	rc := groupedRunConfig(rec.EffectiveRunConfig())
	name = strings.TrimSpace(rc.ExecutorModel)
	if name == "" {
		name = strings.TrimSpace(rec.Model)
	}
	return rc.ID, name
}

// WallConfigStats is one run configuration's run stats: the same counts and
// rates as a model row (formulas unchanged), plus the configuration it
// covers. RoleUsage counts, per role, how many of the row's runs observed it
// used, configured but not observed, off or unknown.
type WallConfigStats struct {
	WallModelStats
	ConfigID      string                    `json:"config_id"`
	Configuration string                    `json:"configuration"`
	Mode          string                    `json:"mode"`
	Legacy        bool                      `json:"legacy,omitempty"`
	RunConfig     RunConfig                 `json:"run_config"`
	RoleUsage     map[string]map[string]int `json:"role_usage"`
}

// aggregateWallConfigStats splits recs by run configuration. It skips exactly
// the records the model rollup skips (no model, or a blocked run), so the
// rows' runs sum to the model rows' runs: each run is counted once. Sorted by
// configuration label.
func aggregateWallConfigStats(recs []TaskRunRecord) []WallConfigStats {
	stats := aggregateWallStatsBy(recs, taskRunConfigKey)
	configs := map[string]RunConfig{}
	usage := map[string]map[string]map[string]int{}
	for _, rec := range recs {
		if strings.TrimSpace(rec.Model) == "" {
			continue
		}
		rc := groupedRunConfig(rec.EffectiveRunConfig())
		if _, ok := configs[rc.ID]; !ok {
			configs[rc.ID] = rc
			usage[rc.ID] = map[string]map[string]int{"executor": {}, "planner": {}, "advisor": {}}
		}
		u := usage[rc.ID]
		u["executor"][runUsageOrUnknown(rc.Usage.Executor)]++
		u["planner"][runUsageOrUnknown(rc.Usage.Planner)]++
		u["advisor"][runUsageOrUnknown(rc.Usage.Advisor)]++
	}
	out := make([]WallConfigStats, 0, len(stats))
	for id, st := range stats {
		rc := configs[id]
		rc.Usage = RunConfigUsage{}
		rc.Summary = rc.ConfigLabel()
		out = append(out, WallConfigStats{
			WallModelStats: st,
			ConfigID:       id,
			Configuration:  rc.Summary,
			Mode:           rc.Mode,
			Legacy:         rc.Legacy,
			RunConfig:      rc,
			RoleUsage:      usage[id],
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Configuration != out[j].Configuration {
			return out[i].Configuration < out[j].Configuration
		}
		return out[i].ConfigID < out[j].ConfigID
	})
	return out
}

func runUsageOrUnknown(u string) string {
	if u == "" {
		return runRoleUnknown
	}
	return u
}

// trailerRunConfig is the configuration a PR's attribution trailer evidences
// when no recorded run produced it (a hive-agent PR, or a run outside the
// retained log). The trailer names an advisor or prewalk pair only when one
// was enabled and never writes an explicit off, so an absent role is unknown:
// the view is legacy, like a run record written before RunConfig existed,
// and a PR whose trailer matches such a record shares its identity.
func trailerRunConfig(pr ghpkg.PullRequest) RunConfig {
	rc := legacyRunConfig(TaskRunRecord{
		Backend:       ghpkg.NormalizeAttributionValue(pr.HiveBackend),
		Model:         strings.TrimSpace(pr.HiveModel),
		Effort:        strings.TrimSpace(pr.HiveEffort),
		AdvisorModel:  strings.TrimSpace(pr.HiveAdvisor),
		AdvisorEffort: strings.TrimSpace(pr.HiveAdvisorEffort),
	})
	// The agy Orchestrator pair (hivecommons/hive#23577): part of the
	// grouping identity and label, so Neon+Hydrogen never merges with
	// Opus+Sonnet in model stats. A recorded "unknown" stays told apart
	// from a trailer that predates the keys (empty here).
	rc.OrchestratorPlanner = strings.TrimSpace(pr.HiveOrchestratorPlanner)
	rc.OrchestratorPlannerEffort = strings.TrimSpace(pr.HiveOrchestratorPlannerEffort)
	rc.OrchestratorExecutor = strings.TrimSpace(pr.HiveOrchestratorExecutor)
	rc.OrchestratorExecutorEffort = strings.TrimSpace(pr.HiveOrchestratorExecutorEffort)
	if rc.OrchestratorPlanner != "" || rc.OrchestratorExecutor != "" ||
		rc.OrchestratorPlannerEffort != "" || rc.OrchestratorExecutorEffort != "" {
		rc.ID = runConfigID(rc)
	}
	if planner := strings.TrimSpace(pr.HivePrewalkPlanner); planner != "" {
		rc.Prewalk = RunConfigRole{State: roleStateEnabled, Model: planner, Effort: strings.TrimSpace(pr.HivePrewalkPlannerEffort)}
		if exec := strings.TrimSpace(pr.HivePrewalkExecutor); exec != "" {
			rc.ExecutorModel, rc.ExecutorEffort = exec, strings.TrimSpace(pr.HivePrewalkExecutorEffort)
		}
		rc = rc.finalize()
	}
	return rc
}

// runConfigsByPR maps each verified run's PR (effectivePRKey) to the run
// configuration that produced it; the newest run wins. A PR keyed here is
// counted under the same identity as its run, so PR and run statistics join
// on one configuration rather than a model-wide denominator.
func runConfigsByPR(runs []TaskRunRecord) map[string]RunConfig {
	out := map[string]RunConfig{}
	seen := map[string]string{}
	for _, rec := range runs {
		if !rec.PRVerified {
			continue
		}
		repo, number := parsePRURL(rec.PRURL)
		if repo == "" || number == 0 {
			continue
		}
		key := effectivePRKey(repo, number)
		if ts, ok := seen[key]; ok && ts > rec.TS {
			continue
		}
		seen[key] = rec.TS
		out[key] = rec.EffectiveRunConfig()
	}
	return out
}

// prRunConfigRaw is the configuration a PR is counted under before read-time
// grouping: its producing run's when one is recorded, else what its trailer
// evidences.
func prRunConfigRaw(pr ghpkg.PullRequest, byPR map[string]RunConfig) RunConfig {
	if rc, ok := byPR[effectivePRKey(effectivePRRepo(pr), pr.Number)]; ok {
		return rc
	}
	return trailerRunConfig(pr)
}

// prRunConfig is the read-time grouped configuration a PR is counted under:
// prRunConfigRaw projected onto its row (groupedRunConfig), so spelling
// variants and legacy role-less views join the rows they belong to.
func prRunConfig(pr ghpkg.PullRequest, byPR map[string]RunConfig) RunConfig {
	return groupedRunConfig(prRunConfigRaw(pr, byPR))
}

// aggregateEffectiveRunStatsByConfig groups the run log by the read-time
// identity of its run configuration, with the same counting rules as the
// model rollup.
func aggregateEffectiveRunStatsByConfig(runs []TaskRunRecord, filter string) map[string]*effectiveRunStats {
	return aggregateEffectiveRunStatsKeyed(runs, filter, func(rec TaskRunRecord, _ string) string {
		return groupedRunConfig(rec.EffectiveRunConfig()).ID
	})
}

// runConfigRuntime says where the configuration's inference ran, over every
// configured role: "mixed" when a local executor is paired with a hosted
// planner or advisor, so an assisted local row never reads as wholly local.
func runConfigRuntime(rc RunConfig) string {
	seen := map[string]bool{}
	add := func(model string) {
		if strings.TrimSpace(model) == "" {
			return
		}
		rt := effectiveModelRuntime(model, rc.Backend)
		if rt == "unknown" {
			if i := strings.Index(model, "/"); i > 0 && effectiveModelHostedProviders[strings.ToLower(model[:i])] {
				rt = "hosted"
			}
		}
		seen[rt] = true
	}
	add(rc.ExecutorModel)
	add(rc.OrchestratorPlanner)
	add(rc.OrchestratorExecutor)
	if rc.Prewalk.State == roleStateEnabled {
		add(rc.Prewalk.Model)
	}
	if rc.Advisor.State == roleStateEnabled {
		add(rc.Advisor.Model)
	}
	switch {
	case seen["hosted"] && seen["local"]:
		return "mixed"
	case seen["hosted"]:
		return "hosted"
	case seen["local"]:
		return "local"
	}
	return "unknown"
}

// contributeEffectiveConfigRow is one run configuration in Most effective
// models: the model row's fields (Model is the canonical executor) and
// score, plus the configuration it covers.
type contributeEffectiveConfigRow struct {
	contributeEffectiveModelRow
	ConfigID       string        `json:"config_id"`
	Configuration  string        `json:"configuration"`
	Mode           string        `json:"mode"`
	Legacy         bool          `json:"legacy,omitempty"`
	ExecutorModel  string        `json:"executor_model,omitempty"`
	ExecutorEffort string        `json:"executor_effort,omitempty"`
	Prewalk        RunConfigRole `json:"prewalk"`
	Advisor        RunConfigRole `json:"advisor"`
}

// contributeEffectiveConfigurations is the per-configuration ranking, under
// the same sample rule and score as the model rows.
type contributeEffectiveConfigurations struct {
	Ranked       []contributeEffectiveConfigRow `json:"ranked"`
	Insufficient []contributeEffectiveConfigRow `json:"insufficient"`
}

// effectiveConfigRow fills a row's configuration fields from rc.
func effectiveConfigRow(rc RunConfig) contributeEffectiveConfigRow {
	return contributeEffectiveConfigRow{
		contributeEffectiveModelRow: contributeEffectiveModelRow{
			Model:   modelfamily.Canonical(rc.ExecutorModel),
			Heading: rc.Heading(),
			CLI:     strings.TrimSpace(rc.Backend),
			Effort:  governorPRModelEffortKey(rc.ExecutorEffort),
		},
		ConfigID:       rc.ID,
		Configuration:  rc.ConfigLabel(),
		Mode:           rc.Mode,
		Legacy:         rc.Legacy,
		ExecutorModel:  rc.ExecutorModel,
		ExecutorEffort: rc.ExecutorEffort,
		Prewalk:        rc.Prewalk,
		Advisor:        rc.Advisor,
	}
}

// aggregateEffectiveConfigurations ranks run configurations the way
// aggregateEffectiveModelsFromPRAggregationSample ranks models: every PR in
// the window counted once under prRunConfig, every run once under its
// configuration, and the existing score and sample rule applied per row.
// The failure attribution mode (#22323) is the same as the model rows', so
// model and configuration rows reconcile in both modes.
func aggregateEffectiveConfigurations(prs []ghpkg.PullRequest, runs []TaskRunRecord, window, filter string, sample effectiveModelsSample, now time.Time, attribution string) contributeEffectiveConfigurations {
	sample = sample.normalized()
	cutoff := governorPRModelsCutoff(window, now)
	byPR := runConfigsByPR(runs)
	type state struct {
		row       contributeEffectiveConfigRow
		rc        RunConfig
		rework    reworkAccumulator
		backends  map[string]bool
		spellings map[string]bool
	}
	rows := map[string]*state{}
	get := func(rc RunConfig) *state {
		st := rows[rc.ID]
		if st == nil {
			st = &state{row: effectiveConfigRow(rc), rc: rc, backends: map[string]bool{}, spellings: map[string]bool{}}
			rows[rc.ID] = st
		}
		return st
	}
	for _, pr := range prs {
		if !pr.HiveAttributed || (!cutoff.IsZero() && pr.CreatedAt.Before(cutoff)) {
			continue
		}
		raw := prRunConfigRaw(pr, byPR)
		st := get(groupedRunConfig(raw))
		addModelSpelling(st.spellings, raw.ExecutorModel)
		st.backends[ghpkg.NormalizeAttributionValue(pr.HiveBackend)] = true
		st.row.PRs++
		if governorPRModelOutcome(pr) == "merged" {
			st.row.MergedPRs++
			st.rework.add(pr.Rework)
		}
	}
	runConfigs := map[string]RunConfig{}
	runSpellings := map[string]map[string]bool{}
	for _, rec := range runs {
		raw := rec.EffectiveRunConfig()
		rc := groupedRunConfig(raw)
		runConfigs[rc.ID] = rc
		if runSpellings[rc.ID] == nil {
			runSpellings[rc.ID] = map[string]bool{}
		}
		addModelSpelling(runSpellings[rc.ID], raw.ExecutorModel)
	}
	for id, rs := range aggregateEffectiveRunStatsByConfig(runs, filter) {
		st := get(runConfigs[id])
		for spelling := range runSpellings[id] {
			st.spellings[spelling] = true
		}
		for b := range rs.backends {
			st.backends[b] = true
		}
		st.row.failureAttribution = normalizeEffectiveModelsFailureAttribution(attribution)
		st.row.setRunStats(rs)
	}
	var out contributeEffectiveConfigurations
	for _, st := range rows {
		rw := st.rework.finish()
		row := st.row
		row.EffortLabel = modelStatsEffortLabel(row.Effort, row.InferredRuns)
		row.Heading = st.rc.headingWithEffort(row.EffortLabel)
		row.FirstPassMerged, row.FirstPassMergeRate = rw.FirstPassMerged, rw.FirstPassMergeRate
		row.AvgReviewRounds, row.AvgFixAttempts = rw.AvgReviewRounds, rw.AvgFixAttempts
		row.Backends, row.Backend = joinedBackends(st.backends)
		row.ModelSpellings = sortedModelSpellings(st.spellings)
		row.Runtime = runConfigRuntime(st.rc)
		row.Unattributed = unattributedStatsModel(row.Model)
		row.failureAttribution = normalizeEffectiveModelsFailureAttribution(attribution)
		row.Score = effectiveModelScore(row.contributeEffectiveModelRow)
		if sample.ranks(row.contributeEffectiveModelRow) {
			out.Ranked = append(out.Ranked, row)
		} else {
			out.Insufficient = append(out.Insufficient, row)
		}
	}
	sortEffectiveConfigRows(out.Ranked, true)
	sortEffectiveConfigRows(out.Insufficient, false)
	for i := range out.Ranked {
		out.Ranked[i].EffectivenessRank = i + 1
	}
	return out
}

func sortEffectiveConfigRows(rows []contributeEffectiveConfigRow, ranked bool) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i].contributeEffectiveModelRow, rows[j].contributeEffectiveModelRow
		if effectiveModelRowLess(a, b, ranked) {
			return true
		}
		if effectiveModelRowLess(b, a, ranked) {
			return false
		}
		return rows[i].Configuration < rows[j].Configuration
	})
}

// governorPRModelConfiguration is one run configuration within a PRs-by-model
// bucket: each of the bucket's PRs is in exactly one, so the PRs sum to the
// bucket's. Effectiveness joins run stats for the same configuration only.
type governorPRModelConfiguration struct {
	// Heading is the bold one-line name of the configuration (canonical
	// executor model, effort label and CLI backend), with the field that
	// tells look-alike rows apart appended when needed
	// (hivecommons/hive#23154, #23109).
	Heading        string   `json:"heading"`
	CLI            string   `json:"cli,omitempty"`
	ModelSpellings []string `json:"model_spellings,omitempty"`
	Effort         string   `json:"effort"`
	EffortLabel    string   `json:"effort_label"`
	InferredRuns   int      `json:"inferred_runs,omitempty"`
	UnknownRuns    int      `json:"unknown_runs,omitempty"`
	ConfigID       string   `json:"config_id"`
	Configuration  string   `json:"configuration"`
	Mode           string   `json:"mode"`
	Legacy         bool     `json:"legacy,omitempty"`
	PRs            int      `json:"prs"`
	Merged         int      `json:"merged"`
	governorPRModelSliceStats
	Rework        governorPRModelRework         `json:"rework"`
	Effectiveness *governorPRModelEffectiveness `json:"effectiveness,omitempty"`
	// headingDetail names the role, prefix, tag or ID that tells this row
	// from another one of the same model, heading and setup.
	headingDetail string
}

// applyGovernorPRModelConfigurations splits every bucket of resp (built by
// aggregateGovernorPRModels from the same prs, window and now) by run
// configuration, and scores each (model, configuration) pair under the same
// rule as the effort split. It also labels the buckets as the model-only
// rollup. The failure attribution mode (#22323) matches the request's.
func applyGovernorPRModelConfigurations(resp *governorPRModelsResponse, prs []ghpkg.PullRequest, runs []TaskRunRecord, sample effectiveModelsSample, now time.Time, attribution string) {
	if resp == nil {
		return
	}
	resp.ModelRollup = runStatsModelRollup
	cutoff := governorPRModelsCutoff(resp.Window, now)
	byPR := runConfigsByPR(runs)
	type slice struct {
		rc        RunConfig
		st        *governorPRModelSliceState
		spellings map[string]bool
	}
	byBucket := map[string]map[string]*slice{}
	for _, pr := range prs {
		if !pr.HiveAttributed || (!cutoff.IsZero() && pr.CreatedAt.Before(cutoff)) {
			continue
		}
		model := modelfamily.Canonical(pr.HiveModel)
		raw := prRunConfigRaw(pr, byPR)
		rc := groupedRunConfig(raw)
		m := byBucket[model]
		if m == nil {
			m = map[string]*slice{}
			byBucket[model] = m
		}
		sl := m[rc.ID]
		if sl == nil {
			sl = &slice{rc: rc, st: &governorPRModelSliceState{}, spellings: map[string]bool{}}
			m[rc.ID] = sl
		}
		// The producing run can name a different executor than the trailer
		// this bucket is keyed by (an older trailer without the prewalk
		// executor key): a spelling that canonicalizes to another model
		// would mislabel this row, as a "claude-sonnet-5.5" row once listed
		// only "gpt-5.6-luna" (#24041).
		if modelfamily.Canonical(raw.ExecutorModel) == model {
			addModelSpelling(sl.spellings, raw.ExecutorModel)
		}
		sl.st.add(governorPRModelOutcome(pr), pr.Rework)
	}
	runStats := aggregateEffectiveRunStatsByConfig(runs, effectiveModelsFilterAll)
	type pair struct {
		bucket, config int
		row            contributeEffectiveModelRow
	}
	var pairs []pair
	for bi := range resp.Buckets {
		b := &resp.Buckets[bi]
		slices := byBucket[b.Model]
		b.Configurations = make([]governorPRModelConfiguration, 0, len(slices))
		for id, sl := range slices {
			spellings := sortedModelSpellings(sl.spellings)
			c := governorPRModelConfiguration{
				CLI:           strings.TrimSpace(sl.rc.Backend),
				ConfigID:      id,
				Configuration: sl.rc.ConfigLabel(), Mode: sl.rc.Mode, Legacy: sl.rc.Legacy,
				ModelSpellings: spellings,
				headingDetail:  configHeadingDetail(sl.rc, spellings, id),
				Effort:         governorPRModelEffortKey(sl.rc.ExecutorEffort),
				PRs:            sl.st.prs, Merged: sl.st.merged, governorPRModelSliceStats: sl.st.finish(), Rework: sl.st.rework.finish(),
			}
			// The effort label is known before disambiguation, so a
			// default-derived row's heading reads "(medium · default)".
			if rs := runStats[id]; rs != nil {
				c.InferredRuns, c.UnknownRuns = rs.InferredRuns, rs.UnknownRuns
			}
			c.EffortLabel = modelStatsEffortLabel(c.Effort, c.InferredRuns)
			c.Heading = sl.rc.headingWithEffort(c.EffortLabel)
			b.Configurations = append(b.Configurations, c)
		}
		sort.Slice(b.Configurations, func(i, j int) bool {
			if b.Configurations[i].PRs != b.Configurations[j].PRs {
				return b.Configurations[i].PRs > b.Configurations[j].PRs
			}
			return b.Configurations[i].Configuration < b.Configurations[j].Configuration
		})
		disambiguateGovernorConfigHeadings(b.Configurations)
		for ci, c := range b.Configurations {
			row := contributeEffectiveModelRow{
				Model: b.Model, Backend: b.Backend, PRs: c.PRs, MergedPRs: c.Merged,
				FirstPassMerged: c.FirstPassMerged, FirstPassMergeRate: c.FirstPassMergeRate,
				AvgReviewRounds: c.AvgReviewRounds, AvgFixAttempts: c.AvgFixAttempts,
				Unattributed: unattributedStatsModel(b.Model),
			}
			row.failureAttribution = normalizeEffectiveModelsFailureAttribution(attribution)
			row.setRunStats(runStats[c.ConfigID])
			row.Score = effectiveModelScore(row)
			pairs = append(pairs, pair{bucket: bi, config: ci, row: row})
		}
	}
	sample = sample.normalized()
	var ranked []int
	for i, p := range pairs {
		if sample.ranks(p.row) {
			ranked = append(ranked, i)
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		return effectiveModelRowLess(pairs[ranked[i]].row, pairs[ranked[j]].row, true)
	})
	for rank, i := range ranked {
		pairs[i].row.EffectivenessRank = rank + 1
	}
	for _, p := range pairs {
		eff := governorPRModelEffectivenessFor(p.row)
		resp.Buckets[p.bucket].Configurations[p.config].Effectiveness = &eff
	}
}

// applyGovernorPRModelPRConfigurations labels each PR of a model drill-down
// with the configuration it is counted under.
func applyGovernorPRModelPRConfigurations(items []governorPRModelPRItem, prs []ghpkg.PullRequest, runs []TaskRunRecord) {
	if len(items) == 0 {
		return
	}
	byPR := runConfigsByPR(runs)
	byKey := map[string]RunConfig{}
	for _, pr := range prs {
		if pr.HiveAttributed {
			byKey[effectivePRKey(pr.Repo, pr.Number)] = prRunConfig(pr, byPR)
		}
	}
	for i := range items {
		rc, ok := byKey[effectivePRKey(items[i].Repo, items[i].Number)]
		if !ok {
			continue
		}
		items[i].ConfigID, items[i].Configuration, items[i].Mode = rc.ID, rc.ConfigLabel(), rc.Mode
	}
}

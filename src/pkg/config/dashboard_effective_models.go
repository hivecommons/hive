package config

// DashboardEffectiveModelsConfig is dashboard.effective_models: the minimum
// sample a model (or a model at one reasoning effort) needs before the
// effectiveness rank on Governor > PRs by model and Operations > Most
// effective models ranks it (hivecommons/hive#21606). A row under either
// minimum is listed under "Not enough data yet" instead.
type DashboardEffectiveModelsConfig struct {
	// MinMergedPRs is the minimum merged PRs. 0 (unset) falls back to
	// HIVE_CONTRIBUTE_EFFECTIVE_MODELS_MIN_PRS, then the default of 5.
	MinMergedPRs int `yaml:"min_merged_prs,omitempty" json:"min_merged_prs,omitempty"`
	// MinRuns is the minimum recorded task runs. 0 (unset) falls back to
	// HIVE_CONTRIBUTE_EFFECTIVE_MODELS_MIN_RUNS, then 0 (no run minimum).
	// Hive-agent PRs never have contributor runs, so a non-zero value leaves
	// their rows unranked.
	MinRuns int `yaml:"min_runs,omitempty" json:"min_runs,omitempty"`
	// HalfLifeDays is the default recency half-life behind the
	// effectiveness score (hivecommons/hive#22346): each merged PR and run
	// contributes 0.5^(age/half_life) to the counts the score reads. 0
	// (unset, the default) keeps weighting off and every score unchanged;
	// ?half_life= overrides it per request.
	HalfLifeDays int `yaml:"half_life_days,omitempty" json:"half_life_days,omitempty"`
	// RouterAliases names the model behind a router alias, as confirmed by an
	// owner: alias -> model. The rankings count every run and PR recorded under
	// the alias for that model, unless the relay recorded the real one.
	RouterAliases map[string]string `yaml:"router_aliases,omitempty" json:"router_aliases,omitempty"`
}

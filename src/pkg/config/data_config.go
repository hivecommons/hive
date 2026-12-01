package config

// DataJanitorConfig is data.janitor in hive.yaml. Every field is optional.
// Pointer fields distinguish an explicit 0 (disable that rule or the guard)
// from an absent key (use the default). Defaults live in pkg/datajanitor.
type DataJanitorConfig struct {
	// Enabled turns the whole janitor off when false. Env
	// HIVE_DATA_JANITOR_ENABLED overrides.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// DryRun selects and reports without deleting. Env
	// HIVE_DATA_JANITOR_DRY_RUN overrides.
	DryRun *bool `yaml:"dry_run,omitempty" json:"dry_run,omitempty"`
	// IntervalMinutes is the time between scheduled runs.
	IntervalMinutes int `yaml:"interval_minutes,omitempty" json:"interval_minutes,omitempty"`

	WorktreeRetentionDays    *int `yaml:"worktree_retention_days,omitempty" json:"worktree_retention_days,omitempty"`
	CacheRetentionDays       *int `yaml:"cache_retention_days,omitempty" json:"cache_retention_days,omitempty"`
	TmpRetentionDays         *int `yaml:"tmp_retention_days,omitempty" json:"tmp_retention_days,omitempty"`
	LogRetentionDays         *int `yaml:"log_retention_days,omitempty" json:"log_retention_days,omitempty"`
	TranscriptRetentionDays  *int `yaml:"transcript_retention_days,omitempty" json:"transcript_retention_days,omitempty"`
	OrphanAgentRetentionDays *int `yaml:"orphan_agent_retention_days,omitempty" json:"orphan_agent_retention_days,omitempty"`
	// OrphanMaxFractionPercent caps the share of one root's agent dirs the
	// orphan rule may remove in a single run.
	OrphanMaxFractionPercent int `yaml:"orphan_max_fraction_percent,omitempty" json:"orphan_max_fraction_percent,omitempty"`

	// SizeGuardPercent is the /data fill level that triggers an immediate
	// run and a warning. 0 disables the guard.
	SizeGuardPercent         *int `yaml:"size_guard_percent,omitempty" json:"size_guard_percent,omitempty"`
	SizeGuardCheckMinutes    int  `yaml:"size_guard_check_minutes,omitempty" json:"size_guard_check_minutes,omitempty"`
	SizeGuardCooldownMinutes int  `yaml:"size_guard_cooldown_minutes,omitempty" json:"size_guard_cooldown_minutes,omitempty"`
	// CapacityBytes overrides the volume size the guard divides by. 0 reads
	// the CephFS quota, then statfs.
	CapacityBytes int64 `yaml:"capacity_bytes,omitempty" json:"capacity_bytes,omitempty"`

	// Extra paths (absolute, under /data) added to the built-in lists.
	ExtraCacheDirs      []string `yaml:"extra_cache_dirs,omitempty" json:"extra_cache_dirs,omitempty"`
	ExtraTmpDirs        []string `yaml:"extra_tmp_dirs,omitempty" json:"extra_tmp_dirs,omitempty"`
	ExtraProtectedPaths []string `yaml:"extra_protected_paths,omitempty" json:"extra_protected_paths,omitempty"`
}

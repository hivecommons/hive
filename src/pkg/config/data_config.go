package config

// DataConfig is the data: block of hive.yaml. It moved here from config.go
// unchanged when the janitor block was added (hivecommons/hive#20927).
type DataConfig struct {
	MetricsDir         string `yaml:"metrics_dir"`
	LogsDir            string `yaml:"logs_dir"`
	ClaudeSessionsDir  string `yaml:"claude_sessions_dir"`
	CopilotSessionsDir string `yaml:"copilot_sessions_dir"`
	BobSessionsDir     string `yaml:"bob_sessions_dir"`
	AgentsDir          string `yaml:"agents_dir"`
	// NousDir is the durable root for Nous (Experiment Lab) state:
	// governor ledger and principles, baseline snapshots and the dashboard
	// panel configuration (#11694). Default /data/nous; HIVE_NOUS_DATA_DIR
	// overrides it at runtime.
	NousDir string `yaml:"nous_dir,omitempty"`
	// WorkflowsDir is the durable root for stored workflow models
	// (hivecommons/hive#17620); models live under <dir>/workflows. Empty
	// means the hive data dir (/data); HIVE_WORKFLOWS_DATA_DIR overrides.
	WorkflowsDir string `yaml:"workflows_dir,omitempty"`
	// SkinsDir is the durable root for marketplace-installed skins (RFC
	// #22969 S-38); records live under <dir>/skinmarketplace, separate
	// from the local skin library's <dir>/skins. Empty means the hive
	// data dir (/data); HIVE_SKINS_DATA_DIR overrides.
	SkinsDir string `yaml:"skins_dir,omitempty"`

	// SessionRetentionDays is how many days of CLI session-state directories to
	// keep. Session directories are created per CLI invocation and were never
	// deleted, so they grow without bound on the shared /data PVC.
	//
	// Pointer so an explicit 0 (disable pruning) is distinguishable from the
	// key being absent (apply the default).
	SessionRetentionDays *int `yaml:"session_retention_days,omitempty"`

	// Janitor tunes the periodic /data janitor (pkg/datajanitor). Absent
	// means every default applies; see docs/data-janitor.md.
	Janitor *DataJanitorConfig `yaml:"janitor,omitempty" json:"janitor,omitempty"`
}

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
	// NodeModulesRetentionDays removes node_modules of idle projects that have
	// a lockfile (default 14). CodexSessionRetentionDays ages Codex session
	// .jsonl logs (default 30). IdleCloneRetentionDays is opt-in: it removes
	// whole idle, clean, fully pushed per-agent clones (default 0, off).
	NodeModulesRetentionDays  *int `yaml:"node_modules_retention_days,omitempty" json:"node_modules_retention_days,omitempty"`
	CodexSessionRetentionDays *int `yaml:"codex_session_retention_days,omitempty" json:"codex_session_retention_days,omitempty"`
	IdleCloneRetentionDays    *int `yaml:"idle_clone_retention_days,omitempty" json:"idle_clone_retention_days,omitempty"`
	// AgentNodeModulesRetentionH prunes dependency trees inside a configured
	// but idle agent's home: agents/<name>/node_modules, its one-level
	// projects' node_modules, web/.next and .cache (default 24 hours). An
	// explicit 0 disables the rule (hivecommons/hive#22446).
	AgentNodeModulesRetentionH *int `yaml:"agent_node_modules_retention_h,omitempty" json:"agent_node_modules_retention_h,omitempty"`
	// OrphanMaxFractionPercent caps the share of one root's agent dirs the
	// orphan rule may remove in a single run.
	OrphanMaxFractionPercent int `yaml:"orphan_max_fraction_percent,omitempty" json:"orphan_max_fraction_percent,omitempty"`

	// SizeGuardPercent is the /data fill level that triggers an immediate
	// run and a warning. 0 disables the guard.
	SizeGuardPercent *int `yaml:"size_guard_percent,omitempty" json:"size_guard_percent,omitempty"`
	// SizeGuardFiles is the /data file count that triggers an immediate
	// emergency run and a warning. 0 disables the file-count guard. Env
	// HIVE_DATA_JANITOR_SIZE_GUARD_FILES overrides.
	SizeGuardFiles *int `yaml:"size_guard_files,omitempty" json:"size_guard_files,omitempty"`
	// EmergencyCacheRetentionDays replaces cache_retention_days in a run the
	// guard triggered, when shorter.
	EmergencyCacheRetentionDays *int `yaml:"emergency_cache_retention_days,omitempty" json:"emergency_cache_retention_days,omitempty"`
	// DeleteBatchFiles and DeletePauseMillis throttle deletion: after every
	// batch of files the janitor sleeps, so a mass prune does not saturate
	// CephFS. A pause of 0 turns throttling off. Env
	// HIVE_DATA_JANITOR_DELETE_BATCH_FILES / _DELETE_PAUSE_MS override.
	DeleteBatchFiles         *int `yaml:"delete_batch_files,omitempty" json:"delete_batch_files,omitempty"`
	DeletePauseMillis        *int `yaml:"delete_pause_ms,omitempty" json:"delete_pause_ms,omitempty"`
	SizeGuardCheckMinutes    int  `yaml:"size_guard_check_minutes,omitempty" json:"size_guard_check_minutes,omitempty"`
	SizeGuardCooldownMinutes int  `yaml:"size_guard_cooldown_minutes,omitempty" json:"size_guard_cooldown_minutes,omitempty"`
	// CapacityBytes overrides the volume size the guard divides by. 0 reads
	// the CephFS quota, then statfs. For a bind-mounted subdirectory, statfs
	// is not used, so the byte guard requires a quota or this override.
	CapacityBytes int64 `yaml:"capacity_bytes,omitempty" json:"capacity_bytes,omitempty"`

	// Extra paths (absolute, under /data) added to the built-in lists.
	ExtraCacheDirs      []string `yaml:"extra_cache_dirs,omitempty" json:"extra_cache_dirs,omitempty"`
	ExtraTmpDirs        []string `yaml:"extra_tmp_dirs,omitempty" json:"extra_tmp_dirs,omitempty"`
	ExtraProtectedPaths []string `yaml:"extra_protected_paths,omitempty" json:"extra_protected_paths,omitempty"`
}

// Package datajanitor keeps a hive's /data volume bounded.
//
// Hosted hives store everything on one CephFS PVC mounted at /data. Two costs
// grow with it. Bytes fill the shared Ceph pool, and the file count slows
// every pod start, because CRI-O relabels the whole volume for SELinux before
// the container runs and that relabel times out under load on a large tree
// (hivecommons/hive#20927, #20914).
//
// The janitor runs on a timer and on demand (see SizeGuard). Each run applies
// a fixed set of selection rules (rules.go) to hive-owned, regenerable data:
// worktrees for merged or gone branches, tool caches, tmp trees, rotated logs,
// old CLI transcripts, and directories left behind by agents that no longer
// exist. Every candidate passes through a protection check (protect.go)
// before anything is removed, so config, credentials, beads and the knowledge
// store are never touched even if a rule is misconfigured. Dry-run mode runs
// the same selection and reports what it would free without deleting.
package datajanitor

import (
	"path/filepath"
	"time"

	"github.com/hivecommons/hive/crux/sandbox"
)

// Defaults. Each one is the fallback for a config knob of the same name under
// data.janitor in hive.yaml; nothing in this package reads a literal instead.
const (
	// DefaultInterval matches the existing session-prune cadence. Nothing the
	// janitor reclaims is urgent; the size guard covers the urgent case.
	DefaultInterval = 6 * time.Hour

	// DefaultWorktreeRetentionDays is how long a worktree for a merged or
	// deleted branch is kept after its last write. A week leaves time to look
	// at a just-merged change without keeping every PR's checkout forever.
	DefaultWorktreeRetentionDays = 7

	// DefaultCacheRetentionDays matches sessionprune.DefaultHomeRetentionDays:
	// a cache entry untouched for two weeks is cheap to refetch.
	DefaultCacheRetentionDays = 14

	// DefaultTmpRetentionDays bounds scratch files. Nothing durable belongs in
	// a tmp tree, so three days only protects a long-running job.
	DefaultTmpRetentionDays = 3

	// DefaultLogRetentionDays bounds rotated (no longer written) log files.
	DefaultLogRetentionDays = 14

	// DefaultTranscriptRetentionDays matches the token scanners' 30-day
	// look-back, so pruning never truncates dashboard token history.
	DefaultTranscriptRetentionDays = 30

	// DefaultNodeModulesRetentionDays is how long a project with a lockfile
	// must be untouched before its node_modules is removed. `npm ci` restores
	// it, so two weeks idle is cheap to undo.
	DefaultNodeModulesRetentionDays = 14

	// DefaultAgentNodeModulesRetentionHours is how long an idle agent's
	// dependency trees (/data/agents/<name>/node_modules, its one-level
	// projects' node_modules, web/.next and .cache) must be untouched before
	// the agent_node_modules rule prunes them (hivecommons/hive#22446). An
	// install rebuilds them, so a day covers a hive that restarts a kicked
	// agent later the same day.
	DefaultAgentNodeModulesRetentionHours = 24

	// DefaultCodexSessionRetentionDays ages Codex session logs
	// (.codex/sessions/**/*.jsonl). They are history, not credentials.
	DefaultCodexSessionRetentionDays = 30

	// DefaultIdleCloneRetentionDays is zero: removing whole per-agent clones
	// is opt-in (data.janitor.idle_clone_retention_days).
	DefaultIdleCloneRetentionDays = 0

	// DefaultOrphanAgentRetentionDays is how long a directory for an agent
	// that is no longer configured is kept after its last write.
	DefaultOrphanAgentRetentionDays = 14

	// DefaultOrphanMaxFractionPercent stops the orphan rule when it would
	// remove more than this share of the agent directories in one root. A
	// config that failed to load all its agents looks exactly like "every
	// agent was deleted"; refusing a mass removal turns that into a log line
	// instead of data loss.
	DefaultOrphanMaxFractionPercent = 50

	// DefaultSizeGuardPercent is the /data fill level that triggers an
	// immediate janitor run and a dashboard and fleet-health warning.
	DefaultSizeGuardPercent = 80

	// DefaultSizeGuardFiles is the /data file count that trips the guard.
	// CRI-O relabels every file before every container start, so the count
	// (not the bytes) decides whether a pod can start under load. The
	// incident that motivated the guard had hives wedged at roughly
	// 200k files; 150k leaves headroom to clean up first.
	DefaultSizeGuardFiles = 150_000

	// DefaultEmergencyCacheRetentionDays is the cache retention a guard-tripped
	// run applies instead of DefaultCacheRetentionDays: when the volume is
	// over a guard, freeing space beats keeping a warm cache.
	DefaultEmergencyCacheRetentionDays = 1

	// DefaultDeleteBatchFiles and DefaultDeletePause throttle deletion: after
	// each batch of removed files the janitor sleeps. A mass prune on CephFS
	// is a burst of unlinks against the MDS that also serves every other
	// tenant; at these values it stays near 500 files per second.
	DefaultDeleteBatchFiles = 100
	DefaultDeletePause      = 200 * time.Millisecond

	// DefaultSizeGuardCheckInterval is how often the guard measures /data. On
	// CephFS the measurement is two xattr reads, so this is cheap.
	DefaultSizeGuardCheckInterval = 15 * time.Minute

	// DefaultSizeGuardCooldown is the minimum gap between two guard-triggered
	// runs, so a volume the janitor cannot shrink does not trigger a full scan
	// every check.
	DefaultSizeGuardCooldown = time.Hour

	// DefaultWalkMaxFiles caps the fallback file-count walk used when /data is
	// not CephFS. Beyond the cap the count is reported as a lower bound.
	DefaultWalkMaxFiles = 2_000_000

	// DefaultDataRoot is the hive's persistent volume mount.
	DefaultDataRoot = "/data"

	// DefaultVenvCacheRetentionDays is how long an unused shared sandbox venv
	// entry is kept before the LRU rule removes it. It matches the general
	// cache retention: a venv is cheap to rebuild, but keeping a warm one for
	// an active repo avoids a 53k-file install.
	DefaultVenvCacheRetentionDays = 14
)

// Settings is the resolved janitor configuration. Retention values of zero or
// less disable the matching rule.
type Settings struct {
	Enabled bool
	DryRun  bool

	DataRoot string
	Interval time.Duration

	WorktreeRetention    time.Duration
	CacheRetention       time.Duration
	TmpRetention         time.Duration
	LogRetention         time.Duration
	TranscriptRetention  time.Duration
	OrphanAgentRetention time.Duration
	// NodeModulesRetention, CodexSessionRetention and IdleCloneRetention
	// disable their rule at zero or less. IdleCloneRetention is off by default.
	NodeModulesRetention  time.Duration
	CodexSessionRetention time.Duration
	IdleCloneRetention    time.Duration
	// AgentNodeModulesRetention bounds the dependency trees inside a
	// configured agent's home (agents/<name>/node_modules,
	// agents/<name>/*/node_modules, web/.next, .cache). Zero or less disables
	// the rule.
	AgentNodeModulesRetention time.Duration

	OrphanMaxFractionPercent int

	// SizeGuardPercent of zero or less disables the bytes guard.
	SizeGuardPercent int
	// SizeGuardFiles of zero or less disables the file-count guard.
	SizeGuardFiles int64
	// EmergencyCacheRetention replaces CacheRetention in a run the guard
	// triggered, when shorter. Zero or less keeps CacheRetention.
	EmergencyCacheRetention time.Duration
	// DeleteBatchFiles and DeletePause throttle removal; either at zero or
	// less turns throttling off.
	DeleteBatchFiles       int
	DeletePause            time.Duration
	SizeGuardCheckInterval time.Duration
	SizeGuardCooldown      time.Duration
	// CapacityBytes overrides the volume size read from statfs. Zero means
	// "use statfs".
	CapacityBytes int64
	WalkMaxFiles  int64

	// VenvCacheDir is the shared, content-addressed sandbox venv cache
	// (hivecommons/hive#21499). Empty disables the rule. The executor writes
	// entries; this rule evicts them by last use.
	VenvCacheDir string
	// VenvCacheMaxEntries and VenvCacheMaxBytes cap the cache. Zero or less
	// disables that cap.
	VenvCacheMaxEntries int
	VenvCacheMaxBytes   int64
	// VenvCacheRetention removes entries nothing has used for this long.
	// Zero or less leaves eviction purely to the caps.
	VenvCacheRetention time.Duration

	// Rule inputs. Paths are absolute.
	RepoGlobs        []string    // directories that may hold a git clone with worktrees
	CacheDirs        []string    // regenerable caches, trimmed file by file
	CacheUnits       []CacheUnit // caches that are only valid whole, trimmed entry by entry
	TmpDirs          []string    // scratch trees, trimmed file by file
	LogDirs          []string    // trees holding rotated logs
	TranscriptDirs   []string    // CLI transcript trees (*.jsonl)
	CodexSessionDirs []string    // Codex session trees; only *.jsonl, carved out of the .codex protection
	CloneGlobs       []string    // per-agent clones the idle-clone rule may remove
	AgentRoots       []string    // parents of per-agent directories
	ProtectedPaths   []string    // never removed, never descended into for removal
	ReferencedPrefix []string    // owned by another sweeper (e.g. live sessions); skipped
}

// CacheUnit is a cache whose entries must be removed whole. Deleting single
// files from an unpacked wheel or a downloaded tool version would leave a
// broken entry that the owning tool trusts. Each directory matching Glob is
// one entry, removed when nothing inside it was written within the retention.
type CacheUnit struct {
	Glob string
	// KeepNewest entries per parent directory are never removed, so the
	// version currently in use survives however old it is.
	KeepNewest int
}

// Days converts a retention in days to a duration; zero or negative stays
// non-positive so the rule is disabled.
func Days(n int) time.Duration {
	const day = 24 * time.Hour
	return time.Duration(n) * day
}

// DefaultSettings returns the settings used when hive.yaml has no
// data.janitor block, rooted at dataRoot.
func DefaultSettings(dataRoot string) Settings {
	if dataRoot == "" {
		dataRoot = DefaultDataRoot
	}
	j := func(p ...string) string { return filepath.Join(append([]string{dataRoot}, p...)...) }
	return Settings{
		Enabled:                   true,
		DataRoot:                  dataRoot,
		Interval:                  DefaultInterval,
		WorktreeRetention:         Days(DefaultWorktreeRetentionDays),
		CacheRetention:            Days(DefaultCacheRetentionDays),
		TmpRetention:              Days(DefaultTmpRetentionDays),
		LogRetention:              Days(DefaultLogRetentionDays),
		TranscriptRetention:       Days(DefaultTranscriptRetentionDays),
		OrphanAgentRetention:      Days(DefaultOrphanAgentRetentionDays),
		NodeModulesRetention:      Days(DefaultNodeModulesRetentionDays),
		AgentNodeModulesRetention: DefaultAgentNodeModulesRetentionHours * time.Hour,
		CodexSessionRetention:     Days(DefaultCodexSessionRetentionDays),
		IdleCloneRetention:        Days(DefaultIdleCloneRetentionDays),
		OrphanMaxFractionPercent:  DefaultOrphanMaxFractionPercent,
		SizeGuardPercent:          DefaultSizeGuardPercent,
		SizeGuardFiles:            DefaultSizeGuardFiles,
		EmergencyCacheRetention:   Days(DefaultEmergencyCacheRetentionDays),
		DeleteBatchFiles:          DefaultDeleteBatchFiles,
		DeletePause:               DefaultDeletePause,
		SizeGuardCheckInterval:    DefaultSizeGuardCheckInterval,
		SizeGuardCooldown:         DefaultSizeGuardCooldown,
		WalkMaxFiles:              DefaultWalkMaxFiles,
		// Shared sandbox venvs live outside the protected sandbox tree so
		// this rule can reclaim them by last use (#21499).
		VenvCacheDir:        filepath.Join(dataRoot, filepath.FromSlash(sandbox.VenvCacheSubdir)),
		VenvCacheMaxEntries: sandbox.DefaultVenvCacheMaxEntries,
		VenvCacheMaxBytes:   sandbox.DefaultVenvCacheMaxBytes,
		VenvCacheRetention:  Days(DefaultVenvCacheRetentionDays),
		// Shared clones live directly under the shared HOME; per-agent
		// workspaces may hold their own clone one level down.
		RepoGlobs: []string{j("home", "*"), j("agents", "*", "*")},
		CacheDirs: []string{
			j("home", ".cache", "go-build"),
			j("home", ".cache", "pip"),
			j("home", ".npm", "_cacache"),
			j("home", "go", "pkg", "mod", "cache", "download"),
			j("home", "agents", "*", ".npm", "_cacache"),
			j("home", "agents", "*", "go", "pkg", "mod", "cache", "download"),
		},
		// uv unpacks each wheel once into archive-v0/<id> and links
		// environments to it; uv re-fetches an entry that is gone. The
		// copilot CLI keeps one directory per downloaded version and
		// downloads again when it needs one; the newest is always kept.
		CacheUnits: []CacheUnit{
			{Glob: j("home", ".cache", "uv", "archive-v0", "*")},
			{Glob: j("home", ".cache", "uv", "builds-v0", "*")},
			{Glob: j("home", ".cache", "copilot", "pkg", "*", "*"), KeepNewest: 1},
			// Tool downloads that are only valid whole. Browsers keep the
			// two newest builds so the version in use survives.
			{Glob: j("home", ".cache", "ms-playwright", "*"), KeepNewest: 2},
			{Glob: j("home", ".cache", "puppeteer", "*", "*"), KeepNewest: 2},
			{Glob: j("home", ".cache", "node-gyp", "*")},
			{Glob: j("home", ".cache", "yarn", "*", "*")},
			{Glob: j("home", ".npm", "_npx", "*")},
			{Glob: j("home", "agents", "*", ".npm", "_npx", "*")},
			// Extracted Go modules, one directory per module@version; go
			// extracts again from the download cache or the network.
			{Glob: j("home", "go", "pkg", "mod", "*", "*@*")},
			{Glob: j("home", "go", "pkg", "mod", "*", "*", "*@*")},
			{Glob: j("home", "go", "pkg", "mod", "*", "*", "*", "*@*")},
			{Glob: j("home", "go", "pkg", "mod", "*", "*", "*", "*", "*@*")},
			{Glob: j("home", "go", "pkg", "mod", "*", "*", "*", "*", "*", "*@*")},
			{Glob: j("home", "go", "pkg", "mod", "*", "*", "*", "*", "*", "*", "*@*")},
			{Glob: j("home", "agents", "*", "go", "pkg", "mod", "*", "*@*")},
			{Glob: j("home", "agents", "*", "go", "pkg", "mod", "*", "*", "*@*")},
			{Glob: j("home", "agents", "*", "go", "pkg", "mod", "*", "*", "*", "*@*")},
			{Glob: j("home", "agents", "*", "go", "pkg", "mod", "*", "*", "*", "*", "*@*")},
			{Glob: j("home", "agents", "*", "go", "pkg", "mod", "*", "*", "*", "*", "*", "*@*")},
			{Glob: j("home", "agents", "*", "go", "pkg", "mod", "*", "*", "*", "*", "*", "*", "*@*")},
		},
		TmpDirs:          []string{j("tmp"), j("home", "tmp"), j("home", ".bob", "tmp")},
		LogDirs:          []string{j("logs")},
		TranscriptDirs:   []string{j("home", ".claude", "projects")},
		CodexSessionDirs: []string{j("home", ".codex", "sessions"), j("agents", "*", ".codex", "sessions")},
		CloneGlobs:       []string{j("agents", "*", "*")},
		// Agent workspaces only. Interactive homes (/data/home/agents/<a>)
		// hold CLI credentials and auto-memory and are never orphan-swept.
		AgentRoots:     []string{j("agents")},
		ProtectedPaths: DefaultProtectedPaths(dataRoot),
		ReferencedPrefix: []string{
			// Live user-session worktrees have their own sweeper that knows
			// which sessions are alive (crux/agent SweepWorktrees).
			j("session-sandbox"),
		},
	}
}

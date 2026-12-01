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

	OrphanMaxFractionPercent int

	// SizeGuardPercent of zero or less disables the guard.
	SizeGuardPercent       int
	SizeGuardCheckInterval time.Duration
	SizeGuardCooldown      time.Duration
	// CapacityBytes overrides the volume size read from statfs. Zero means
	// "use statfs".
	CapacityBytes int64
	WalkMaxFiles  int64

	// Rule inputs. Paths are absolute.
	RepoGlobs        []string // directories that may hold a git clone with worktrees
	CacheDirs        []string // regenerable caches, trimmed file by file
	TmpDirs          []string // scratch trees, trimmed file by file
	LogDirs          []string // trees holding rotated logs
	TranscriptDirs   []string // CLI transcript trees (*.jsonl)
	AgentRoots       []string // parents of per-agent directories
	ProtectedPaths   []string // never removed, never descended into for removal
	ReferencedPrefix []string // owned by another sweeper (e.g. live sessions); skipped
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
		Enabled:                  true,
		DataRoot:                 dataRoot,
		Interval:                 DefaultInterval,
		WorktreeRetention:        Days(DefaultWorktreeRetentionDays),
		CacheRetention:           Days(DefaultCacheRetentionDays),
		TmpRetention:             Days(DefaultTmpRetentionDays),
		LogRetention:             Days(DefaultLogRetentionDays),
		TranscriptRetention:      Days(DefaultTranscriptRetentionDays),
		OrphanAgentRetention:     Days(DefaultOrphanAgentRetentionDays),
		OrphanMaxFractionPercent: DefaultOrphanMaxFractionPercent,
		SizeGuardPercent:         DefaultSizeGuardPercent,
		SizeGuardCheckInterval:   DefaultSizeGuardCheckInterval,
		SizeGuardCooldown:        DefaultSizeGuardCooldown,
		WalkMaxFiles:             DefaultWalkMaxFiles,
		// Shared clones live directly under the shared HOME; per-agent
		// workspaces may hold their own clone one level down.
		RepoGlobs: []string{j("home", "*"), j("agents", "*", "*")},
		CacheDirs: []string{
			j("home", ".cache", "go-build"),
			j("home", ".cache", "pip"),
			j("home", ".npm", "_cacache"),
			j("home", "go", "pkg", "mod", "cache", "download"),
		},
		TmpDirs:        []string{j("tmp"), j("home", "tmp")},
		LogDirs:        []string{j("logs")},
		TranscriptDirs: []string{j("home", ".claude", "projects")},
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

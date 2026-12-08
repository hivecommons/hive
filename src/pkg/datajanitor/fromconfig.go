package datajanitor

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Env overrides for the two switches an operator most often flips without
// editing hive.yaml.
const (
	EnvEnabled = "HIVE_DATA_JANITOR_ENABLED"
	EnvDryRun  = "HIVE_DATA_JANITOR_DRY_RUN"
	// EnvSizeGuardFiles overrides data.janitor.size_guard_files; 0 disables
	// the file-count guard.
	EnvSizeGuardFiles = "HIVE_DATA_JANITOR_SIZE_GUARD_FILES"
	// EnvDeleteBatchFiles and EnvDeletePauseMillis override the deletion
	// throttle; a pause of 0 turns it off.
	EnvDeleteBatchFiles  = "HIVE_DATA_JANITOR_DELETE_BATCH_FILES"
	EnvDeletePauseMillis = "HIVE_DATA_JANITOR_DELETE_PAUSE_MS"
)

// FromConfig resolves data.janitor (and the data: dirs it shares) into
// Settings on top of DefaultSettings(dataRoot). getenv is os.Getenv in
// production.
func FromConfig(d config.DataConfig, dataRoot string, getenv func(string) string) Settings {
	s := DefaultSettings(dataRoot)
	if d.LogsDir != "" {
		s.LogDirs = []string{d.LogsDir}
	}
	// Per-agent dated error logs (/data/agents/<a>/.bob/.bob-errors).
	s.LogDirs = append(s.LogDirs, filepath.Join(s.DataRoot, "agents", "*", ".bob", ".bob-errors"))
	// Per-agent home bulk the shared roots above never see: each agent's own
	// tool caches and scratch worktrees live in dot-directories under
	// /data/agents/<a>/, and filepath.Glob does not match leading-dot names
	// through wildcards, so both the shared-home cache roots and the
	// agents/*/* repo glob skip them. Long-lived spokes accumulate multiple
	// GB per agent there (module caches, stale scratch worktrees) with no
	// rule reclaiming any of it.
	s.CacheDirs = append(s.CacheDirs,
		filepath.Join(s.DataRoot, "agents", "*", ".cache"),
		filepath.Join(s.DataRoot, "agents", "*", ".gomodcache-*"),
		filepath.Join(s.DataRoot, "agents", "*", ".gopath"),
		filepath.Join(s.DataRoot, "agents", "*", ".gopath-*"),
		filepath.Join(s.DataRoot, "agents", "*", ".gocache-*"),
		filepath.Join(s.DataRoot, "agents", "*", ".npm-caveman-cache"),
		filepath.Join(s.DataRoot, "home", ".gopath-*"),
		filepath.Join(s.DataRoot, "home", ".gocache-*"),
	)
	// An agent home can itself be the clone its scratch worktrees are
	// registered against (agents/<a>/.git); the default agents/*/* glob is
	// one level too deep to see it. selectWorktrees skips anything without
	// a .git directory, so the extra glob is inert for non-clone homes.
	s.RepoGlobs = append(s.RepoGlobs, filepath.Join(s.DataRoot, "agents", "*"))
	if d.ClaudeSessionsDir != "" {
		s.TranscriptDirs = []string{d.ClaudeSessionsDir}
	}

	if c := d.Janitor; c != nil {
		if c.Enabled != nil {
			s.Enabled = *c.Enabled
		}
		if c.DryRun != nil {
			s.DryRun = *c.DryRun
		}
		setMinutes(&s.Interval, c.IntervalMinutes)
		setDays(&s.WorktreeRetention, c.WorktreeRetentionDays)
		setDays(&s.CacheRetention, c.CacheRetentionDays)
		setDays(&s.TmpRetention, c.TmpRetentionDays)
		setDays(&s.LogRetention, c.LogRetentionDays)
		setDays(&s.TranscriptRetention, c.TranscriptRetentionDays)
		setDays(&s.OrphanAgentRetention, c.OrphanAgentRetentionDays)
		setDays(&s.NodeModulesRetention, c.NodeModulesRetentionDays)
		setDays(&s.CodexSessionRetention, c.CodexSessionRetentionDays)
		setDays(&s.IdleCloneRetention, c.IdleCloneRetentionDays)
		// Hours, not days: this tree regrows on the next kick, so the knob is
		// finer-grained than the others.
		if c.AgentNodeModulesRetentionH != nil {
			s.AgentNodeModulesRetention = time.Duration(*c.AgentNodeModulesRetentionH) * time.Hour
		}
		const maxPercent = 100
		if c.OrphanMaxFractionPercent > 0 && c.OrphanMaxFractionPercent <= maxPercent {
			s.OrphanMaxFractionPercent = c.OrphanMaxFractionPercent
		}
		if c.SizeGuardPercent != nil && *c.SizeGuardPercent <= maxPercent {
			s.SizeGuardPercent = *c.SizeGuardPercent
		}
		if c.SizeGuardFiles != nil {
			s.SizeGuardFiles = int64(*c.SizeGuardFiles)
		}
		setDays(&s.EmergencyCacheRetention, c.EmergencyCacheRetentionDays)
		if c.DeleteBatchFiles != nil {
			s.DeleteBatchFiles = *c.DeleteBatchFiles
		}
		if c.DeletePauseMillis != nil {
			s.DeletePause = time.Duration(*c.DeletePauseMillis) * time.Millisecond
		}
		setMinutes(&s.SizeGuardCheckInterval, c.SizeGuardCheckMinutes)
		setMinutes(&s.SizeGuardCooldown, c.SizeGuardCooldownMinutes)
		if c.CapacityBytes > 0 {
			s.CapacityBytes = c.CapacityBytes
		}
		s.CacheDirs = append(s.CacheDirs, c.ExtraCacheDirs...)
		s.TmpDirs = append(s.TmpDirs, c.ExtraTmpDirs...)
		s.ProtectedPaths = append(s.ProtectedPaths, c.ExtraProtectedPaths...)
	}

	if getenv != nil {
		if v, ok := parseBool(getenv(EnvEnabled)); ok {
			s.Enabled = v
		}
		if v, ok := parseBool(getenv(EnvDryRun)); ok {
			s.DryRun = v
		}
		if v, err := strconv.ParseInt(strings.TrimSpace(getenv(EnvSizeGuardFiles)), 10, 64); err == nil {
			s.SizeGuardFiles = v
		}
		if v, err := strconv.Atoi(strings.TrimSpace(getenv(EnvDeleteBatchFiles))); err == nil {
			s.DeleteBatchFiles = v
		}
		if v, err := strconv.Atoi(strings.TrimSpace(getenv(EnvDeletePauseMillis))); err == nil {
			s.DeletePause = time.Duration(v) * time.Millisecond
		}
	}
	return s
}

func setDays(dst *time.Duration, days *int) {
	if days != nil {
		*dst = Days(*days)
	}
}

func setMinutes(dst *time.Duration, minutes int) {
	if minutes > 0 {
		*dst = time.Duration(minutes) * time.Minute
	}
}

func parseBool(raw string) (bool, bool) {
	v, err := strconv.ParseBool(strings.TrimSpace(raw))
	return v, err == nil
}

// Getenv is os.Getenv, named so callers read as FromConfig(d, root, Getenv).
var Getenv = os.Getenv

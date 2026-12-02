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
		const maxPercent = 100
		if c.OrphanMaxFractionPercent > 0 && c.OrphanMaxFractionPercent <= maxPercent {
			s.OrphanMaxFractionPercent = c.OrphanMaxFractionPercent
		}
		if c.SizeGuardPercent != nil && *c.SizeGuardPercent <= maxPercent {
			s.SizeGuardPercent = *c.SizeGuardPercent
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

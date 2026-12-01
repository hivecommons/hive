package datajanitor

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func intp(n int) *int    { return &n }
func boolp(b bool) *bool { return &b }

func TestFromConfigDefaults(t *testing.T) {
	s := FromConfig(config.DataConfig{LogsDir: "/data/logs", ClaudeSessionsDir: "/data/home/.claude/projects"}, "", nil)
	if !s.Enabled || s.DryRun || s.DataRoot != DefaultDataRoot {
		t.Fatalf("switches = %+v", s)
	}
	checks := map[string][2]time.Duration{
		"interval":    {s.Interval, DefaultInterval},
		"worktree":    {s.WorktreeRetention, Days(DefaultWorktreeRetentionDays)},
		"cache":       {s.CacheRetention, Days(DefaultCacheRetentionDays)},
		"tmp":         {s.TmpRetention, Days(DefaultTmpRetentionDays)},
		"log":         {s.LogRetention, Days(DefaultLogRetentionDays)},
		"transcript":  {s.TranscriptRetention, Days(DefaultTranscriptRetentionDays)},
		"orphan":      {s.OrphanAgentRetention, Days(DefaultOrphanAgentRetentionDays)},
		"guard check": {s.SizeGuardCheckInterval, DefaultSizeGuardCheckInterval},
		"cooldown":    {s.SizeGuardCooldown, DefaultSizeGuardCooldown},
	}
	for name, c := range checks {
		if c[0] != c[1] {
			t.Errorf("%s = %v, want %v", name, c[0], c[1])
		}
	}
	if s.SizeGuardPercent != DefaultSizeGuardPercent || s.OrphanMaxFractionPercent != DefaultOrphanMaxFractionPercent {
		t.Fatalf("percents = %d/%d", s.SizeGuardPercent, s.OrphanMaxFractionPercent)
	}
	if s.LogDirs[0] != "/data/logs" || s.TranscriptDirs[0] != "/data/home/.claude/projects" {
		t.Fatalf("dirs = %v %v", s.LogDirs, s.TranscriptDirs)
	}
}

func TestFromConfigOverridesAndEnv(t *testing.T) {
	d := config.DataConfig{Janitor: &config.DataJanitorConfig{
		Enabled:                  boolp(true),
		DryRun:                   boolp(false),
		IntervalMinutes:          30,
		WorktreeRetentionDays:    intp(0),
		CacheRetentionDays:       intp(3),
		TmpRetentionDays:         intp(1),
		LogRetentionDays:         intp(5),
		TranscriptRetentionDays:  intp(60),
		OrphanAgentRetentionDays: intp(2),
		OrphanMaxFractionPercent: 25,
		SizeGuardPercent:         intp(0),
		SizeGuardCheckMinutes:    5,
		SizeGuardCooldownMinutes: 10,
		CapacityBytes:            1 << 30,
		ExtraCacheDirs:           []string{"/data/extra-cache"},
		ExtraTmpDirs:             []string{"/data/extra-tmp"},
		ExtraProtectedPaths:      []string{"/data/keep-me"},
	}}
	env := map[string]string{EnvDryRun: "true", EnvEnabled: "not-a-bool"}
	s := FromConfig(d, "/data", func(k string) string { return env[k] })

	if !s.DryRun {
		t.Fatal("env dry-run override ignored")
	}
	if !s.Enabled {
		t.Fatal("an unparseable env value must not change the config")
	}
	if s.Interval != 30*time.Minute || s.WorktreeRetention != 0 || s.CacheRetention != Days(3) ||
		s.TmpRetention != Days(1) || s.LogRetention != Days(5) || s.TranscriptRetention != Days(60) ||
		s.OrphanAgentRetention != Days(2) || s.OrphanMaxFractionPercent != 25 || s.SizeGuardPercent != 0 ||
		s.SizeGuardCheckInterval != 5*time.Minute || s.SizeGuardCooldown != 10*time.Minute || s.CapacityBytes != 1<<30 {
		t.Fatalf("overrides not applied: %+v", s)
	}
	last := func(l []string) string { return l[len(l)-1] }
	if last(s.CacheDirs) != "/data/extra-cache" || last(s.TmpDirs) != "/data/extra-tmp" || last(s.ProtectedPaths) != "/data/keep-me" {
		t.Fatal("extra paths not appended")
	}

	env[EnvEnabled] = "false"
	if FromConfig(d, "/data", func(k string) string { return env[k] }).Enabled {
		t.Fatal("env disable ignored")
	}
}

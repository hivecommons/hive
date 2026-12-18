package main

import (
	"context"
	"time"

	"github.com/hivecommons/hive/crux/skillreg"
	"github.com/hivecommons/hive/pkg/config"
)

// Skill sources (#24446): skills.sources lists git locations whose skill
// directories are imported unmodified into the skills registry directory, where
// the loader reads "<name>/SKILL.md" bundles next to flat "<name>.md" skills.

const (
	skillsRegistryDir = "/data/skills"
	// defaultSkillsSyncInterval is the re-import cadence when
	// skills.sync_interval is blank or invalid.
	defaultSkillsSyncInterval = 30 * time.Minute
	// minSkillsSyncInterval stops a typo from hammering a git host.
	minSkillsSyncInterval = time.Minute
)

// startSkillSources imports the configured sources now and then on the
// interval. It does nothing when no source is configured; sources added later
// are picked up at the next tick because the loop re-reads the config.
func (b *boot) startSkillSources() {
	if b.ctx == nil || b.cfg == nil {
		return
	}
	go func() {
		for {
			b.lockCfg()
			sources := append([]config.SkillSource(nil), b.cfg.Skills.Sources...)
			interval := parseSkillsSyncInterval(b.cfg.Skills.SyncInterval)
			b.unlockCfg()
			b.syncSkillSources(b.ctx, sources)
			select {
			case <-b.ctx.Done():
				return
			case <-time.After(interval):
			}
		}
	}()
}

func (b *boot) syncSkillSources(ctx context.Context, sources []config.SkillSource) {
	for _, src := range sources {
		names, err := skillreg.Source{Name: src.Name, URL: src.URL, Ref: src.Ref, Path: src.Path}.Sync(ctx, skillsRegistryDir, b.logger)
		if err != nil {
			if b.logger != nil {
				b.logger.Warn("skills: source sync failed", "source", src.Name, "error", err)
			}
			continue
		}
		if b.logger != nil {
			b.logger.Info("skills: source synced", "source", src.Name, "bundles", len(names))
		}
	}
}

func parseSkillsSyncInterval(raw string) time.Duration {
	d, err := time.ParseDuration(raw)
	if err != nil || d < minSkillsSyncInterval {
		return defaultSkillsSyncInterval
	}
	return d
}

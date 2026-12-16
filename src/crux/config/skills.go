package config

import "strings"

// SkillsConfig is the top-level `skills:` block.
type SkillsConfig struct {
	// Default names registry skills that every agent gets in addition to its
	// own skills (agent spec or agents.<name>.skills). It is hive-wide, so an
	// agent added later, for example by a level pack, gets them too.
	Default []string `yaml:"default,omitempty" json:"default,omitempty"`
	// Sources are git locations whose skill directories (SKILL.md plus
	// scripts and references) are imported unmodified into the registry
	// directory (#24446).
	Sources []SkillSource `yaml:"sources,omitempty" json:"sources,omitempty"`
	// SyncInterval is how often sources are re-imported; blank means 30m.
	SyncInterval string `yaml:"sync_interval,omitempty" json:"sync_interval,omitempty"`
}

// SkillSource is one skills.sources entry.
type SkillSource struct {
	Name string `yaml:"name" json:"name"`
	URL  string `yaml:"url" json:"url"`
	Ref  string `yaml:"ref,omitempty" json:"ref,omitempty"`
	Path string `yaml:"path,omitempty" json:"path,omitempty"`
}

// EffectiveSkills returns the default skills followed by the agent's own
// skills, trimmed, without empty names and without duplicates (the first
// occurrence wins). Defaults go first so the 8 KiB kick cap drops an agent's
// own skills before a hive-wide one.
func (s SkillsConfig) EffectiveSkills(agentSkills []string) []string {
	if len(s.Default) == 0 {
		return agentSkills
	}
	out := make([]string, 0, len(s.Default)+len(agentSkills))
	seen := make(map[string]bool, cap(out))
	for _, list := range [][]string{s.Default, agentSkills} {
		for _, name := range list {
			name = strings.TrimSpace(name)
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

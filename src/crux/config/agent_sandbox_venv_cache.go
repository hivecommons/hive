package config

// SandboxVenvCacheConfig is agent_sandbox.venv_cache. It lets every kick for
// the same repo+lockfile share one .venv instead of building a ~53k-file tree
// per kick (hivecommons/hive#21499).
type SandboxVenvCacheConfig struct {
	// Enabled turns the shared cache off for this hive. Absent means on.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Dir overrides the cache location. Empty means
	// <data-root>/cache/sandbox-venvs. The directory must live outside the
	// protected sandbox tree so the data janitor can evict entries.
	Dir string `yaml:"dir,omitempty" json:"dir,omitempty"`
	// MaxEntries caps the number of cached environments. <=0 keeps
	// DefaultVenvCacheMaxEntries.
	MaxEntries int `yaml:"max_entries,omitempty" json:"max_entries,omitempty"`
	// MaxBytes caps the cache size. <=0 keeps DefaultVenvCacheMaxBytes.
	MaxBytes int64 `yaml:"max_bytes,omitempty" json:"max_bytes,omitempty"`
	// ExtraKeyFiles adds repository-relative files to the cache key.
	// An absent per-agent list inherits the global list; an empty list clears it.
	ExtraKeyFiles []string `yaml:"extra_key_files" json:"extra_key_files"`
}

// SandboxVenvCacheOverride changes only the agent's key inputs. Cache
// location, enablement and eviction limits belong to the shared cache.
type SandboxVenvCacheOverride struct {
	ExtraKeyFiles []string `yaml:"extra_key_files" json:"extra_key_files"`
}

// SandboxVenvExtraKeyFiles resolves an agent's additional cache-key files.
func (a AgentConfig) SandboxVenvExtraKeyFiles(global AgentSandboxConfig) []string {
	if a.Sandbox != nil && a.Sandbox.VenvCache != nil && a.Sandbox.VenvCache.ExtraKeyFiles != nil {
		return a.Sandbox.VenvCache.ExtraKeyFiles
	}
	if global.VenvCache != nil {
		return global.VenvCache.ExtraKeyFiles
	}
	return nil
}

const (
	// DefaultSandboxMaxConcurrent bounds concurrent sandbox workspaces on a
	// hive that does not configure agent_sandbox.max_concurrent.
	DefaultSandboxMaxConcurrent = 4
	// DefaultSandboxFailedWorkspaceRetentionS keeps a failed kick's workspace
	// for two days: long enough to inspect, short enough to bound /data.
	DefaultSandboxFailedWorkspaceRetentionS = 48 * 60 * 60
)

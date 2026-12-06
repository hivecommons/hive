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
}

const (
	// DefaultSandboxMaxConcurrent bounds concurrent sandbox workspaces on a
	// hive that does not configure agent_sandbox.max_concurrent.
	DefaultSandboxMaxConcurrent = 4
	// DefaultSandboxFailedWorkspaceRetentionS keeps a failed kick's workspace
	// for two days: long enough to inspect, short enough to bound /data.
	DefaultSandboxFailedWorkspaceRetentionS = 48 * 60 * 60
)

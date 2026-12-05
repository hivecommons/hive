package config

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/sandbox"
)

// SandboxMaxConcurrent returns the configured concurrent-workspace cap, or the
// named default.
func (a AgentSandboxConfig) SandboxMaxConcurrent() int {
	if a.MaxConcurrent > 0 {
		return a.MaxConcurrent
	}
	return DefaultSandboxMaxConcurrent
}

// SandboxFailedWorkspaceRetention returns how long a failed kick's workspace
// is kept.
func (a AgentSandboxConfig) SandboxFailedWorkspaceRetention() time.Duration {
	if a.FailedWorkspaceRetentionS > 0 {
		return time.Duration(a.FailedWorkspaceRetentionS) * time.Second
	}
	return time.Duration(DefaultSandboxFailedWorkspaceRetentionS) * time.Second
}

// SandboxVenvCache resolves the shared venv cache settings: whether it is on,
// its directory, and its LRU caps. dir is empty when disabled.
func (a AgentSandboxConfig) SandboxVenvCache() (enabled bool, dir string, maxEntries int, maxBytes int64) {
	c := a.VenvCache
	if c != nil && c.Enabled != nil && !*c.Enabled {
		return false, "", 0, 0
	}
	if c == nil {
		return true, "", sandbox.DefaultVenvCacheMaxEntries, sandbox.DefaultVenvCacheMaxBytes
	}
	dir = strings.TrimSpace(c.Dir)
	maxEntries = c.MaxEntries
	if maxEntries <= 0 {
		maxEntries = sandbox.DefaultVenvCacheMaxEntries
	}
	maxBytes = c.MaxBytes
	if maxBytes <= 0 {
		maxBytes = sandbox.DefaultVenvCacheMaxBytes
	}
	return true, dir, maxEntries, maxBytes
}

// ValidateVenvCacheDir refuses a cache directory that cannot be shared or that
// the janitor may not evict. An empty dir is valid (it selects the default).
func ValidateVenvCacheDir(dir string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("agent_sandbox.venv_cache.dir must be an absolute path, got %q", dir)
	}
	clean := filepath.ToSlash(filepath.Clean(dir))
	// The shared cache must not be inside the protected sandbox tree, or the
	// janitor could never reclaim an evicted entry.
	if strings.HasSuffix(clean, "/agents/sandbox") || strings.Contains(clean, "/agents/sandbox/") {
		return fmt.Errorf("agent_sandbox.venv_cache.dir must not be inside the protected sandbox workspace tree, got %q", dir)
	}
	return nil
}

// SandboxBlockProblem reports why an agent's effective sandbox block — its own
// sandbox fields, then the agent_sandbox defaults — cannot run a kick, or ""
// when the block is complete. It checks only what config alone decides (the
// same config checks the manager makes before a kick), so the dashboard can
// refuse to turn the sandbox on for an agent whose every kick would fail
// (hivecommons/hive#18525).
func (a *AgentConfig) SandboxBlockProblem(global AgentSandboxConfig) string {
	if strings.TrimSpace(a.SandboxImage(global)) == "" {
		return "no sandbox image: neither the agent's sandbox.image nor agent_sandbox.image is set"
	}
	runtime := a.SandboxRuntime(global)
	if !ValidSandboxRuntimes[runtime] {
		return fmt.Sprintf("sandbox runtime %q is not one hive has (%s, %s, %s or %s)", runtime, SandboxRuntimePodman, SandboxRuntimeJob, SandboxRuntimeOpenShell, SandboxRuntimeSubstrate)
	}
	if job := a.SandboxJob(global); runtime == SandboxRuntimeJob && !job.CopiesWorkspace() && strings.TrimSpace(job.WorkspaceClaim) == "" {
		return "the job sandbox runtime needs job.workspace_claim, in the agent's sandbox.job or in agent_sandbox.job"
	}
	return ""
}

// PrefilledSandboxBlock returns the agent's own sandbox block with the image
// and runtime pinned to what they resolve to now (the agent's value, else the
// agent_sandbox default) and enabled set to true. Every other field is left
// as the agent wrote it, so it keeps inheriting the global default.
func (a *AgentConfig) PrefilledSandboxBlock(global AgentSandboxConfig) *AgentSandboxOverride {
	out := &AgentSandboxOverride{}
	if a != nil && a.Sandbox != nil {
		out = cloneSandboxOverride(a.Sandbox)
	}
	out.Image = a.SandboxImage(global)
	out.Runtime = a.SandboxRuntime(global)
	on := true
	out.Enabled = &on
	return out
}

// CopiedSandboxBlock returns src's sandbox block for another agent to run
// with: src's own fields (deep-copied) with the image and runtime pinned to
// what they resolve to for src, enabled set to true. The publish block is
// dropped, because its verify commands are written for src's repository and
// work, not the receiving agent's; the receiving agent's own publish block,
// passed as keepPublish, is kept instead.
func CopiedSandboxBlock(src *AgentConfig, global AgentSandboxConfig, keepPublish *SandboxPublishConfig) *AgentSandboxOverride {
	out := &AgentSandboxOverride{}
	if src != nil && src.Sandbox != nil {
		out = cloneSandboxOverride(src.Sandbox)
	}
	out.Image = src.SandboxImage(global)
	out.Runtime = src.SandboxRuntime(global)
	out.Publish = nil
	if keepPublish != nil {
		p := *keepPublish
		p.Verify = append([]string(nil), keepPublish.Verify...)
		out.Publish = &p
	}
	on := true
	out.Enabled = &on
	return out
}

// cloneSandboxOverride deep-copies a sandbox block. Every field carries a
// JSON tag, so a round trip copies the nested maps and slices too.
func cloneSandboxOverride(in *AgentSandboxOverride) *AgentSandboxOverride {
	out := &AgentSandboxOverride{}
	if in == nil {
		return out
	}
	raw, err := json.Marshal(in)
	if err != nil {
		cp := *in
		return &cp
	}
	if err := json.Unmarshal(raw, out); err != nil {
		cp := *in
		return &cp
	}
	return out
}

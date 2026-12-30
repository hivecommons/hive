package agent

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/config"
)

// ClearModeOverrides clears Config.Mode for the NAMED agents so that
// DefaultAgentMode determines their mode from the ACMM level. Call it before
// SyncModeFiles when applying a pack, because a pack agent's Config.Mode may
// have been set by a previous level's pack and would otherwise override the
// new level's expected default.
//
// Scoped to a name list — the pack's roster — on purpose (#7503). The previous
// ClearAllModeOverrides wiped every agent in the process table, including
// agents no pack manages. Their Mode was never pack-seeded, so there is no
// stale pack value to clear: what got cleared was the OPERATOR's setting. On
// the projectbluefin spoke `reviewer` was `mode: ADVISORY` in every config
// layer and ran as ISSUES_AND_PRS, the L5 default — two rungs more authority
// than anything on disk granted it — because the startup pack apply cleared it
// here and SyncModeFiles then wrote the default. Names not in the process
// table are ignored.
func (m *Manager) ClearModeOverrides(names []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, name := range names {
		if agent, ok := m.agents[name]; ok {
			agent.Config.Mode = ""
		}
	}
}

// SyncModeFiles rewrites /tmp/.hive-mode-* for all running agents to reflect the given ACMM level.
func (m *Manager) SyncModeFiles(level int) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for name, agent := range m.agents {
		if agent.Paused {
			continue
		}
		mode := effectiveAgentMode(name, "", level)
		// converseConfigured is logged on both branches below so one grep by
		// agent name shows whether the capability came from config or fell
		// back to the default alongside the mode decision (#7503).
		converseConfigured := agent.Config.Converse != nil
		if modeStr := agent.Config.Mode; modeStr != "" {
			if parsed, ok := ParseAgentMode(modeStr); ok {
				m.logger.Info("SyncModeFiles: Config.Mode override",
					"agent", name, "level", level,
					"default", DefaultAgentMode(name, level).String(),
					"override", modeStr,
					"converse_configured", converseConfigured)
				mode = parsed
			}
		} else {
			// Log the fallback too, not only the override (#7503). Before this,
			// an agent whose configured mode had been dropped on the way to the
			// process table was indistinguishable from one that never set a
			// mode: the only signal was reading /tmp/.hive-mode-<agent> and
			// comparing by hand. One line saying "config said nothing, using
			// the level default" turns that into a grep. `overlay_file` names
			// the per-agent file when the entry came from one, so an operator
			// can check what it says against what is being used.
			m.logger.Info("SyncModeFiles: no Config.Mode, using level default",
				"agent", name, "level", level,
				"default", mode.String(),
				"converse_configured", converseConfigured,
				"overlay_file", agent.Config.SourceFile())
		}
		modeFile := filepath.Join(agentStateDir, ".hive-mode-"+name)
		if err := writeAgentStateFile(modeFile, []byte(mode.String())); err != nil {
			m.logger.Warn("SyncModeFiles: write failed", "file", modeFile, "error", err)
		}
		// The capability file rides the same sync (#4492). It is level-independent
		// today, but writing it here is what makes a `converse` change take effect
		// on the next reconcile instead of only at the next agent launch.
		caps := DefaultCapabilities(mode, level)
		if agent.Config.Converse != nil {
			caps.Converse = *agent.Config.Converse
		}
		m.writeAgentCapsFile(name, caps)
	}
}

// agentCapabilities returns the ORTHOGONAL capabilities for a given agent
// (#4492). Unlike agentMode there is no per-level default table: `converse` is
// opt-in everywhere, so an agent whose config says nothing gets the zero value
// and behaves exactly as it did before capabilities existed.
func (m *Manager) agentCapabilities(agent *AgentProcess) AgentCapabilities {
	caps := DefaultCapabilities(m.agentMode(agent), m.project.ACMMLevel)
	if agent.Config.Converse != nil {
		caps.Converse = *agent.Config.Converse
	}
	return caps
}

// writeAgentCapsFile persists the capability set the proxy reads on the request
// path. It is written for EVERY agent, including those with no capabilities, so
// a cleared `converse` actually revokes: leaving a stale file behind would keep
// granting the capability after the operator turned it off.
func (m *Manager) writeAgentCapsFile(name string, caps AgentCapabilities) {
	capsFile := filepath.Join(agentStateDir, ".hive-caps-"+name)
	if err := writeAgentStateFile(capsFile, []byte(caps.String())); err != nil {
		m.logger.Warn("caps file write failed", "file", capsFile, "error", err)
	}
}

// agentMode returns the GitHub interaction mode for a given agent at the current ACMM level.
// If the agent has an explicit Mode in its config (hive.yaml or pack YAML), that takes precedence.
// Otherwise, the default table by ACMM level is used.
func (m *Manager) agentMode(agent *AgentProcess) AgentMode {
	return effectiveAgentMode(agent.Name, agent.Config.Mode, m.project.ACMMLevel)
}

// effectiveAgentMode resolves the mode an agent runs in: a parseable explicit
// mode wins, otherwise the ACMM level default applies. Pack agents have
// Config.Mode cleared on purpose (ClearModeOverrides), so callers that only
// read the raw field miss their real mode. SyncModeFiles and the watchdog's
// advisory exemption share this so they cannot diverge.
func effectiveAgentMode(name, modeStr string, level int) AgentMode {
	if modeStr != "" {
		if parsed, ok := ParseAgentMode(modeStr); ok {
			return parsed
		}
	}
	return DefaultAgentMode(name, level)
}

// DefaultAgentMode returns the default mode for a given agent name and ACMM level,
// ignoring any hive.yaml override. Used by the dashboard to show "(default)" indicators.
// The table lives in the crux root package (crux.DefaultAgentMode).
func DefaultAgentMode(agentName string, level int) AgentMode {
	return crux.DefaultAgentMode(agentName, level)
}

// AuthorizePROpen enforces the policy for the hive-opens-PR watcher: an agent
// may open a PR (by dropping a request file) only if BOTH hold:
//
//  1. Forge-resistance — the request file's owning UID (fileUID) maps to the
//     agent it claims to be (via the uid-map). One agent cannot open a PR "as"
//     another, and a non-agent process (unknown UID) is refused. When per-agent
//     UIDs are not in play (fileUID <= 0, e.g. shared-dev-UID mode with no map),
//     ownership is unverifiable, so we fall back to the ACMM check alone rather
//     than hard-failing — the same posture the credential helper takes.
//  2. ACMM write-gate — the agent must be push-capable at the hive's current
//     ACMM level, i.e. exactly the CanPush() check that governs `gh pr create`.
//
// Returns nil to authorize, or an error describing the denial. This mirrors the
// direct PR path's policy so the request-file route grants no extra privilege.
func (m *Manager) AuthorizePROpen(agentName string, fileUID int) error {
	if strings.TrimSpace(agentName) == "" {
		return fmt.Errorf("no agent named in the request")
	}
	// Forge check: when we have a UID map and a real owning UID, the file owner
	// must BE this agent.
	if m.uidMap != nil && fileUID > 0 {
		owner := m.uidMap.LookupByUID(fileUID)
		if owner == "" {
			return fmt.Errorf("request file owned by unknown uid %d (not a registered agent)", fileUID)
		}
		if owner != agentName {
			return fmt.Errorf("request claims agent %q but file is owned by agent %q (uid %d)", agentName, owner, fileUID)
		}
	}
	// ACMM write-gate: resolve the agent and check CanPush.
	m.mu.RLock()
	agent := m.agents[agentName]
	m.mu.RUnlock()
	if agent == nil {
		return fmt.Errorf("unknown agent %q", agentName)
	}
	if !m.agentMode(agent).CanPush() {
		return fmt.Errorf("agent %q is not push-capable at this ACMM level (mode %s) — advisory agents may not open PRs",
			agentName, m.agentMode(agent).String())
	}
	return nil
}

// AuthorizePushBranch enforces the policy for the push-branch relay,
// mirroring AuthorizePROpen exactly: pushing a branch is the same write tier
// as opening a PR (the CanPush() ACMM gate that governs a direct `git push`),
// with the same file-UID forge-resistance. Returns nil to authorize, so the
// request-file route grants no extra privilege over the direct push it stands
// in for.
func (m *Manager) AuthorizePushBranch(agentName string, fileUID int) error {
	if strings.TrimSpace(agentName) == "" {
		return fmt.Errorf("no agent named in the request")
	}
	if m.uidMap != nil && fileUID > 0 {
		owner := m.uidMap.LookupByUID(fileUID)
		if owner == "" {
			return fmt.Errorf("request file owned by unknown uid %d (not a registered agent)", fileUID)
		}
		if owner != agentName {
			return fmt.Errorf("request claims agent %q but file is owned by agent %q (uid %d)", agentName, owner, fileUID)
		}
	}
	m.mu.RLock()
	agent := m.agents[agentName]
	m.mu.RUnlock()
	if agent == nil {
		return fmt.Errorf("unknown agent %q", agentName)
	}
	if !m.agentMode(agent).CanPush() {
		return fmt.Errorf("agent %q is not push-capable at this ACMM level (mode %s) — advisory agents may not push branches",
			agentName, m.agentMode(agent).String())
	}
	return nil
}

// AuthorizeIssueOpen enforces the policy for the issue-request watcher,
// mirroring AuthorizePROpen with the mode gates that govern the direct gh
// paths: "issue" requests need CanCreateIssues() (mode >= ISSUES_ONLY);
// "comment", "claim", "close", "label" and "request_review" requests need the
// same (commenting on, claiming, closing, labeling and requesting review on an
// issue or PR are all issue-writes under the same tier); "edit_pr" (a PR
// title/body edit) needs CanCreatePRs(), the tier of the direct PATCH. A
// "comment" is also admitted for an agent with the `converse` capability at
// any mode, as the proxy admits a direct comment POST and
// AuthorizeReviewRequest admits a review (#4492); converse only ever widens
// comments, so every other kind stays on the mode tier. The same UID
// forge-resistance applies: the request file's owner must BE the claimed
// agent. A nil manager or unknown agent is denied.
func (m *Manager) AuthorizeIssueOpen(agentName string, fileUID int, kind string) error {
	if strings.TrimSpace(agentName) == "" {
		return fmt.Errorf("no agent named in the request")
	}
	if m.uidMap != nil && fileUID > 0 {
		owner := m.uidMap.LookupByUID(fileUID)
		if owner == "" {
			return fmt.Errorf("request file owned by unknown uid %d (not a registered agent)", fileUID)
		}
		if owner != agentName {
			return fmt.Errorf("request claims agent %q but file is owned by agent %q (uid %d)", agentName, owner, fileUID)
		}
	}
	m.mu.RLock()
	agent := m.agents[agentName]
	m.mu.RUnlock()
	if agent == nil {
		return fmt.Errorf("unknown agent %q", agentName)
	}
	if kind == "comment" && m.agentCapabilities(agent).CanConverse() {
		return nil
	}
	if !m.agentMode(agent).CanCreateIssues() {
		return fmt.Errorf("agent %q may not create issues or comments at this ACMM level (mode %s)",
			agentName, m.agentMode(agent).String())
	}
	// Editing a PR's title or body is a PR write: the direct PATCH
	// /pulls/{n} needs ISSUES_AND_PRS at the proxy, and the relay never
	// widens the mode ladder (hivecommons/hive#19399).
	if kind == "edit_pr" && !m.agentMode(agent).CanCreatePRs() {
		return fmt.Errorf("agent %q may not edit pull requests at this ACMM level (mode %s)",
			agentName, m.agentMode(agent).String())
	}
	return nil
}

// SetRepoAutoMergeEnabledResolver installs the live per-repo auto-merge switch
// used by AuthorizeMerge. Passing nil restores the default-on behavior.
func (m *Manager) SetRepoAutoMergeEnabledResolver(fn func(repo string) bool) {
	if m == nil {
		return
	}
	if fn == nil {
		m.repoAutoMergeEnabled.Store(nil)
		return
	}
	m.repoAutoMergeEnabled.Store(&fn)
}

func (m *Manager) repoAutoMergeAllowed(repo string) bool {
	if m == nil {
		return true
	}
	fnp := m.repoAutoMergeEnabled.Load()
	if fnp == nil || *fnp == nil {
		return true
	}
	return (*fnp)(repo)
}

// AuthorizeMerge enforces the policy for the hive-merges-PR watcher, mirroring
// AuthorizePROpen but with the stricter CanMerge() gate: the request's agent
// must own the request file (forge-resistance) AND be merge-capable at the
// hive's current ACMM level (ModeIssuesPRsMerge). This keeps the file-based
// merge relay under the exact same authority as a direct merge would require —
// an issues/PRs agent that can open PRs still cannot merge them unless its mode
// grants merge. A nil manager or unknown agent is denied.
func (m *Manager) AuthorizeMerge(agentName string, fileUID int, repo string) error {
	if strings.TrimSpace(agentName) == "" {
		return fmt.Errorf("no agent named in the request")
	}
	// Forge check: when we have a UID map and a real owning UID, the file owner
	// must BE this agent.
	if m.uidMap != nil && fileUID > 0 {
		owner := m.uidMap.LookupByUID(fileUID)
		if owner == "" {
			return fmt.Errorf("request file owned by unknown uid %d (not a registered agent)", fileUID)
		}
		if owner != agentName {
			return fmt.Errorf("request claims agent %q but file is owned by agent %q (uid %d)", agentName, owner, fileUID)
		}
	}
	// ACMM merge-gate: resolve the agent and check CanMerge.
	m.mu.RLock()
	agent := m.agents[agentName]
	m.mu.RUnlock()
	if agent == nil {
		return fmt.Errorf("unknown agent %q", agentName)
	}
	if !m.agentMode(agent).CanMerge() {
		return fmt.Errorf("agent %q is not merge-capable at this ACMM level (mode %s) — only ISSUES_PRS_MERGE agents may merge PRs",
			agentName, m.agentMode(agent).String())
	}
	if !m.repoAutoMergeAllowed(repo) {
		return fmt.Errorf("auto-merge is disabled for repository %s (project.repo_policies[].auto_merge=false, or the repository's level in force is below ACMM L6)", repo)
	}
	return nil
}

// AgentCapabilities reports whether the named agent is ABLE — at the hive's
// current ACMM level and the agent's effective mode — to create issues, open
// PRs, and merge PRs. These are the EXACT gates AuthorizePROpen (CanPush) and
// AuthorizeMerge (CanMerge) enforce, so a hub capability badge derived from
// these can never claim a capability the merge/PR relay would actually refuse.
// ok=false when the agent is unknown to the manager (the caller then reports
// "unknown", not a false negative). Read-only under RLock.
func (m *Manager) AgentCapabilities(agentName string) (canOpenIssue, canOpenPR, canMerge, ok bool) {
	m.mu.RLock()
	agent, exists := m.agents[agentName]
	m.mu.RUnlock()
	if !exists || agent == nil {
		return false, false, false, false
	}
	mode := m.agentMode(agent)
	return mode.CanCreateIssues(), mode.CanPush(), mode.CanMerge(), true
}

// EffectiveBackend reports the named agent's effective backend, honoring any
// runtime BackendOverride (see effectiveBackend). ok=false when the agent is
// unknown. Read-only under RLock — a small exported wrapper so callers outside
// the package (the heartbeat builder) need not reach into unexported state.
func (m *Manager) EffectiveBackend(agentName string) (backend string, ok bool) {
	m.mu.RLock()
	agent, exists := m.agents[agentName]
	m.mu.RUnlock()
	if !exists || agent == nil {
		return "", false
	}
	return effectiveBackend(agent), true
}

// InvocationMetadata reports the effective backend, model, and reasoning effort
// the hive invokes for the named agent, accounting for runtime overrides — the
// launch-time truth the invocation-attribution trail records (see pkg/github/attribution
// .go). ok=false when the agent is unknown to the manager (the caller then
// falls back to static config). Read-only under RLock; called from the
// PR-request watcher goroutine, never from the launch path.
func (m *Manager) InvocationMetadata(agentName string) (backend, model, effort string, ok bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	agent, exists := m.agents[agentName]
	if !exists {
		return "", "", "", false
	}
	backend = effectiveBackend(agent)
	model = agent.Config.Model
	if agent.ModelOverride != "" {
		model = agent.ModelOverride
	}
	return backend, model, ResolveReasoningEffort(backend, model, configuredLaunchEffort(agent, backend)), true
}

// configuredLaunchEffort is the configured reasoning effort the launch path
// hands backend, the agent's effective backend. A Copilot effort is per-model
// and validated at set time only against a copilot agent's own model, so when
// a BackendOverride moves an agent configured for another backend onto
// copilot, that backend's effort (claude's xhigh, say) is dropped rather than
// passed as --reasoning-effort to a model that may not offer it
// (hivecommons/hive#23087).
func configuredLaunchEffort(agent *AgentProcess, backend string) string {
	if backend == config.CopilotBackend && agent.Config.Backend != config.CopilotBackend {
		return ""
	}
	return agent.Config.ReasoningEffort
}

// ResolveReasoningEffort is config.ResolveReasoningEffort: the effort the
// launch path actually passes for a backend/model pair, shared with
// InvocationMetadata above and cmd/hive's config-only fallback so the
// attribution trail never disagrees with the launch.
func ResolveReasoningEffort(backend, model, configured string) string {
	return config.ResolveReasoningEffort(backend, model, configured)
}

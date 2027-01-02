package config

import (
	"fmt"

	"github.com/hivecommons/hive/crux/skillreg"

	"bufio"
	"context"
	"log/slog"
	"os"
	"reflect"
	"strconv"
	"strings"

	cruxconfig "github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/pkg/resolve"
	"gopkg.in/yaml.v3"
)

// ApplyAgentSpecRepoScopes refreshes config-visible repo scopes from BYO agent
// specs. Runtime enforcement reads Config.Agents, not AgentProcess.Config, so a
// spec-owned repos: list has to be copied here during config load/reload.
//
// Operator-owned scopes win: if the dashboard or hand-edited config marks
// repos_owner: operator, that explicit operator choice is preserved instead of
// being replaced by the spec. Otherwise the spec is authoritative, including an
// omitted repos: key, which means hive-wide.
func (c *Config) ApplyAgentSpecRepoScopes() error {
	if c == nil {
		return nil
	}
	for name, agent := range c.Agents {
		if agent.AgentSpec == "" || agent.ReposOwner == FieldOwnerOperator {
			continue
		}
		spec, err := skillreg.LoadAgentSpec(agent.AgentSpec)
		if err != nil {
			return fmt.Errorf("agent %s: %w", name, err)
		}
		repos := skillreg.SpecRepos(spec)
		agentReposMu.Lock()
		agent.Repos = append([]string(nil), repos...)
		agent.ReposOwner = FieldOwnerSpec
		c.Agents[name] = agent
		agentReposMu.Unlock()
	}
	return nil
}

// Load reads hive.yaml, then applies config.env overrides if present.
// Precedence: hive.yaml < config.env < explicit env vars (via ${} interpolation).
func Load(path string) (*Config, error) {
	return LoadWithOverrides(path, "")
}

func LoadForHub(path string) (*Config, error) {
	return loadWithOverrides(path, "", ValidateOptions{RequireAgents: false})
}

// LoadWithOverrides reads hive.yaml and applies a config.env override file.
// If envPath is empty, it looks for config.env next to hive.yaml, then at
// /etc/hive/config.env. Pass "-" to skip config.env entirely.
func LoadWithOverrides(path, envPath string) (*Config, error) {
	return loadWithOverrides(path, envPath, ValidateOptions{RequireAgents: true})
}

func loadWithOverrides(path, envPath string, validateOpts ValidateOptions) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config %s: %w", path, err)
	}

	expanded := expandEnvVars(string(data))

	var cfg Config
	if err := yaml.Unmarshal([]byte(expanded), &cfg); err != nil {
		return nil, fmt.Errorf("parsing config %s: %w", path, err)
	}
	if err := cfg.openPersistedSecrets(); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}

	if envPath != "-" {
		if envPath == "" {
			envPath = findConfigEnv(path)
		}
		if envPath != "" {
			if err := cfg.applyConfigEnv(envPath); err != nil {
				return nil, fmt.Errorf("applying config.env %s: %w", envPath, err)
			}
		}
	}

	cfg.SourcePath = path
	cfg.recordLayerSum(path, sumBytes(data))
	cfg.applyBootstrapEnv()
	cfg.applyDefaults()

	// Merge per-agent overlay files from the agents directory.
	if cfg.Data.AgentsDir != "" {
		overlays, err := LoadAgentOverrides(cfg.Data.AgentsDir)
		if err != nil {
			return nil, fmt.Errorf("loading agent overlays: %w", err)
		}
		overlays = cfg.RejectInvalidAgentOverlays(overlays)
		cfg.MergeAgentOverrides(overlays)
		// Re-apply defaults for overlay agents.
		for name, o := range overlays {
			cfg.ApplyAgentDefaults(name)
			if o.Paused {
				cfg.recordAgentFilePause(name)
			}
		}
	}

	// A rejected overlay above "fell back to base config" — which is no help
	// when the base entry carries the same stale launch_cmd. Drop it here
	// rather than let validation exit the process.
	cfg.DegradeContradictingLaunchCmds()
	cfg.dropReservedAgents()
	// A claude or copilot agent carrying the other CLI's spelling of its
	// Claude model id is rejected by its CLI; rewrite it.
	cfg.NormalizeModelIDConventions()

	if err := cfg.ApplyAgentSpecRepoScopes(); err != nil {
		return nil, fmt.Errorf("applying agent spec repo scopes: %w", err)
	}

	if err := cfg.ExpandAgentReplicas(); err != nil {
		return nil, fmt.Errorf("expanding agent replicas: %w", err)
	}
	cfg.CompileModePolicies()
	if cfg.PinWorkflowEnabled() {
		slog.Warn("[config] workflow.enabled is not set and repositories are bound: it is pinned to false, the emergency stop, as it ran before; turn it on from Settings → Workflows", "bindings", len(cfg.Project.WorkflowBindings))
	}

	if err := cfg.ValidateWithOptions(validateOpts); err != nil {
		return nil, fmt.Errorf("validating config: %w", err)
	}

	return &cfg, nil
}

// LoadWithDashboardOverlay loads the config from path, then — in Kubernetes
// mode — re-applies the dashboard overlay's agent configs on top, mirroring
// the entrypoint's boot-time seed+overlay merge.
//
// Why this exists: the ConfigMap seed at path carries only provision-time
// agent fields. Runtime reconciliation (ApplyPack raising a hive's ACMM level
// updates kick_template/mode/model) is persisted to the dashboard overlay, NOT
// the seed. The entrypoint merges the overlay over the seed once at boot, but a
// live ConfigMap remount rewrites the seed back to its stale values and fires
// the config watcher. If the watcher reloaded the raw seed it would silently
// revert every reconciled agent field (observed: a hive raised to L5 dropped
// its scanner back to the L2/L3 advisory template at runtime). Applying the
// overlay here keeps the reload consistent with boot.
func LoadWithDashboardOverlay(path string) (*Config, error) {
	return loadWithDashboardOverlay(path, ValidateOptions{RequireAgents: true})
}

func LoadWithDashboardOverlayForHub(path string) (*Config, error) {
	return loadWithDashboardOverlay(path, ValidateOptions{RequireAgents: false})
}

func loadWithDashboardOverlay(path string, validateOpts ValidateOptions) (*Config, error) {
	cfg, err := loadWithOverrides(path, "", validateOpts)
	if err != nil {
		return nil, err
	}
	if !IsKubernetesPod() {
		return cfg, nil
	}
	data, err := os.ReadFile(DashboardOverlayFile)
	if err != nil {
		// No overlay (or unreadable) — the seed is authoritative, as at boot.
		return cfg, nil
	}
	// The overlay's agents and blocks win over the config file below, so a
	// hand edit to it must be protected from the next save the same way as
	// an edit to the config file (hivecommons/hive#19561).
	overlayFileSum := sumBytes(data)
	cfg.recordLayerSum(DashboardOverlayFile, overlayFileSum)
	// Decoded key by key (#19740): a block that is unknown or does not parse
	// is logged and kept for the next save instead of costing the whole
	// overlay. A file that is not YAML at all falls back to the seed, as
	// before, but is no longer overwritten by the next save.
	// The config file as loadWithOverrides read it: the overlay is expanded
	// with its resolver policy and compared against it. A read failure here
	// (the file vanished since) leaves nothing to compare, so nothing is
	// carried generically on this load.
	primaryData, perr := os.ReadFile(path)
	if perr != nil {
		primaryData = nil
	}
	decoded, derr := decodeDashboardOverlay(data, primaryData)
	if derr != nil {
		logOverlayOnce("file", data, slog.LevelWarn, "[config] WARNING: dashboard overlay %s is not valid YAML (%v); none of it is loaded, and saves leave the file as it is until it is fixed", DashboardOverlayFile, derr)
		cfg.overlayCarry = &overlayCarryState{keepWhole: &overlayFileSum}
		return cfg, nil // malformed overlay: fall back to seed, don't fail the reload
	}
	cfg.overlayCarry = decoded.carry
	overlay := decoded.cfg
	// Tombstones live in the dashboard overlay because that is the only agent
	// source the dashboard can write. Adopt them BEFORE the fullness guard below
	// so a short/empty overlay (one that has no agents yet, or only carries the
	// removed_agents list) still yields the tombstone. Previously this ran AFTER
	// the guard, so on a reload the guard's early return dropped RemovedAgents to
	// empty; the ~2-min saver then rewrote every layer tombstone-free and the
	// deleted agents reappeared on an interval (#2439). Merge already skips and
	// prunes tombstoned agents, so adopting them early is safe even when we bail.
	if !overlay.OTel.IsZero() {
		cfg.OTel = overlay.OTel
		cfg.Tracing = overlay.OTel
	} else if !overlay.Tracing.IsZero() {
		cfg.Tracing = overlay.Tracing
		cfg.OTel = mergeOTelOverride(cfg.OTel, overlay.Tracing)
	}
	// Governor work source: the dashboard's PUT /api/config/governor/work-source
	// writes the whole config to the overlay, but the reload only adopted
	// OTel/Tracing, RemovedAgents and Agents from it — so a work source set
	// from the dashboard was lost on every pod restart and GET returned
	// type "" again. Adopt it here, BEFORE the fullness guard, so a short
	// overlay (no agents yet) still carries it. The whole block is copied so
	// per-adapter settings (teams, hold labels, assigned_only, …) survive with
	// the type. Nothing here touches overlay.Variables — see the security
	// invariant at the end of this function.
	if !overlay.Governor.WorkSource.IsZero() {
		cfg.Governor.WorkSource = overlay.Governor.WorkSource
	}
	// An explicit empty debounce turns it off; an older overlay without
	// the key must leave the seed value alone.
	if decoded.stageLabelDebouncePresent || overlay.Governor.Labels.Stage.Debounce != "" {
		cfg.Governor.Labels.Stage.Debounce = overlay.Governor.Labels.Stage.Debounce
	}
	// Operator-owned governor cadences (#5632): PUT /api/config/agent/{name}/
	// cadences persists to the overlay, but this reload used to rebuild
	// Governor.Modes from the seed alone — so a ConfigMap remount dropped both
	// the operator's cadence AND its ownership marker from memory, and the next
	// pack apply saw nothing to respect. Adopt them BEFORE the fullness guard,
	// like WorkSource, so a short overlay still carries them.
	adoptOperatorCadenceOverrides(cfg, &overlay)
	// Review gate and agent sandbox (#18804): the dashboard saves both into
	// the overlay (the Config marshals whole), but this reload used to rebuild
	// them from the seed alone, so a reload that starts from the seed (the
	// read-only ConfigMap mount on a first boot or reprovision, config-check,
	// a watcher reload of the seed path) silently dropped
	// review.combined_perspectives, review.require_labels,
	// review.perspectives_source and agent_sandbox.image/job.*, the same shape
	// as #5632 and the work source. Adopt each block whole when the overlay
	// carries it, BEFORE the fullness guard so a short overlay still wins; an
	// overlay that says nothing leaves the seed's block untouched. This is the
	// same overlay-wins rule the entrypoint's boot merge applies to every
	// block. Variables stays seed-only (see the invariant below).
	//
	// The review block follows the who-edited-last rule the generic carry
	// got in #20066/#20069 (#29504 gap 3): the overlay's block is adopted
	// only while the config file still holds the content the overlay's
	// header recorded. An operator's edit of the config file (the runtime
	// config, the file PersistedConfigPath names as the one to edit) after
	// the last save used to be silently reverted here — the overlay's older
	// review block replaced the edited one whole, and the next persist wrote
	// the reverted block back to disk. That is how
	// review.reviewers.autoscale.max stayed 1 through the 2027-01-01 outage
	// while the scanner lane's top-level block (a generic-carry block, which
	// already respected the rule) kept the same edit: the reviewer lane
	// could not scale past at-max while the review queue built to 30 items.
	if !reflect.DeepEqual(overlay.Review, ReviewConfig{}) {
		if primaryData != nil && !overlayReconciledWith(decoded, primaryData) {
			// The config file changed after the overlay was saved (or the
			// overlay predates the header), so it holds the latest edit of
			// the review block; the next save writes it to the overlay.
			content, _ := yaml.Marshal(overlay.Review)
			logOverlayOnce("older:review", content, slog.LevelInfo,
				"[config] dashboard overlay %s block \"review\" differs from %s, which changed after the overlay was saved (or the overlay has no hive-overlay-base line); keeping the config file's review block, and the next save writes it to the overlay",
				DashboardOverlayFile, path)
		} else {
			cfg.Review = overlay.Review
			// The overlay carries the operator's saved review block, so re-apply
			// the implications the seed got in applyDefaults; otherwise an overlay
			// that keeps require_approval true with fan_out false (or an enforcing
			// gate with review off) would skip them for the whole process
			// (hivecommons/hive#22933, #23201).
			cfg.ImplyReviewFanOut()
			cfg.ImplyReviewDispatchForEnforcingGate()
		}
	}
	if !reflect.DeepEqual(overlay.AgentSandbox, cruxconfig.AgentSandboxConfig{}) {
		cfg.AgentSandbox = overlay.AgentSandbox
	}
	// Per-repo open-PRs modes: Settings → Repos saves them into the
	// overlay, so a reload from the seed must carry them (same shape as
	// #18804 and #19740). Only the open_prs field of each repo policy is
	// adopted; BEFORE the fullness guard so a short overlay still wins.
	adoptOverlayRepoOpenPRs(cfg, &overlay)
	// Every other block (ask, chat, customers, …): carried generically so a
	// hand edit or a dashboard save to any block survives the reload and the
	// next persist (#19740). BEFORE the fullness guard, like the blocks
	// above. Env and config.env overrides are re-applied afterwards so they
	// still win over an adopted block, as they win over the config file.
	if primaryData != nil && adoptOverlayBlocksGeneric(cfg, path, primaryData, decoded, validateOpts) {
		// Adopted blocks replace the loaded ones whole; fill their defaults
		// the way the load filled the config file's.
		cfg.applyDefaults()
		if envPath := findConfigEnv(path); envPath != "" {
			if err := cfg.applyConfigEnv(envPath); err != nil {
				return nil, fmt.Errorf("applying config.env %s: %w", envPath, err)
			}
		}
		cfg.applyBootstrapEnv()
		// An adopted workflow block replaces the pinned one whole.
		cfg.PinWorkflowEnabled()
	}
	if len(overlay.RemovedAgents) > 0 {
		cfg.RemovedAgents = overlay.RemovedAgents
		cfg.PruneRemovedAgents()
		// Observability (#2439): this runs on boot AND on every ~2-min config reload,
		// so keep it at DEBUG. It confirms the reload adopted the overlay's tombstones
		// BEFORE the fullness guard below — the exact ordering whose absence let the
		// deleted agents reappear on an interval.
		slog.Default().Debug("reload: adopted removed-agents from overlay",
			"hive_id", cfg.HiveID,
			"count", len(cfg.RemovedAgents),
			"agents", cfg.RemovedAgents,
		)
	}
	// Adopt only pause state, not the overlay's watched repositories. A full
	// saved overlay without paused_repos represents an empty list (the last
	// repo was resumed); a partial overlay must set the field explicitly.
	if primaryData != nil && overlayReconciledWith(decoded, primaryData) &&
		strings.EqualFold(cfg.Project.Org, overlay.Project.Org) &&
		(overlay.Project.PausedRepos != nil || len(overlay.Agents) > 0) {
		cfg.Project.PausedRepos = overlay.Project.PausedRepos
	}
	// Guard: the overlay must look like a full hive config (same check the
	// entrypoint and validateSaveGuard apply) before we trust its agents.
	if overlay.Project.Org == "" || len(overlay.Agents) == 0 {
		return cfg, cfg.validateAfterDashboardOverlay()
	}
	// Overlay agents win — they carry the reconciled pack-behavior fields.
	//
	// `converse` is not one of those fields, and a dashboard entry that is
	// SILENT on it must not revoke it (#7503). Converse is a pointer precisely
	// so "unset" and "explicitly false" stay distinguishable across this
	// overlay; no pack seeds it, and the dashboard API writes it to BOTH this
	// overlay and the per-agent file, so an explicit value here is always a
	// real decision. A nil here means the dashboard never had an opinion —
	// yet MergeAgentOverrides replaces the whole entry, so the per-agent
	// file's `converse: true` (the documented layer for agent fields, and the
	// one that outranks this overlay) was dropped on every boot and reload.
	// Carry the lower layer's value forward when, and only when, the overlay
	// says nothing; an explicit false still wins.
	//
	// headless_turns (#19902) has the same shape: no pack seeds it, and the
	// dashboard's General section writes it to this overlay, the config file
	// and the per-agent file together. A hand edit to the config file's
	// agents.<name> block was dropped on every boot because the overlay's
	// older entry for the agent, silent on the key, replaced it whole. It is a
	// pointer for the same reason as converse: an overlay `false` (the
	// dashboard's off) must beat a seed `true` the dashboard cannot rewrite,
	// so only a nil overlay value takes the lower layer's.
	//
	// max_context_tokens and auto_compact_window_tokens (#19913) are ints, so
	// "unset" is 0: a non-zero lower-layer value is carried only when the
	// overlay entry is silent (0). An overlay value always wins.
	for name, oa := range overlay.Agents {
		base, ok := cfg.Agents[name]
		if !ok {
			continue
		}
		changed := false
		if oa.Converse == nil && base.Converse != nil {
			oa.Converse = base.Converse
			changed = true
		}
		if oa.HeadlessTurns == nil && base.HeadlessTurns != nil {
			oa.HeadlessTurns = base.HeadlessTurns
			changed = true
		}
		if oa.MaxContextTokens == 0 && base.MaxContextTokens > 0 {
			oa.MaxContextTokens = base.MaxContextTokens
			changed = true
		}
		if oa.AutoCompactWindowTokens == 0 && base.AutoCompactWindowTokens > 0 {
			oa.AutoCompactWindowTokens = base.AutoCompactWindowTokens
			changed = true
		}
		if changed {
			overlay.Agents[name] = oa
		}
	}
	agents := cfg.RejectInvalidAgentOverlays(overlay.Agents)
	cfg.MergeAgentOverrides(agents)
	for name := range agents {
		cfg.ApplyAgentDefaults(name)
	}
	// Per-agent files (/data/agent-configs/<name>.yaml) are the higher layer
	// (config-layering.md), but the whole-entry replacement above buried them
	// under the overlay's older copy of the same agent, so an operator's
	// `paused: true` or `sandbox:` block in the agent file never took effect
	// while the overlay and runtime config still said otherwise (#18804). Carry
	// those operator-owned fields forward from the file, and `headless_turns`
	// with them (#19902), which was missing from this list so the documented
	// per-agent file never switched an agent on a Kubernetes spoke. Not the
	// whole entry: an explicit overlay `converse: false` deliberately beats
	// the file (#7503), and pack-reconciled fields live in the overlay.
	// `paused: false` in a file is indistinguishable from unset, so only a
	// pause is carried; a resume clears the file's pause through
	// SetAgentPausedAndSave (#20628: before that, a dashboard resume wrote
	// only hive.yaml and the overlay, so the file re-paused the agent on
	// every restart and the owner saw it "pause itself"). `headless_turns` is a pointer, so the file's explicit value,
	// true or false, is carried and an absent key leaves the overlay's.
	// `max_context_tokens` and `auto_compact_window_tokens` (#19913) are
	// carried the same way when the file sets them (non-zero), so a gateway
	// that reports no window can be given one in the documented agent file;
	// a compaction window the validator would reject is not carried.
	if cfg.Data.AgentsDir != "" {
		if files, ferr := LoadAgentOverrides(cfg.Data.AgentsDir); ferr == nil {
			for name, fa := range files {
				a, ok := cfg.Agents[name]
				if !ok || cfg.IsAgentRemoved(name) {
					continue
				}
				if fa.Paused {
					a.Paused = true
					a.PauseOwner = fa.PauseOwner
					cfg.recordAgentFilePause(name)
				}
				if fa.Sandbox != nil {
					// RejectInvalidAgentOverlays dropped a file whose sandbox
					// block breaks the Quorum pod gate; carrying the block
					// here would bring it back (#27251).
					next := a
					next.Sandbox = fa.Sandbox
					if err := cfg.ValidateQuorumPodAgent(name, next); err != nil {
						slog.Default().Error("config: per-agent file's sandbox block is not applied; the agent keeps its current sandbox settings",
							"hive_id", cfg.HiveID,
							"agent", name,
							"file", fa.SourceFile(),
							"error", err.Error(),
						)
					} else {
						a.Sandbox = fa.Sandbox
					}
				}
				if fa.HeadlessTurns != nil {
					a.HeadlessTurns = fa.HeadlessTurns
				}
				if fa.MaxContextTokens > 0 {
					a.MaxContextTokens = fa.MaxContextTokens
				}
				if fa.AutoCompactWindowTokens > 0 && ValidateAutoCompactWindowTokens(fa.AutoCompactWindowTokens) == nil {
					a.AutoCompactWindowTokens = fa.AutoCompactWindowTokens
				}
				cfg.Agents[name] = a
			}
		}
	}
	if err := cfg.ApplyAgentSpecRepoScopes(); err != nil {
		return cfg, err
	}
	if err := cfg.ExpandAgentReplicas(); err != nil {
		return cfg, err
	}
	cfg.CompileModePolicies()
	// Security invariant: cfg.Variables (resolver defs + the exec/http trust
	// policy) comes ONLY from the seed loaded above — the overlay's Variables
	// block is intentionally NOT merged. The dashboard overlay is user-writable,
	// so honoring its resolver policy would let a compromised overlay enable
	// script/http execution. Keep this true if overlay merging is ever expanded.
	return cfg, cfg.validateAfterDashboardOverlay()
}

// validateAfterDashboardOverlay re-checks what the overlay can change after
// loadWithOverrides validated the seed. The Quorum pod gate (#27251) is judged
// again as a whole because the overlay's agent_sandbox block is adopted without
// a check of its own and decides the sandbox of every agent, seed agents
// included.
func (c *Config) validateAfterDashboardOverlay() error {
	if err := c.ValidateQuorumPodGate(); err != nil {
		return fmt.Errorf("validating config with dashboard overlay %s applied: %w", DashboardOverlayFile, err)
	}
	return c.validateJobAffinities()
}

// adoptOperatorCadenceOverrides re-applies the dashboard overlay's
// OPERATOR-OWNED governor cadences (and their ownership markers) on top of the
// seed's governor config. Only entries the overlay marks FieldOwnerOperator
// are copied — pack-seeded cadences keep following the seed, so this cannot
// carry a stale pack value forward. Nothing here touches overlay.Variables or
// any other security-sensitive block (see the invariant at the end of
// LoadWithDashboardOverlay).
func adoptOperatorCadenceOverrides(cfg *Config, overlay *Config) {
	for modeName, owners := range overlay.Governor.CadenceOwners {
		overlayMode, hasMode := overlay.Governor.Modes[modeName]
		if !hasMode {
			continue
		}
		for agentName, owner := range owners {
			if owner != FieldOwnerOperator {
				continue
			}
			cadence, hasCadence := overlayMode.Cadences[agentName]
			if !hasCadence {
				continue
			}
			if cfg.Governor.Modes == nil {
				cfg.Governor.Modes = make(map[string]ModeConfig)
			}
			mode := cfg.Governor.Modes[modeName]
			if mode.Cadences == nil {
				mode.Cadences = make(map[string]Cadence)
			}
			mode.Cadences[agentName] = cadence
			// The seed's compile pass may already have expanded the policies
			// shorthand over this agent. Forget that, or the recompile below
			// would see an operator value equal to the compiled one and put
			// the replaced pack value back.
			mode.ReleaseCompiledCadence(agentName)
			cfg.Governor.Modes[modeName] = mode
			cfg.Governor.ClaimCadenceOwnership(modeName, agentName)
		}
	}
}

// findConfigEnv returns the path to a config.env file, or "" if none found.
func findConfigEnv(yamlPath string) string {
	candidates := []string{
		strings.TrimSuffix(yamlPath, "hive.yaml") + "config.env",
		"/etc/hive/config.env",
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return ""
}

// ParseEnvFile reads a flat KEY=VALUE file (# comments, blank lines skipped).
func ParseEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only fd; nothing to lose on close error

	result := make(map[string]string)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		val = strings.Trim(val, `"'`)
		result[key] = val
	}
	return result, scanner.Err()
}

// applyConfigEnv merges flat KEY=VALUE overrides into the loaded config.
func (c *Config) applyConfigEnv(path string) error {
	env, err := ParseEnvFile(path)
	if err != nil {
		return err
	}

	if v, ok := env["PROJECT_ORG"]; ok {
		c.Project.Org = v
	}
	if v, ok := env["PROJECT_NAME"]; ok {
		c.Project.Name = v
	}
	if v, ok := env["PROJECT_REPOS"]; ok {
		c.Project.Repos = strings.Fields(v)
	}
	if v, ok := env["PROJECT_AI_AUTHOR"]; ok {
		c.Project.AIAuthor = v
	}
	if v, ok := env["PROJECT_PRIMARY_REPO"]; ok {
		c.Project.PrimaryRepo = v
	}
	if v, ok := env["PROJECT_OPEN_PRS"]; ok {
		b := v == "true" || v == "1" || v == "yes"
		c.Project.OpenPRs = &b
	}
	if v, ok := env["AGENTS_ENABLED"]; ok {
		for _, name := range strings.Fields(v) {
			if agent, exists := c.Agents[name]; exists {
				agent.Enabled = true
				c.Agents[name] = agent
			}
		}
	}
	if v, ok := env["DASHBOARD_PORT"]; ok {
		var port int
		if _, err := fmt.Sscanf(v, "%d", &port); err == nil && port > 0 {
			c.Dashboard.Port = port
		}
	}
	// Trim like readDashboardAuthTokenFile: a token with a trailing newline
	// (a Secret built from `echo token | base64`, a heredoc) is an invalid
	// HTTP header value, so every X-Hive-Internal request fails (#22450).
	if v, ok := env["DASHBOARD_AUTH_TOKEN"]; ok {
		c.Dashboard.AuthToken = strings.TrimSpace(v)
	}
	if c.Dashboard.AuthToken == "" {
		if v, ok := env["HIVE_DASHBOARD_TOKEN"]; ok {
			c.Dashboard.AuthToken = strings.TrimSpace(v)
		}
	}
	if c.Dashboard.AuthToken == "" {
		c.Dashboard.AuthToken = readDashboardAuthTokenFile()
	}

	return nil
}

func (c *Config) applyBootstrapEnv() {
	if repo := os.Getenv("HIVE_REPO"); repo != "" {
		parts := strings.SplitN(repo, "/", 2)
		if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
			if c.Project.Org == "" {
				c.Project.Org = parts[0]
			}
			if len(c.Project.Repos) == 0 {
				c.Project.Repos = []string{parts[1]}
			}
			if c.Project.PrimaryRepo == "" {
				c.Project.PrimaryRepo = parts[1]
			}
		}
	}
	// K8s deployments pass the auth token as an OS env var from a Secret.
	// applyConfigEnv only reads file-based config.env, so without this
	// the token is silently ignored and the dashboard is unauthenticated.
	// Every source is trimmed like the token file: a Secret value or a
	// hive.yaml block scalar often ends in a newline, which net/http rejects
	// as an X-Hive-Internal header value, so the chat service's dashboard
	// SSE stream and commands failed on every attempt (#22450).
	c.Dashboard.AuthToken = strings.TrimSpace(c.Dashboard.AuthToken)
	if c.Dashboard.AuthToken == "" {
		c.Dashboard.AuthToken = strings.TrimSpace(os.Getenv("DASHBOARD_AUTH_TOKEN"))
	}
	if c.Dashboard.AuthToken == "" {
		c.Dashboard.AuthToken = strings.TrimSpace(os.Getenv("HIVE_DASHBOARD_TOKEN"))
	}
	if c.Dashboard.AuthToken == "" {
		c.Dashboard.AuthToken = readDashboardAuthTokenFile()
	}
	// SINGLE SOURCE OF TRUTH for a hosted spoke's dashboard token.
	//
	// The per-hive token lives ONLY in the `hive-secrets` k8s Secret, which the
	// deployment projects as DASHBOARD_AUTH_TOKEN and, on older manifests, as
	// the mounted /secrets/dashboard-token file. A static dashboard.auth_token
	// in hive.yaml (a legacy/hand-seeded seed, or a value the dashboard saved
	// before rotation) must NEVER win over it: the token is compared byte for
	// byte with the proof the hub proxies (X-Hive-Proxy-Auth, read from the same
	// Secret), so a stale config value produced the user-visible "Signed in, but
	// this hive could not verify the hub ... invalid proxy proof header" on
	// spokes whose Secret had been rotated or seeded with a shared template
	// token while hive.yaml kept the old one.
	//
	// Overriding here — rather than adjusting the fallback order above — is
	// deliberate: this runs both at boot and again after the PVC overlay is
	// merged (loadWithDashboardOverlay), so it also heals a static token already
	// persisted in /data/hive.yaml.runtime with no operator step. Rotation is
	// then a Secret-only operation: restart (or wait for the rollout) and the
	// spoke picks up the new value. Only the k8s Secret sources are authoritative;
	// HIVE_DASHBOARD_TOKEN is a non-hosted convention and keeps its existing
	// precedence.
	if secret := dashboardTokenFromSecret(); secret != "" {
		c.Dashboard.AuthToken = secret
	}
	// K8s-provisioned spokes receive their per-hive authorized GitHub users as a
	// comma-separated env var (owner first). This is what lets a direct-route
	// spoke reject unauthorized device-flow logins without the hub proxy.
	if len(c.Dashboard.AuthorizedUsers) == 0 {
		if v := os.Getenv("HIVE_AUTHORIZED_USERS"); v != "" {
			c.Dashboard.AuthorizedUsers = parseAuthorizedUsers(v)
		}
	}
	if v := strings.TrimSpace(os.Getenv(DiscordRFCChannelIDEnvVar)); v != "" {
		if c.Notifications.Discord == nil {
			c.Notifications.Discord = &DiscordConfig{}
		}
		c.Notifications.Discord.RFCChannelID = v
	}
	if v := os.Getenv("HIVE_SELF_AUTHORIZATION_HOLD"); strings.TrimSpace(v) != "" {
		if b, err := strconv.ParseBool(strings.TrimSpace(v)); err == nil {
			c.GitHub.SelfAuthorizationHold = &b
			c.GitHub.selfAuthorizationHoldEnvOverride = &b
		}
	}
	if v := os.Getenv("HIVE_REPORTER_TRUST_HOLD"); strings.TrimSpace(v) != "" {
		if b, err := strconv.ParseBool(strings.TrimSpace(v)); err == nil {
			c.GitHub.ReporterTrustHold = &b
			c.GitHub.reporterTrustHoldEnvOverride = &b
		}
	}
	if v := strings.TrimSpace(os.Getenv(ContributeSkipLabelsEnvVar)); v != "" {
		c.Hub.ContributeSkipLabels = parseContributeSkipLabels(v)
	}
	// Operators size the ETag cache per deployment from the environment; a
	// value that fails to parse is ignored so a typo cannot stop the boot,
	// and an out-of-range one is caught by Validate like a file value.
	if v := strings.TrimSpace(os.Getenv(GitHubETagCacheMaxMBEnv)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.GitHub.ETagCacheMaxMB = n
		}
	}
	if v := strings.TrimSpace(os.Getenv(GitHubETagCacheMaxEntriesEnv)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.GitHub.ETagCacheMaxEntries = n
		}
	}
}

// parseAuthorizedUsers splits a comma-separated authorized-users list, trimming
// whitespace and dropping empty entries. Order is preserved so the first entry
// remains the owner.
func parseAuthorizedUsers(v string) []string {
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if u := strings.TrimSpace(p); u != "" {
			out = append(out, u)
		}
	}
	return out
}

// expandEnvVars substitutes ${VAR} references in the raw config text. It runs
// BEFORE the YAML is parsed, so to honor an operator `variables:` block it
// first bootstrap-parses just that block from the same text, builds a
// config-scoped resolve.Registry, and delegates. With no `variables:` block the
// registry is env-only and the result is byte-identical to the legacy behavior
// (${NAME} -> os.LookupEnv(NAME), unset left literal).
func expandEnvVars(s string) string {
	reg := configRegistryFromText(s)
	return reg.Expand(context.Background(), s, resolve.ScopeConfig, nil)
}

// bootstrapVariables is a minimal view of hive.yaml used to read the
// `variables:` block before the whole document is expanded/parsed. Unknown keys
// are ignored by yaml.Unmarshal, so this is cheap and tolerant.
type bootstrapVariables struct {
	Variables VariablesConfig `yaml:"variables"`
}

// configRegistryFromText bootstrap-parses the variables block from raw config
// text and returns a config-scoped resolve.Registry. On any parse failure it
// falls back to an env-only registry (legacy behavior), never an error — config
// expansion must not fail the load.
func configRegistryFromText(raw string) *resolve.Registry {
	var bv bootstrapVariables
	if err := yaml.Unmarshal([]byte(raw), &bv); err != nil {
		return resolve.EnvOnly()
	}
	if len(bv.Variables.Defs) == 0 {
		// No custom variables — env-only, byte-identical to legacy.
		return resolve.EnvOnly()
	}
	specs, pol := bv.Variables.toResolveSpecs()
	return resolve.Build(specs, pol, nil)
}

// toResolveSpecs translates the config-level variables block into the
// resolve package's VarSpec list and Policy.
func (v VariablesConfig) toResolveSpecs() ([]resolve.VarSpec, resolve.Policy) {
	specs := make([]resolve.VarSpec, 0, len(v.Defs))
	for name, def := range v.Defs {
		spec := resolve.VarSpec{
			Name:    name,
			Type:    def.Type,
			Scope:   resolve.Scope(def.Scope),
			Value:   def.Value,
			Env:     def.Env,
			Command: def.Command,
			URL:     def.URL,
			Headers: def.Headers,
		}
		if def.Default != nil {
			spec.HasDefault = true
			spec.Default = *def.Default
		}
		specs = append(specs, spec)
	}
	pol := resolve.Policy{
		AllowExec:     v.Security.AllowExec,
		AllowHTTP:     v.Security.AllowHTTP,
		HTTPAllowlist: v.Security.HTTPAllowlist,
		ExecTimeoutS:  v.Security.ExecTimeoutS,
		HTTPTimeoutS:  v.Security.HTTPTimeoutS,
	}
	return specs, pol
}

// ResolveRegistry builds a resolve.Registry from this config's `variables:`
// block, for use at per-kick template substitution sites (scheduler, dashboard
// preview). With no variables configured it returns an env-only registry whose
// Expand — in template scope, where the runtime built-ins win and there is no
// env fallback — reproduces the previous strings.NewReplacer output exactly.
// Pass a logger to surface disabled/invalid resolver diagnostics; nil is fine.
func (c *Config) ResolveRegistry(logger *slog.Logger) *resolve.Registry {
	if len(c.Variables.Defs) == 0 {
		return resolve.EnvOnly()
	}
	specs, pol := c.Variables.toResolveSpecs()
	return resolve.Build(specs, pol, logger)
}

// AgentVarTypeAllowed reports whether a per-agent variable of the given type is
// honoured. Only static and env (and the empty type, which infers one of the
// two) are: script/http stay hive-level and seed-only.
func AgentVarTypeAllowed(typ string) bool {
	switch typ {
	case "", "static", "env":
		return true
	}
	return false
}

// EffectiveVariableDefs returns the variable definitions that apply to
// agentName's kick prompt: hive-level variables.defs with the agent's own
// `variables:` merged over them. The agent wins on a name clash.
func (c *Config) EffectiveVariableDefs(agentName string) map[string]VarDef {
	ac, ok := c.Agents[agentName]
	if !ok || len(ac.Variables) == 0 {
		return c.Variables.Defs
	}
	out := make(map[string]VarDef, len(c.Variables.Defs)+len(ac.Variables))
	for name, def := range c.Variables.Defs {
		out[name] = def
	}
	for name, def := range ac.Variables {
		if !ValidVariableName(name) || !AgentVarTypeAllowed(def.Type) {
			continue
		}
		def.Command, def.URL, def.Headers = nil, "", nil
		out[name] = def
	}
	return out
}

// ResolveRegistryForAgent is ResolveRegistry for one agent's kick prompt: the
// registry is built from EffectiveVariableDefs(agentName), so per-agent
// variables override hive-level ones. The trust policy is always hive-level.
func (c *Config) ResolveRegistryForAgent(agentName string, logger *slog.Logger) *resolve.Registry {
	defs := c.EffectiveVariableDefs(agentName)
	if len(defs) == 0 {
		return resolve.EnvOnly()
	}
	specs, pol := VariablesConfig{Security: c.Variables.Security, Defs: defs}.toResolveSpecs()
	return resolve.Build(specs, pol, logger)
}

// GitHubPromptAllowed reports whether an agent's prompt_source pointing at the
// given "owner/repo" slug is permitted to be fetched. This mirrors the seed-only
// gating used for exec/http resolvers: it consults c.Variables.Security, which
// LoadWithDashboardOverlay guarantees comes ONLY from the trusted config seed
// (the dashboard overlay's Variables block is never merged). The seed path
// needs the feature explicitly enabled AND the slug on the seed-declared
// allowlist, so a user-writable overlay can never widen the set of readable repos.
//
// It also admits a repo the hive owner approved from the dashboard
// (OwnerPromptRepoAllowed, hivecommons/hive#18490): one of the hive's own
// managed repos, approved individually and persisted through Save. That path
// is bounded to project.repos, so it cannot widen the set beyond repos the
// hive already manages. Callers (the prompt, definition and perspectives
// resolvers, and repo-discovered agents) should keep using this function.
func (c *Config) GitHubPromptAllowed(slug string) bool {
	if slug == "" {
		return false
	}
	return c.SeedGitHubPromptAllowed(slug) || c.OwnerPromptRepoAllowed(slug)
}

// GitHubDefinitionAllowed reports whether an agent's definition_source pointing
// at the given "owner/repo" slug is permitted to be fetched. A live whole-agent
// definition is at least as trusted as a live prompt (it re-applies more fields),
// so it reuses the SAME seed-only gate as GitHubPromptAllowed: the feature flag
// and repo allowlist come only from the trusted config seed, never the
// user-writable dashboard overlay (LoadWithDashboardOverlay never merges the
// overlay's Variables block). A compromised overlay therefore can neither widen
// the set of readable repos nor point a live definition at an arbitrary repo.
func (c *Config) GitHubDefinitionAllowed(slug string) bool {
	return c.GitHubPromptAllowed(slug)
}

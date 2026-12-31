package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/taskmcp"
	"github.com/hivecommons/hive/pkg/atomicfile"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/policies"
	"github.com/hivecommons/hive/pkg/resolve"
)

// updateAgentProcessConfig refreshes a runtime config copy when one is expected
// to exist. Reconciliation deliberately omits disabled and ACMM-gated agents;
// editing their persisted config must not report a missing process as a fault.
// Still update an inactive agent's existing copy (for example after ApplyPack),
// and preserve errors for unexpectedly missing active agents.
func (s *Server) updateAgentProcessConfig(name string, cfg config.AgentConfig) error {
	if !cfg.Enabled || !crux.AgentAvailableAtACMMLevel(name, s.deps.AgentMgr.GetACMMLevel()) {
		if _, err := s.deps.AgentMgr.GetStatus(name); err != nil {
			return nil
		}
	}
	return s.deps.AgentMgr.UpdateConfig(name, cfg)
}

// restartForAgentConfigChange restarts an agent to apply a config edit. When
// the edit changed the agent's model or backend, the restart is the runtime's
// RestartAfterModelChange, which first lifts a pause the CLI's model
// rejection caused (only that pause); otherwise it is a plain Restart.
func (s *Server) restartForAgentConfigChange(r *http.Request, name string, modelOrBackendChanged bool) error {
	if modelOrBackendChanged {
		return s.deps.AgentMgr.RestartAfterModelChange(s.deps.Ctx, name, requestUser(r))
	}
	return s.deps.AgentMgr.Restart(s.deps.Ctx, name)
}

// defaultLaunchCmdForBackend renders the launch command shown for an agent
// with no launch_cmd of its own. An empty model omits --model entirely
// (config.ModelFlag): a bare `--model` makes the CLI consume the next flag as
// its value, which is how a claude agent lost --dangerously-skip-permissions.
func (s *Server) defaultLaunchCmdForBackend(backend, model string) string {
	switch {
	case backend == "copilot":
		return "/usr/bin/copilot --allow-all" + config.ModelFlag(model)
	case backend == "claude" || config.IsInferenceBackend(backend) || s.deps.Config.Governor.ResolveGateway(backend) != nil:
		return "claude" + config.ModelFlag(model) + " --dangerously-skip-permissions"
	default:
		return backend + config.ModelFlag(model)
	}
}

func (s *Server) handleAgentConfigGet(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	agentCfg, ok := s.deps.Config.Agents[name]
	if !ok {
		jsonError(w, "agent not found", http.StatusNotFound)
		return
	}

	proc, err := s.deps.AgentMgr.GetStatusFast(name)

	cli := agentCfg.Backend
	if err == nil && proc.BackendOverride != "" {
		cli = proc.BackendOverride
	}
	model := agentCfg.Model
	if err == nil && proc.ModelOverride != "" {
		model = proc.ModelOverride
	}

	// Use configured launch command if available; otherwise construct one
	launchCmd := agentCfg.LaunchCmd
	if launchCmd == "" {
		launchCmd = s.defaultLaunchCmdForBackend(cli, model)
	}

	// Use configured display name if available
	displayName := agentCfg.DisplayName
	if displayName == "" {
		displayName = ""
	}

	// Stale timeout from config, default to 28800 (8 hours).
	// Must exceed the longest cadence interval to avoid false stale flags.
	const defaultStaleTimeoutS = 28800
	staleTimeout := agentCfg.StaleTimeout
	if staleTimeout == 0 {
		staleTimeout = defaultStaleTimeoutS
	}

	// Restart strategy from config, default to "immediate"
	restartStrategy := agentCfg.RestartStrategy
	if restartStrategy == "" {
		restartStrategy = "immediate"
	}

	// Cadences as seconds (int) — frontend expects numbers, not duration strings
	cadences := map[string]any{}
	for modeName, modeCfg := range s.deps.Config.Governor.Modes {
		if c, ok := modeCfg.Cadences[name]; ok {
			if c.Mode() != config.CadenceModeInterval {
				cadences[modeName] = c
			} else if c.Interval() == "pause" || c.Interval() == "off" || c.Interval() == "0" {
				cadences[modeName] = 0
			} else {
				d := parseCadenceDuration(c.Interval())
				cadences[modeName] = int64(d.Seconds())
			}
		}
	}

	// Per-mode models (empty strings = inherit from general)
	models := map[string]string{}
	for modeName := range s.deps.Config.Governor.Modes {
		models[modeName] = ""
	}

	lastPrompt := ""
	pinnedCLI := agentCfg.CLIPinned
	if err == nil {
		lastPrompt = proc.LastKickMessage
		pinnedCLI = pinnedCLI || proc.PinnedCLI != ""
	}

	// Read restrictions from agent work dir files
	restrictions := s.loadAgentRestrictions(name)

	// Read prompt template from agent policy file
	promptTemplate := s.loadPromptTemplate(name)

	// Read stat sources from config
	stats := s.loadAgentStats(name)

	pipeline := s.getAgentPipeline(name)
	hooks := s.getAgentHooks(name)

	includeRepos := true
	if agentCfg.IncludeRepos != nil {
		includeRepos = *agentCfg.IncludeRepos
	}

	// general.jevReady tells the settings panel whether the Jev toggle can be
	// turned on: a Jev key (JEV_API_KEY or the connected OpenRouter gateway)
	// must resolve first, else the toggle renders disabled with a hint
	// (hivecommons/hive#8939). The flag only — never the key itself.
	jsonResponse(w, map[string]interface{}{
		"general": map[string]interface{}{
			"enabled":             agentCfg.Enabled,
			"launchCmd":           launchCmd,
			"displayName":         displayName,
			"description":         agentCfg.Description,
			"cliPinned":           pinnedCLI,
			"cliPinValue":         cli,
			"modelOwner":          agentCfg.ModelOwner,
			"modeOwner":           agentCfg.ModeOwner,
			"backendOwner":        agentCfg.BackendOwner,
			"staleTimeout":        staleTimeout,
			"restartStrategy":     restartStrategy,
			"model":               model,
			"bobSessionLabel":     firstNonEmpty(agentCfg.Bob.SessionLabel, agentCfg.BobDisplayName),
			"bobSessionPrefix":    s.deps.Config.Governor.Bob.SessionPrefix,
			"clearOnKick":         agentCfg.ClearOnKick,
			"onDemand":            agentCfg.OnDemand,
			"continuous":          agentCfg.Continuous,
			"continuousCooldown":  int64(agentCfg.EffectiveContinuousCooldown().Seconds()),
			"continuousBudgetPct": agentCfg.EffectiveContinuousBudgetPct(),
			"emoji":               agentCfg.Emoji,
			"color":               agentCfg.Color,
			"sortOrder":           agentCfg.SortOrder,
			"beadRole":            agentCfg.BeadRole,
			"role":                agentCfg.Role,
			"engine":              agentCfg.Engine,
			"engineValues":        experimentEngineValues(),
			"kickTemplate":        agentCfg.KickTemplate,
			"promptSource":        agentCfg.PromptSource,
			"definitionSource":    agentCfg.DefinitionSource,
			"mode":                agentCfg.Mode,
			"includeRepos":        includeRepos,
			// Contributor-first lane keys (#16518). The grace is seconds, 0 when
			// unset (the governor then uses DefaultContributorFirstGrace);
			// contributorFirstDelegatable says whether the toggle can be turned
			// on at all, so the panel can disable it and name the fix.
			"contributorFirst":            agentCfg.ContributorFirst,
			"contributorFirstGrace":       int64(agentCfg.ContributorFirstGrace.Seconds()),
			"contributorFirstDelegatable": config.ContributorFirstDelegatable(name, s.deps.Config.HubView()),
			// The agent's repository scope (#6204), plus the hive's own repo
			// list so the dialog can offer real choices instead of a free-text
			// field the operator has to spell from memory.
			"repos":          agentCfg.Repos,
			"projectRepos":   s.deps.Config.Project.Repos,
			"laneKeywords":   agentCfg.LaneKeywords,
			"detectKeywords": agentCfg.DetectKeywords,
			"aliases":        agentCfg.Aliases,
			"cavemanMode":    agentCfg.CavemanMode,
			"jevMode":        agentCfg.JevMode,
			"jevReady":       s.deps.Config.JevReady(),
			"explainMode":    agentCfg.ExplainMode,
			"headlessTurns":  agentCfg.HeadlessTurnsEnabled(),
			// The Claude CLI's context and compaction windows (#19913),
			// 0 = unset (discover / CLI default).
			"maxContextTokens":        agentCfg.MaxContextTokens,
			"autoCompactWindowTokens": agentCfg.AutoCompactWindowTokens,
			"sandboxSubstrate":        agentSandboxSubstrateOrEmpty(agentCfg),
			"sandboxEnabled":          agentCfg.Sandbox != nil && agentCfg.Sandbox.Enabled != nil && *agentCfg.Sandbox.Enabled,
			"sandboxEffective":        agentCfg.SandboxEnabled(s.deps.Config.AgentSandbox),
			// What turning the sandbox on would resolve to (#18525): whether
			// the agent's own fields plus agent_sandbox defaults are a
			// complete block, and which other agents a block can be copied from.
			"sandboxDefaultsProblem": agentCfg.SandboxBlockProblem(s.deps.Config.AgentSandbox),
			"sandboxCopySources":     s.sandboxCopySources(name),
			"sandboxFields":          agentSandboxFieldsView(agentCfg, s.deps.Config.AgentSandbox),
			"replicas":               agentCfg.Replicas,
			// The proxy's GitHub API hourly cap (agents.<key>.github_api_hourly_cap):
			// this agent's own override (null = inherit), the cap the proxy
			// applies now, the fleet default it inherits, and, for a replica
			// or review head, the base agent it takes its cap from.
			"githubApiHourlyCap":          agentCfg.GitHubAPIHourlyCap,
			"githubApiHourlyCapEffective": s.deps.Config.AgentGitHubAPIHourlyCap(name),
			"githubApiHourlyCapFleet":     s.deps.Config.FleetAgentGitHubAPIHourlyCap(),
			"githubApiHourlyCapBase":      agentCfg.ReplicaOf,
		},
		"cadences":     cadences,
		"models":       models,
		"pipeline":     pipeline,
		"hooks":        hooks,
		"restrictions": restrictions,
		"stats":        stats,
		// The Stats tab offers only sources that apply to THIS agent (#7411):
		// an ADVISORY/on-demand agent is never offered the CI health strip.
		"statSources":    map[string]any{"sources": statSourcesFor(&agentCfg), "styles": statStyles},
		"prompt":         lastPrompt,
		"promptTemplate": promptTemplate,
		"channels":       agentCfg.Channels,
		"tools":          agentCfg.Tools,
		"connections":    maskConnectionAuth(agentCfg.Connections),
	})
}

type restriction struct {
	Pattern string `json:"pattern"`
	Reason  string `json:"reason"`
	Source  string `json:"source"`
}

func (s *Server) loadAgentRestrictions(name string) map[string]interface{} {
	result := map[string]interface{}{
		"agent":  []any{},
		"global": []any{},
		"policy": []any{},
	}

	// Read global restrictions from /data/restrictions.conf (one pattern per line)
	globalRestrictions := []any{}
	if data, err := os.ReadFile("/data/restrictions.conf"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			parts := strings.SplitN(line, "|", 2)
			r := restriction{Pattern: parts[0], Source: "global"}
			if len(parts) > 1 {
				r.Reason = parts[1]
			}
			globalRestrictions = append(globalRestrictions, r)
		}
	}
	result["global"] = globalRestrictions

	// Read agent-specific restrictions
	agentRestrictions := []any{}
	agentRestFile := filepath.Join(agentStatsDataDir, name, "restrictions.conf")
	if data, err := os.ReadFile(agentRestFile); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			parts := strings.SplitN(line, "|", 2)
			r := restriction{Pattern: parts[0], Source: "agent"}
			if len(parts) > 1 {
				r.Reason = parts[1]
			}
			agentRestrictions = append(agentRestrictions, r)
		}
	}
	result["agent"] = agentRestrictions

	// Read policy restrictions from agent policy file
	// Old hive extracts lines containing policy-relevant keywords, including
	// markdown-formatted lines with ** bold markers and numbered list items.
	policyRestrictions := []any{}
	policyContent := s.loadPromptTemplate(name)
	if policyContent != "" {
		content := policyContent
		for _, line := range strings.Split(content, "\n") {
			line = strings.TrimSpace(line)
			// Strip leading markdown list markers (-, *, numbered)
			stripped := line
			if len(stripped) > 2 && (stripped[0] == '-' || stripped[0] == '*') && stripped[1] == ' ' {
				stripped = strings.TrimSpace(stripped[2:])
			}
			// Strip bold markers for pattern matching
			plain := strings.ReplaceAll(stripped, "**", "")

			if strings.HasPrefix(plain, "NEVER ") ||
				strings.HasPrefix(plain, "Do not ") ||
				strings.HasPrefix(plain, "Do NOT ") ||
				strings.HasPrefix(plain, "ALWAYS ") ||
				strings.HasPrefix(plain, "Never ") ||
				strings.Contains(plain, "HARD RULE") ||
				strings.Contains(plain, "LANE BOUNDARY") ||
				strings.Contains(plain, "DO NOT") {
				// Truncate very long lines to keep the response manageable
				const maxPolicyLen = 200
				entry := stripped
				if runes := []rune(entry); len(runes) > maxPolicyLen {
					entry = string(runes[:maxPolicyLen]) + "..."
				}
				policyRestrictions = append(policyRestrictions, restriction{
					Pattern: entry,
					Source:  "policy",
				})
			}
		}
	}
	result["policy"] = policyRestrictions

	return result
}

func (s *Server) loadPromptTemplate(name string) string {
	templateName := ""
	if s.deps != nil && s.deps.Config != nil {
		if ac, ok := s.deps.Config.Agents[name]; ok && ac.KickTemplate != "" {
			templateName = ac.KickTemplate
		}
	}
	if templateName == "" {
		templateName = name + ".md"
	}

	paths := []string{
		fmt.Sprintf("/data/policies/examples/kubestellar/agents/%s", templateName),
	}
	if s.deps != nil && s.deps.Config != nil {
		policyDir := s.deps.Config.Policies.LocalDir
		if policyDir != "" {
			paths = append(paths,
				fmt.Sprintf("%s/examples/kubestellar/agents/%s", policyDir, templateName),
				fmt.Sprintf("%s/%s%s", policyDir, s.deps.Config.Policies.Path, templateName),
			)
		}
	}
	// A writable override saved for a read-only shipped template wins, as it
	// does at kick time (#13005).
	paths = append([]string{filepath.Join(promptTemplateOverrideDir, templateName)}, paths...)
	for _, p := range paths {
		if data, err := os.ReadFile(p); err == nil {
			return s.substituteTemplateVars(string(data), name)
		}
	}
	if data, err := policies.DefaultPolicies.ReadFile("defaults/" + templateName); err == nil {
		return s.substituteTemplateVars(string(data), name)
	}
	return ""
}

func (s *Server) substituteTemplateVars(template, agentName string) string {
	if s.deps == nil || s.deps.Config == nil {
		return template
	}
	cfg := s.deps.Config
	org := cfg.Project.Org
	primaryRepo := cfg.Project.PrimaryRepo

	// Build full primary repo path (org/repo) if not already qualified
	fullPrimaryRepo := primaryRepo
	if org != "" && !strings.Contains(primaryRepo, "/") {
		fullPrimaryRepo = fmt.Sprintf("%s/%s", org, primaryRepo)
	}

	reposList := strings.Join(cfg.Project.Repos, ", ")

	displayName := agentName
	if ac, ok := cfg.Agents[agentName]; ok && ac.DisplayName != "" {
		displayName = ac.DisplayName
	}

	// The dashboard preview substitutes the config-only subset of kick-template
	// variables (it has no live GitHub context). Route it through the same
	// resolve engine as the scheduler so operator-defined ${VAR}s (from the
	// config `variables:` block) render in previews too, and the two paths can
	// no longer drift. Built-ins win; with no operator variables the output
	// matches the previous strings.NewReplacer exactly.
	lit := func(v string) func() string { return func() string { return v } }
	rt := &resolve.RuntimeContext{Vars: map[string]func() string{
		"AGENT_NAME":           lit(agentName),
		"AGENT_DISPLAY_NAME":   lit(displayName),
		"PROJECT_NAME":         lit(cfg.Project.Name),
		"PROJECT_ORG":          lit(org),
		"PROJECT_PRIMARY_REPO": lit(fullPrimaryRepo),
		"PROJECT_AI_AUTHOR":    lit(cfg.EffectiveAIAuthor()),
		"PROJECT_REPOS_LIST":   lit(reposList),
		"HIVE_REPO":            lit(fmt.Sprintf("%s/hive", org)),
		"HIVE_ID":              lit(cfg.HiveID),
		// project.writing_guide is config-only, so the prompt editor's preview
		// can show it exactly where a kick will place it — which is how an
		// owner sees that the setting took (hivecommons/hive#7667).
		"WRITING_GUIDE": lit(cfg.Project.WritingGuideSection()),
	}}
	return cfg.ResolveRegistryForAgent(agentName, s.deps.Logger).Expand(context.Background(), template, resolve.ScopeTemplate, rt)
}

func (s *Server) loadAgentStats(name string) []any {
	return loadStatsConfig(name)
}

func (s *Server) handleAgentConfigGeneral(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	// Held from the first read of the current values through the save, so a
	// concurrent section write cannot interleave with this one.
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	name := r.PathValue("name")
	if _, ok := s.deps.Config.Agents[name]; !ok {
		jsonError(w, "agent not found", http.StatusNotFound)
		return
	}

	var body map[string]interface{}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	// Chat config assist attribution (#19978): verified against the stored
	// proposal, never taken from the query string alone.
	viaProposal, viaClaimed := s.chatConfigVia(r, name, "general", func(f string) bool { _, ok := body[f]; return ok })
	// A card Apply (#19985) is bound to its stored proposal here, under
	// agentConfigMu; without the header this is a normal dialog save.
	apply, applyOK := s.chatConfigApplyBegin(w, r, name, "general", body)
	if !applyOK {
		return
	}
	if apply != nil {
		w = apply.w
		defer apply.finish()
		viaProposal, viaClaimed = &apply.p, true
	}

	// The body is a free-form map, so a key this handler never reads would be
	// dropped without a word and the save answered as done. Refuse it by name,
	// after a chat card Apply has been checked against its proposal,
	// instead (agent_general_keys.go, hivecommons/hive#27678).
	if unknown := unknownAgentGeneralKeys(body); len(unknown) > 0 {
		jsonError(w, "unknown agent setting "+strings.Join(unknown, ", ")+": nothing was saved", http.StatusBadRequest)
		return
	}
	if err := validateAgentGeneralInput(body); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	// agents.<name>.github_api_hourly_cap (api_github_api_cap.go): a number,
	// 0 for no cap, or null to inherit the fleet default. Only a base agent
	// carries one; its replicas and review heads are copies rebuilt from it.
	ghCap, ghCapPresent, ghCapErr := agentGitHubCapFromBody(body)
	if ghCapErr != nil {
		jsonError(w, ghCapErr.Error(), http.StatusBadRequest)
		return
	}
	if base := s.deps.Config.Agents[name].ReplicaOf; ghCapPresent && base != "" {
		jsonError(w, agentGitHubCapReplicaError(name, base).Error(), http.StatusBadRequest)
		return
	}

	agentCfg := s.deps.Config.Agents[name]
	// Captured before the field writes below, because leaving on-demand is a
	// TRANSITION rather than a state: acting on it needs the previous value.
	prevOnDemand := agentCfg.OnDemand
	ghCapAudit := ""
	if ghCapPresent {
		ghCapAudit = agentGitHubOverrideLabel(agentCfg.GitHubAPIHourlyCap) + " -> " + agentGitHubOverrideLabel(ghCap)
		agentCfg.GitHubAPIHourlyCap = ghCap
	}
	if v, ok := body["enabled"]; ok {
		if b, ok := v.(bool); ok {
			agentCfg.Enabled = b
		}
	}
	if v, ok := body["clearOnKick"]; ok {
		if b, ok := v.(bool); ok {
			agentCfg.ClearOnKick = b
		}
	}
	// On-demand is a real per-agent field that had no control: it was only ever
	// readable as a badge, so an operator could see "on demand" but not leave it
	// (hivecommons/hive#7446). Turning it off is necessary but not sufficient —
	// the agent also needs a cadence in the active mode before it is kicked.
	if v, ok := body["onDemand"]; ok {
		if b, ok := v.(bool); ok {
			agentCfg.OnDemand = b
			// An explicit operator choice; ApplyPack must not reconcile it
			// back to the pack's value on the next restart.
			agentCfg.OnDemandOwner = config.FieldOwnerOperator
		}
	}
	// Contributor-first lane keys (#16518). Judged on this copy by the same
	// rule the load applies, before anything below can persist a side effect,
	// so a refusal answers 400 with the load's own message and saves nothing.
	// 0 seconds clears the grace back to the default. A save that carries
	// neither key is not judged on them.
	_, cfSet := body["contributorFirst"]
	_, cfGraceSet := body["contributorFirstGrace"]
	if v, ok := body["contributorFirst"]; ok {
		if b, ok := v.(bool); ok {
			agentCfg.ContributorFirst = b
		}
	}
	if v, ok := body["contributorFirstGrace"]; ok {
		if f, ok := v.(float64); ok {
			agentCfg.ContributorFirstGrace = time.Duration(int64(f)) * time.Second
		}
	}
	if cfSet || cfGraceSet {
		if err := config.ValidateContributorFirstAgent(name, agentCfg, s.deps.Config.HubView()); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if v, ok := body["continuous"]; ok {
		if b, ok := v.(bool); ok {
			agentCfg.Continuous = b
		}
	}
	// The page's number boxes for these two send their value as text. Only
	// a JSON number was read, so the save answered 200 and changed nothing
	// (hivecommons/hive#27678). Both forms are read now.
	if v, ok := body["continuousCooldown"]; ok {
		if f, ok := bodyNumber(v); ok {
			agentCfg.ContinuousCooldown = time.Duration(int64(f)) * time.Second
		}
	}
	if v, ok := body["continuousBudgetPct"]; ok {
		if f, ok := bodyNumber(v); ok {
			agentCfg.ContinuousBudgetPct = int(f)
		}
	}
	if v, ok := body["displayName"]; ok {
		if s, ok := v.(string); ok {
			agentCfg.DisplayName = sanitizeString(s)
		}
	}
	if v, ok := body["description"]; ok {
		if s, ok := v.(string); ok {
			agentCfg.Description = sanitizeString(s)
		}
	}
	if v, ok := body["launchCmd"]; ok {
		if s, ok := v.(string); ok {
			agentCfg.LaunchCmd = sanitizeString(s)
		}
	}
	if v, ok := body["bobSessionLabel"]; ok {
		if str, ok := v.(string); ok {
			label := sanitizeString(str)
			if err := config.ValidateBobSessionLabel("bob.session_label", label); err != nil {
				jsonError(w, err.Error(), http.StatusBadRequest)
				return
			}
			if label == "" {
				prefix := strings.TrimSpace(s.deps.Config.Governor.Bob.SessionPrefix)
				if prefix != "" && len(prefix+name) > config.MaxBobSessionLabelLen {
					jsonError(w, fmt.Sprintf("bob.session_label is required for %q because governor.bob.session_prefix plus agent name is longer than %d characters", name, config.MaxBobSessionLabelLen), http.StatusBadRequest)
					return
				}
			}
			agentCfg.Bob.SessionLabel = label
			// The dashboard writes the new nested spelling. If an old flat alias
			// was loaded, clearing it here prevents the stale alias from winning
			// after the operator edits or blanks the field in the UI.
			agentCfg.BobDisplayName = ""
		}
	}
	if v, ok := body["staleTimeout"]; ok {
		if f, ok := v.(float64); ok {
			agentCfg.StaleTimeout = int(f)
		}
	}
	if v, ok := body["replicas"]; ok {
		if f, ok := v.(float64); ok {
			agentCfg.Replicas = int(f)
		}
	}
	if v, ok := body["restartStrategy"]; ok {
		if s, ok := v.(string); ok {
			agentCfg.RestartStrategy = sanitizeString(s)
		}
	}
	if v, ok := body["cliPinned"]; ok {
		if b, ok := v.(bool); ok {
			agentCfg.CLIPinned = b
		}
	}
	// model / cliPinValue: the dialog's Model and CLI-Pin selects. These were
	// historically dropped here (the handler only read a fixed allowlist), so
	// changes made in the config dialog silently never persisted. Track whether
	// they changed so we can apply them live after the config write, the same
	// way the card dropdowns do (SetModelOverride + restart) — otherwise a stale
	// live override would mask the freshly-saved value and it still wouldn't stick.
	modelChanged, backendChanged := false, false
	// Both are operator edits, so they claim ownership of the field — without
	// the marker the next pack apply (every restart) reconciles them away.
	if v, ok := body["model"]; ok {
		if str, ok := v.(string); ok {
			agentCfg.Model = sanitizeString(str)
			agentCfg.ModelOwner = config.FieldOwnerOperator
			modelChanged = true
		}
	}
	if v, ok := body["cliPinValue"]; ok {
		if str, ok := v.(string); ok && str != "" {
			backend := sanitizeString(str)
			// Validate at set time against the same list the launcher
			// dispatches on — persisting an unsupported backend produces an
			// agent that is accepted now and fails to launch later.
			if err := s.deps.Config.Governor.ValidateBackend(backend); err != nil {
				jsonError(w, err.Error(), http.StatusBadRequest)
				return
			}
			agentCfg.Backend = backend
			agentCfg.BackendOwner = config.FieldOwnerOperator
			backendChanged = true
		}
	}
	// Same set-time shape check as PUT .../models, against the backend the
	// agent will launch with (a live override wins unless this request
	// changed the backend).
	if modelChanged && agentCfg.Model != "" {
		launchBackend := agentCfg.Backend
		if !backendChanged {
			if proc, err := s.deps.AgentMgr.GetStatus(name); err == nil && proc != nil && proc.BackendOverride != "" {
				launchBackend = proc.BackendOverride
			}
		}
		if err := malformedModelIDError(launchBackend, agentCfg.Model); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if v, ok := body["emoji"]; ok {
		if s, ok := v.(string); ok {
			agentCfg.Emoji = sanitizeString(s)
		}
	}
	if v, ok := body["color"]; ok {
		if s, ok := v.(string); ok {
			agentCfg.Color = sanitizeString(s)
		}
	}
	if v, ok := body["sortOrder"]; ok {
		if f, ok := v.(float64); ok {
			agentCfg.SortOrder = int(f)
		}
	}
	if v, ok := body["beadRole"]; ok {
		if s, ok := v.(string); ok {
			agentCfg.BeadRole = sanitizeString(s)
		}
	}
	if v, ok := body["role"]; ok {
		if s, ok := v.(string); ok {
			// Persist the canonical form so one spelling means one thing for
			// lane routing, review admission and the token tier.
			agentCfg.Role = config.NormalizeRole(sanitizeString(s))
		}
	}
	if v, ok := body["engine"]; ok {
		// agents.<name>.engine (RFC #11585 part 5) is only meaningful on an
		// experimenter; validate against the role as it will be after this
		// save so "set role and engine together" works in one PUT.
		if str, ok := v.(string); ok {
			engine := strings.ToLower(strings.TrimSpace(sanitizeString(str)))
			role := agentCfg.Role
			if role == "" {
				role = name
			}
			if err := config.ValidateExperimentEngine(role, engine); err != nil {
				jsonError(w, err.Error(), http.StatusBadRequest)
				return
			}
			agentCfg.Engine = engine
		}
	}
	if v, ok := body["kickTemplate"]; ok {
		if str, ok := v.(string); ok {
			tpl := sanitizeString(str)
			// Catch a dangling kick_template when it is SET, not never
			// (hivecommons/hive#7390). The shape was already checked by
			// validateAgentGeneralInput (bare .md name); a NEW name must also
			// resolve somewhere the scheduler looks — otherwise the save
			// succeeds, the kick silently falls back, and the prompt editor
			// shows an empty box. An unchanged value is left alone so an
			// already-dangling field cannot block an unrelated edit (display
			// name, model) until it is fixed.
			if tpl != "" && tpl != agentCfg.KickTemplate && s.deps.Scheduler != nil {
				if _, exists := s.deps.Scheduler.TemplateExists(tpl); !exists {
					jsonError(w, fmt.Sprintf("kick_template %q does not exist: it is not shipped in pkg/policies/defaults and no file of that name is in the policy directories. Save the prompt in the Prompt Template tab first (that creates %s), or pick a shipped template", tpl, filepath.Join(promptTemplateSaveDir, tpl)), http.StatusBadRequest)
					return
				}
			}
			agentCfg.KickTemplate = tpl
		}
	}
	if v, ok := body["mode"]; ok {
		if s, ok := v.(string); ok {
			s = sanitizeString(s)
			if s != "" {
				validModes := map[string]bool{"ADVISORY": true, "ISSUES_ONLY": true, "ISSUES_AND_PRS": true, "ISSUES_PRS_MERGE": true, "NO_GITHUB": true}
				if !validModes[s] {
					jsonError(w, "mode must be one of: ADVISORY, ISSUES_ONLY, ISSUES_AND_PRS, ISSUES_PRS_MERGE, NO_GITHUB", http.StatusBadRequest)
					return
				}
			}
			agentCfg.Mode = s
			agentCfg.ModeOwner = config.FieldOwnerOperator
		}
	}
	if v, ok := body["includeRepos"]; ok {
		if b, ok := v.(bool); ok {
			agentCfg.IncludeRepos = &b
		}
	}
	// repos: the agent's repository scope (#6204). An operator edit claims
	// ownership of the field, the same contract model/backend/pause carry — no
	// pack ships a repo scope today, but a field a human chose must not be
	// reconcilable by one that someday does (#5632/#5706).
	if v, ok := body["repos"]; ok {
		if arr, ok := v.([]interface{}); ok {
			repos := make([]string, 0, len(arr))
			for _, item := range arr {
				if s, ok := item.(string); ok {
					if s = strings.TrimSpace(sanitizeString(s)); s != "" {
						repos = append(repos, s)
					}
				}
			}
			if len(repos) == 0 {
				repos = nil
			}
			agentCfg.Repos = repos
			agentCfg.ReposOwner = config.FieldOwnerOperator
		}
	}
	if v, ok := body["laneKeywords"]; ok {
		if arr, ok := v.([]interface{}); ok {
			kw := make([]string, 0, len(arr))
			for _, item := range arr {
				if s, ok := item.(string); ok {
					kw = append(kw, sanitizeString(s))
				}
			}
			agentCfg.LaneKeywords = kw
		}
	}
	if v, ok := body["detectKeywords"]; ok {
		if arr, ok := v.([]interface{}); ok {
			kw := make([]string, 0, len(arr))
			for _, item := range arr {
				if s, ok := item.(string); ok {
					kw = append(kw, sanitizeString(s))
				}
			}
			agentCfg.DetectKeywords = kw
		}
	}
	if v, ok := body["aliases"]; ok {
		if arr, ok := v.([]interface{}); ok {
			a := make([]string, 0, len(arr))
			for _, item := range arr {
				if s, ok := item.(string); ok {
					a = append(a, s)
				}
			}
			agentCfg.Aliases = a
		}
	}
	// Sandbox block edits (#18525, #18797). Field edits land first unless a
	// copy_from is named, so "enable + set the image" in one save sees the
	// image; with a copy the copied block is written first and the edits go
	// on top of it. A bare sandboxCopyFrom (no sandboxEnabled) copies and
	// enables, the dialog's "Copy sandbox settings from" action.
	copyFrom := sandboxCopyFromBody(body)
	if copyFrom == "" {
		if err := applySandboxEdits(&agentCfg, body); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	enable, hasToggle := body["sandboxEnabled"].(bool)
	if !hasToggle && copyFrom != "" {
		enable, hasToggle = true, true
	}
	if hasToggle {
		block, err := s.sandboxBlockForToggle(name, agentCfg, enable, copyFrom)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		agentCfg.Sandbox = block
	}
	if copyFrom != "" {
		if err := applySandboxEdits(&agentCfg, body); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if sandboxEditsPresent(body) {
		effectiveJob := agentCfg.SandboxJob(s.deps.Config.AgentSandbox)
		if err := config.ValidateSandboxJobMetadata(&effectiveJob); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := sandboxEnabledProblem(name, agentCfg, s.deps.Config.AgentSandbox); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if v, ok := body["sandboxSubstrate"]; ok {
		raw, err := json.Marshal(v)
		var in config.SandboxSubstrateConfig
		if err == nil {
			err = json.Unmarshal(raw, &in)
		}
		var sub *config.SandboxSubstrateConfig
		if err == nil {
			sub, err = sanitizeSubstrateConfig(in)
		}
		if err != nil {
			jsonError(w, "invalid sandboxSubstrate: "+err.Error(), http.StatusBadRequest)
			return
		}
		if sub != nil && agentCfg.Sandbox == nil {
			agentCfg.Sandbox = &config.AgentSandboxOverride{}
		}
		if agentCfg.Sandbox != nil {
			// Copy before writing: agentCfg.Sandbox may still be the pointer the
			// live config holds, and a later validation failure must leave the
			// in-memory config untouched (#19847).
			sandbox := *agentCfg.Sandbox
			sandbox.Substrate = sub
			agentCfg.Sandbox = &sandbox
		}
	}
	if v, ok := body["cavemanMode"]; ok {
		if s, ok := v.(string); ok {
			s = sanitizeString(s)
			// Same gate as config.Validate, so the write path cannot persist a
			// value that would fail the next config load.
			if !config.ValidateCavemanMode(s) {
				jsonError(w, "caveman_mode must be one of: lite, full, ultra, wenyan (or empty to disable)", http.StatusBadRequest)
				return
			}
			agentCfg.CavemanMode = s
		}
	}
	// jev_mode is applied at launch (skill install + HIVE_JEV_MODE env in
	// launchInTmux), so a change here restarts the agent below, the same way
	// model/backend do — otherwise the running CLI keeps neither the skill nor
	// the env until something else relaunches it (hivecommons/hive#8939).
	jevModeChanged := false
	if v, ok := body["jevMode"]; ok {
		if s, ok := v.(string); ok {
			s = sanitizeString(s)
			// Same gate as config.Validate, so the write path cannot persist a
			// value that would fail the next config load.
			if !config.ValidateJevMode(s) {
				jsonError(w, "jev_mode must be one of: off, assist (or empty to disable)", http.StatusBadRequest)
				return
			}
			jevModeChanged = agentCfg.JevEnabled() != (config.AgentConfig{JevMode: s}).JevEnabled()
			agentCfg.JevMode = s
		}
	}
	// agents.<key>.headless_turns (#19902): one `claude -p` per kick on a
	// translator route instead of a resident interactive CLI. The pane's
	// shape is fixed at launch, so a change restarts the agent below like
	// jev_mode. Saved to the config file, the dashboard overlay and the
	// per-agent file together, so every reload layer agrees.
	headlessTurnsChanged := false
	if v, ok := body["headlessTurns"]; ok {
		if b, ok := v.(bool); ok {
			headlessTurnsChanged = agentCfg.HeadlessTurnsEnabled() != b
			// Stored as an explicit pointer, false included, so an "off"
			// saved to the overlay beats a seed opt-in on the next load.
			agentCfg.HeadlessTurns = &b
		}
	}
	// agents.<key>.max_context_tokens and auto_compact_window_tokens (#19913):
	// the window the Claude CLI compacts against on a translator route whose
	// gateway reports none, and the CLI's auto-compaction window. Both reach
	// the CLI as env at launch, so a change restarts the agent below. 0 clears
	// the key. Saved to every layer together, like headless_turns.
	contextWindowChanged := false
	if v, ok := body["maxContextTokens"]; ok {
		if f, ok := v.(float64); ok {
			n := int(f)
			if n < 0 || float64(n) != f {
				jsonError(w, "max_context_tokens must be a whole number of tokens, 0 or more (0 = discover from the gateway)", http.StatusBadRequest)
				return
			}
			contextWindowChanged = contextWindowChanged || agentCfg.MaxContextTokens != n
			agentCfg.MaxContextTokens = n
		}
	}
	if v, ok := body["autoCompactWindowTokens"]; ok {
		if f, ok := v.(float64); ok {
			n := int(f)
			if float64(n) != f {
				jsonError(w, "auto_compact_window_tokens must be a whole number of tokens", http.StatusBadRequest)
				return
			}
			// Same gate as config.Validate, so the write path cannot persist a
			// value that would fail the next config load.
			if err := config.ValidateAutoCompactWindowTokens(n); err != nil {
				jsonError(w, err.Error(), http.StatusBadRequest)
				return
			}
			contextWindowChanged = contextWindowChanged || agentCfg.AutoCompactWindowTokens != n
			agentCfg.AutoCompactWindowTokens = n
		}
	}
	if v, ok := body["explainMode"]; ok {
		if s, ok := v.(string); ok {
			s = sanitizeString(s)
			// Same gate as config.Validate, so the write path cannot persist a
			// value that would fail the next config load.
			if !config.ValidateExplainMode(s) {
				jsonError(w, "explain_mode must be one of: off, brief, full (or empty to inherit the hive default)", http.StatusBadRequest)
				return
			}
			agentCfg.ExplainMode = s
		}
	}
	// promptSource: a nested {owner,repo,path,ref} object (or explicit null to
	// clear). When set, validate against the seed-only allowlist and re-bake so
	// the agent has a fresh last-known-good prompt on disk.
	if v, ok := body["promptSource"]; ok {
		if v == nil {
			agentCfg.PromptSource = nil
		} else if m, ok := v.(map[string]interface{}); ok {
			ps := &config.PromptSourceConfig{
				Type:  "github",
				Owner: sanitizeString(stringField(m, "owner")),
				Repo:  sanitizeString(stringField(m, "repo")),
				Path:  sanitizeString(stringField(m, "path")),
				Ref:   sanitizeString(stringField(m, "ref")),
			}
			if !ps.IsSet() {
				// Partially filled → treat as cleared rather than erroring, so an
				// operator can blank the fields to disable the source.
				agentCfg.PromptSource = nil
			} else {
				agentCfg.PromptSource = ps
				if err := s.bakePromptSource(r.Context(), name, &agentCfg); err != nil {
					jsonError(w, "prompt source: "+err.Error(), http.StatusBadRequest)
					return
				}
			}
		}
	}
	// definitionSource: a nested {owner,repo,path,ref,url} object (or explicit
	// null to clear) keeping the whole agent linked to a repo. When set, validate
	// against the seed-only allowlist so a non-allowlisted repo is rejected here
	// rather than silently ignored at reload. The actual re-apply happens on the
	// reload path (resolveDefinitionSources); this handler only persists the pointer.
	if v, ok := body["definitionSource"]; ok {
		if v == nil {
			agentCfg.DefinitionSource = nil
		} else if m, ok := v.(map[string]interface{}); ok {
			ds := &config.DefinitionSourceConfig{
				Type:  "github",
				Owner: sanitizeString(stringField(m, "owner")),
				Repo:  sanitizeString(stringField(m, "repo")),
				Path:  sanitizeString(stringField(m, "path")),
				Ref:   sanitizeString(stringField(m, "ref")),
				URL:   sanitizeString(stringField(m, "url")),
			}
			if !ds.IsSet() {
				agentCfg.DefinitionSource = nil
			} else if !s.deps.Config.GitHubDefinitionAllowed(ds.Slug()) {
				jsonError(w, fmt.Sprintf("definition source: repo %q is not on the GitHub definition allowlist", ds.Slug()), http.StatusBadRequest)
				return
			} else {
				agentCfg.DefinitionSource = ds
			}
		}
	}

	// Refuse to persist a backend/launch_cmd contradiction (#5921): saved
	// silently, it produces an agent launched as one CLI but health-checked
	// and diagnosed as another, relaunched as "hung" forever. Checked here —
	// after every field edit above — so a save changing either half (or both)
	// is judged on the final combination.
	if strings.TrimSpace(agentCfg.LaunchCmd) == s.defaultLaunchCmdForBackend(agentCfg.Backend, agentCfg.Model) {
		agentCfg.LaunchCmd = ""
	}
	if err := s.deps.Config.Governor.ValidateLaunchCmdBackend(agentCfg.Backend, agentCfg.LaunchCmd); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	// The Quorum pod mode's gate (#27251): while it is on, an agent that
	// would run in the hive pod may not be saved — every process there can
	// read the token that creates the Quorum Job. Checked after every field
	// edit above, like the launch_cmd check, so the save is judged on the
	// final combination.
	if err := s.deps.Config.ValidateQuorumPodAgent(name, agentCfg); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	prevAgents := make(map[string]config.AgentConfig, len(s.deps.Config.Agents))
	for k, v := range s.deps.Config.Agents {
		prevAgents[k] = v
	}
	s.deps.Config.Agents[name] = agentCfg
	if err := s.deps.Config.ExpandAgentReplicas(); err != nil {
		s.deps.Config.Agents = prevAgents
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Persist before acting on the change: a save that fails is reported, and
	// the in-memory roster is restored so the dashboard, the agent processes
	// and the file all keep agreeing on the old config (#19847).
	if status, err := s.saveConfigStrict(); err != nil {
		s.deps.Config.Agents = prevAgents
		s.logger.Error("failed to persist config after agent update", "agent", name, "error", err)
		jsonError(w, "agent config not saved: "+err.Error(), status)
		return
	}
	agentCfg = s.deps.Config.Agents[name]
	addedAgents := s.deps.AgentMgr.ReconcileAgents(s.deps.Config.EnabledAgents())
	for _, added := range addedAgents {
		if ac, ok := s.deps.Config.Agents[added]; ok && !ac.OnDemand {
			if err := s.deps.AgentMgr.Start(s.deps.Ctx, added); err != nil {
				s.logger.Warn("failed to start reconciled agent", "agent", added, "error", err)
			}
		}
	}
	// An on_demand TRANSITION has to move the process, not just rewrite config.
	// Both directions were no-ops before, for different reasons:
	//
	//   leaving on-demand — ReconcileAgents above reports only agents that were
	//     just ADDED to the fleet. An agent an operator toggles already exists,
	//     so it is never in that list, and it was skipped at launch precisely
	//     BECAUSE it was on-demand ("skipping on-demand agent at startup"). It
	//     therefore has no process, no pane, and no tmux session to attach to,
	//     and the toggle appears to do nothing until the pod restarts.
	//
	//   becoming on-demand — nothing stopped the running process. The governor
	//     does stop KICKING it (it skips OnDemand agents), so the agent lingers
	//     as a live CLI and pane that will never be scheduled again — which is
	//     not what "on demand" means.
	//
	// (#7446)
	switch onDemandTransition(prevOnDemand, agentCfg.OnDemand, agentCfg.Enabled) {
	case onDemandStart:
		startedByReconcile := false
		for _, added := range addedAgents {
			if added == name {
				startedByReconcile = true
				break
			}
		}
		if !startedByReconcile {
			if err := s.deps.AgentMgr.Start(s.deps.Ctx, name); err != nil {
				// "already running" is an expected, benign outcome here.
				s.logger.Warn("could not start agent after it left on-demand", "agent", name, "error", err)
			} else {
				s.logger.Info("started agent after it left on-demand", "agent", name)
			}
		}
	case onDemandStop:
		// Stop already returns nil for an agent that is not running, so this is
		// safe regardless of the agent's current state.
		if err := s.deps.AgentMgr.Stop(name); err != nil {
			s.logger.Warn("could not stop agent after it became on-demand", "agent", name, "error", err)
		} else {
			s.logger.Info("stopped agent after it became on-demand", "agent", name)
		}
	}
	if s.deps.Governor != nil {
		s.deps.Governor.UpdateAgents(s.deps.Config.EnabledAgents())
	}

	// Sync the updated config into the agent process so that status builders
	// (which read from AgentProcess.Config, not the global config map) reflect
	// changes like display_name immediately.
	if err := s.updateAgentProcessConfig(name, agentCfg); err != nil {
		s.logger.Warn("failed to sync agent config to process", "agent", name, "error", err)
	}

	s.deps.AgentMgr.SyncModeFiles(s.deps.AgentMgr.GetACMMLevel())
	if agentsDir := s.deps.Config.Data.AgentsDir; agentsDir != "" {
		if err := config.SaveAgentFile(agentsDir, name, agentCfg); err != nil {
			s.logger.Error("failed to persist agent overlay after update", "agent", name, "error", err)
			s.AddSystemAlert("agent-field-save-failed", "error",
				"Could not save the settings for "+name+" to its agent overlay; they will revert on the next config load: "+err.Error())
		} else {
			s.ClearSystemAlert("agent-field-save-failed")
		}
	}
	// Apply model/backend live so the change takes effect immediately and isn't
	// masked by a pre-existing override from a card dropdown. SetModelOverride
	// with the saved value (or "" to clear back to the launch-command default)
	// keeps the dialog and the card in sync; a single restart applies both.
	// Backend first, so SetModelOverride spells the model for the new backend.
	if backendChanged {
		if err := s.deps.AgentMgr.SetBackendOverride(name, agentCfg.Backend); err != nil {
			s.logger.Warn("failed to apply backend from config dialog", "agent", name, "error", err)
		}
	}
	if modelChanged {
		if err := s.deps.AgentMgr.SetModelOverride(name, agentCfg.Model); err != nil {
			s.logger.Warn("failed to apply model from config dialog", "agent", name, "error", err)
		}
	}
	if modelChanged || backendChanged || jevModeChanged || headlessTurnsChanged || contextWindowChanged {
		if err := s.restartForAgentConfigChange(r, name, modelChanged || backendChanged); err != nil {
			s.logger.Warn("restart after config-dialog model/backend/jev_mode/headless_turns/context window change failed", "agent", name, "error", err)
		}
	}

	generalAudit := generalAuditDetail(prevAgents[name], agentCfg)
	if ghCapPresent {
		generalAudit += ", " + auditDetail("github_api_hourly_cap", ghCapAudit)
	}
	s.auditFromRequest(r, "config_agent_general", chatConfigViaDetail(generalAudit, viaProposal, viaClaimed, "", ""), name)
	if viaProposal != nil {
		s.chatConfigProposals.remove(viaProposal.ID)
	}
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated", "agent": name})
}

// agentGeneralAuditFields are the scalar general-section fields whose before
// and after values the config_agent_general audit line records, keyed by the
// request body field that sets them. List and nested fields (repos, keywords,
// sandbox, prompt and definition sources) are not valued here.
var agentGeneralAuditFields = []struct {
	key string
	get func(config.AgentConfig) string
}{
	{"enabled", func(a config.AgentConfig) string { return strconv.FormatBool(a.Enabled) }},
	{"onDemand", func(a config.AgentConfig) string { return strconv.FormatBool(a.OnDemand) }},
	{"clearOnKick", func(a config.AgentConfig) string { return strconv.FormatBool(a.ClearOnKick) }},
	{"continuous", func(a config.AgentConfig) string { return strconv.FormatBool(a.Continuous) }},
	{"continuousCooldown", func(a config.AgentConfig) string { return a.ContinuousCooldown.String() }},
	{"continuousBudgetPct", func(a config.AgentConfig) string { return strconv.Itoa(a.ContinuousBudgetPct) }},
	{"displayName", func(a config.AgentConfig) string { return a.DisplayName }},
	{"description", func(a config.AgentConfig) string { return a.Description }},
	{"launchCmd", func(a config.AgentConfig) string { return a.LaunchCmd }},
	{"bobSessionLabel", func(a config.AgentConfig) string { return a.Bob.SessionLabel }},
	{"staleTimeout", func(a config.AgentConfig) string { return strconv.Itoa(a.StaleTimeout) }},
	{"replicas", func(a config.AgentConfig) string { return strconv.Itoa(a.Replicas) }},
	{"restartStrategy", func(a config.AgentConfig) string { return a.RestartStrategy }},
	{"cliPinned", func(a config.AgentConfig) string { return strconv.FormatBool(a.CLIPinned) }},
	{"model", func(a config.AgentConfig) string { return a.Model }},
	{"cliPinValue", func(a config.AgentConfig) string { return a.Backend }},
	{"emoji", func(a config.AgentConfig) string { return a.Emoji }},
	{"color", func(a config.AgentConfig) string { return a.Color }},
	{"sortOrder", func(a config.AgentConfig) string { return strconv.Itoa(a.SortOrder) }},
	{"beadRole", func(a config.AgentConfig) string { return a.BeadRole }},
	{"role", func(a config.AgentConfig) string { return a.Role }},
	{"kickTemplate", func(a config.AgentConfig) string { return a.KickTemplate }},
	{"mode", func(a config.AgentConfig) string { return a.Mode }},
	{"cavemanMode", func(a config.AgentConfig) string { return a.CavemanMode }},
	{"jevMode", func(a config.AgentConfig) string { return a.JevMode }},
	{"explainMode", func(a config.AgentConfig) string { return a.ExplainMode }},
	{"headlessTurns", func(a config.AgentConfig) string { return strconv.FormatBool(a.HeadlessTurnsEnabled()) }},
	{"maxContextTokens", func(a config.AgentConfig) string { return strconv.Itoa(a.MaxContextTokens) }},
	{"autoCompactWindowTokens", func(a config.AgentConfig) string { return strconv.Itoa(a.AutoCompactWindowTokens) }},
}

// generalAuditDetail records every listed field the write changed with its
// before and after value, so a change made in the dialog can be undone from
// the audit log alone (#19788).
func generalAuditDetail(before, after config.AgentConfig) string {
	kv := []string{"section", "general"}
	for _, f := range agentGeneralAuditFields {
		if b, a := f.get(before), f.get(after); b != a {
			kv = append(kv, f.key, auditChange(b, a))
		}
	}
	return auditDetail(kv...)
}

func (s *Server) handleAgentConfigCadences(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	// Held from the first read of the current values through the save, so a
	// concurrent section write cannot interleave with this one.
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	name := r.PathValue("name")
	if _, ok := s.deps.Config.Agents[name]; !ok {
		jsonError(w, "agent not found", http.StatusNotFound)
		return
	}

	var body map[string]json.RawMessage
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	viaProposal, viaClaimed := s.chatConfigVia(r, name, "cadences", func(f string) bool { _, ok := body[f]; return ok })
	// A card Apply (#19985) is bound to its stored proposal here, under
	// agentConfigMu; without the header this is a normal dialog save.
	apply, applyOK := s.chatConfigApplyBegin(w, r, name, "cadences", body)
	if !applyOK {
		return
	}
	if apply != nil {
		w = apply.w
		defer apply.finish()
		viaProposal, viaClaimed = &apply.p, true
	}

	gov := &s.deps.Config.Governor
	cadences, err := validateCadencesBody(gov, body)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Each edited mode gets a fresh Cadences map rather than a write into the
	// shared one, so restoring the previous ModeConfig values undoes the edit.
	prevModes := make(map[string]config.ModeConfig, len(cadences))
	prevOwners := cloneCadenceOwners(gov.CadenceOwners)
	for modeName, cadence := range cadences {
		mode := gov.Modes[modeName]
		prevModes[modeName] = mode
		next := make(map[string]config.Cadence, len(mode.Cadences)+1)
		maps.Copy(next, mode.Cadences)
		next[name] = cadence
		mode.Cadences = next
		mode.ReleaseCompiledCadence(name)
		gov.Modes[modeName] = mode
		// Operator edits claim ownership so the pack apply that runs on every
		// restart (and on steady-state re-applies) cannot reconcile the cadence
		// back to the pack default — the same contract model/backend edits
		// already have (#5632).
		gov.ClaimCadenceOwnership(modeName, name)
	}

	if status, err := s.saveConfigStrict(); err != nil {
		maps.Copy(gov.Modes, prevModes)
		gov.CadenceOwners = prevOwners
		s.logger.Error("failed to persist config after cadence update", "agent", name, "error", err)
		jsonError(w, "cadences not saved: "+err.Error(), status)
		return
	}
	s.auditFromRequest(r, "config_agent_cadences", chatConfigViaDetail(cadencesAuditDetail(name, prevModes, cadences), viaProposal, viaClaimed, "", ""), name)
	// The change log the Flow panel's hourly entry draws on
	// (hivecommons/hive#28750): each cadence the write really moved, by the
	// owner who saved it.
	now := time.Now().UTC()
	for _, mode := range slices.Sorted(maps.Keys(cadences)) {
		if from, to := string(prevModes[mode].Cadences[name]), string(cadences[mode]); from != to {
			s.flowHistory().NoteChange(autobalance.FlowChange{What: name, From: from, To: to, By: autobalance.FlowChangeByOwner}, now)
		}
	}
	if viaProposal != nil {
		s.chatConfigProposals.remove(viaProposal.ID)
	}
	// The rebuild kicked here is asynchronous, so the browser's post-save
	// GET /api/status can be served the CACHED pre-mutation snapshot and
	// repaint the OLD cadence — the operator then waits for a later broadcast
	// to see their own write (#5492). minStatusSeq is the lowest StatusSeq
	// guaranteed to reflect this mutation; the dashboard raises its
	// stale-snapshot floor to it and drops anything built earlier (#4348).
	floor := s.refreshAndPersistSeq()
	// jsonResponse rather than okResponse: the latter is typed map[string]string
	// and cannot carry the numeric floor. "ok" is preserved for callers.
	jsonResponse(w, map[string]any{"ok": true, "status": "updated", "agent": name, "minStatusSeq": floor})
}

// validateCadencesBody validates every mode of a cadences write before any of
// them is applied, so a bad later entry cannot leave earlier modes changed in
// memory (#19847). It returns the normalised cadence per mode and changes no
// shared state. Every error is a 400.
func validateCadencesBody(gov *config.GovernorConfig, body map[string]json.RawMessage) (map[string]config.Cadence, error) {
	cadences := make(map[string]config.Cadence, len(body))
	for modeName, raw := range body {
		if _, ok := gov.Modes[modeName]; !ok {
			return nil, fmt.Errorf("unknown governor mode %q", modeName)
		}
		var seconds int64
		var cadence config.Cadence
		if err := json.Unmarshal(raw, &seconds); err == nil {
			if seconds <= 0 {
				cadence = "pause"
			} else {
				cadence = config.Cadence(formatCadenceDuration(seconds))
			}
		} else if err := json.Unmarshal(raw, &cadence); err != nil {
			return nil, errors.New("invalid cadence for " + modeName + ": must be seconds, interval string, or schedule object")
		}
		if err := cadence.Validate(); err != nil {
			return nil, errors.New("invalid cadence for " + modeName + ": " + err.Error())
		}
		if cadence.Mode() == config.CadenceModeInterval && cadence.IsPaused() {
			cadence = "pause"
		}
		cadences[modeName] = cadence
	}
	return cadences, nil
}

// auditUnset stands in for a value that was not set, in before/after audit
// details.
const auditUnset = "(unset)"

// auditChange formats one before/after pair for an audit detail.
func auditChange(before, after string) string {
	if before == "" {
		before = auditUnset
	}
	if after == "" {
		after = auditUnset
	}
	return before + " -> " + after
}

// cadencesAuditDetail records each written mode with agent name's cadence
// before and after the write, in mode order, so a change can be undone from
// the audit log alone (#19788).
func cadencesAuditDetail(name string, prevModes map[string]config.ModeConfig, cadences map[string]config.Cadence) string {
	kv := []string{"section", "cadences"}
	for _, mode := range slices.Sorted(maps.Keys(cadences)) {
		kv = append(kv, mode, auditChange(string(prevModes[mode].Cadences[name]), string(cadences[mode])))
	}
	return auditDetail(kv...)
}

// cloneCadenceOwners deep-copies the governor's cadence ownership markers so a
// failed cadence save can restore them.
func cloneCadenceOwners(owners map[string]map[string]string) map[string]map[string]string {
	if owners == nil {
		return nil
	}
	out := make(map[string]map[string]string, len(owners))
	for mode, agents := range owners {
		out[mode] = maps.Clone(agents)
	}
	return out
}

// agentModelsBody is the PUT /api/config/agent/{name}/models request.
type agentModelsBody struct {
	Backend string `json:"backend"`
	Model   string `json:"model"`
	// ClearModel is an explicit reset to the backend default, sent as
	// "model": null (an empty or absent model means "leave unchanged").
	ClearModel bool `json:"-"`
	// A pointer so "clear the effort" (explicit "") and "leave it
	// unchanged" (field absent) stay distinguishable: Backend/Model
	// above treat "" as unchanged, but empty is a meaningful effort
	// value (the backend's own default).
	ReasoningEffort *string `json:"reasoning_effort"`
}

func (b *agentModelsBody) UnmarshalJSON(data []byte) error {
	var raw struct {
		Backend         string          `json:"backend"`
		Model           json.RawMessage `json:"model"`
		ReasoningEffort *string         `json:"reasoning_effort"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*b = agentModelsBody{Backend: raw.Backend, ReasoningEffort: raw.ReasoningEffort}
	if len(raw.Model) == 0 {
		return nil
	}
	if string(raw.Model) == "null" {
		b.ClearModel = true
		return nil
	}
	return json.Unmarshal(raw.Model, &b.Model)
}

// clearsModel reports whether the body asks for the backend default model:
// "model": null or "model": "default".
func (b agentModelsBody) clearsModel() bool {
	return b.ClearModel || strings.EqualFold(strings.TrimSpace(b.Model), "default")
}

// agentModelsUpdate is a validated models write: the agent config to store,
// and the backend and model the agent launches with before and after it, live
// overrides included. A caller that checks a change (the chat proposal check,
// #19788) sees exactly the values the endpoint applies.
type agentModelsUpdate struct {
	Cfg                                         config.AgentConfig
	PrevBackend, PrevModel                      string
	EffectiveBackend, EffectiveModel            string
	ModelWarning                                string
	ModelChanged, BackendChanged, EffortChanged bool
}

// validateModelsBody validates a models write for agent name in full and
// returns the normalised result. It changes no shared state: the returned
// config is a copy, and the handler stores it only after every check passed.
// Every error is a 400.
func (s *Server) validateModelsBody(name string, agentCfg config.AgentConfig, body agentModelsBody) (agentModelsUpdate, error) {
	// What the agent LAUNCHES with is not agentCfg alone: launchInTmux
	// prefers a live ModelOverride/BackendOverride (set by the card
	// dropdowns via /api/model and /api/switch, by a pin, or by the
	// governor's auto-selection) over Config.Model/Backend. Compare the
	// request against those effective values so a change is detected — and
	// applied — even when the config field already matched (#7374).
	prevModel, prevBackend := agentCfg.Model, agentCfg.Backend
	liveModelOverride := ""
	if proc, err := s.deps.AgentMgr.GetStatus(name); err == nil && proc != nil {
		if proc.ModelOverride != "" {
			prevModel = proc.ModelOverride
			liveModelOverride = proc.ModelOverride
		}
		if proc.BackendOverride != "" {
			prevBackend = proc.BackendOverride
		}
	}
	u := agentModelsUpdate{PrevBackend: prevBackend, PrevModel: prevModel, EffectiveBackend: prevBackend, EffectiveModel: prevModel}

	// Operator edits claim ownership so the pack apply that runs on every
	// restart cannot reconcile the choice back to the pack default.
	if body.Backend != "" {
		backend := sanitizeString(body.Backend)
		// Refuse an unsupported backend HERE, at set time, with a message that
		// names what is valid. Without this the value is persisted happily and
		// the failure surfaces hours later as "unknown backend: <x>" on the
		// kick path, with the agent silently never launching.
		if err := s.deps.Config.Governor.ValidateBackend(backend); err != nil {
			return agentModelsUpdate{}, err
		}
		if !s.deps.Config.BackendAllowed(backend) {
			return agentModelsUpdate{}, fmt.Errorf("backend %q is disabled on this spoke by the backends allow/deny list in hive.yaml", backend)
		}
		agentCfg.Backend = backend
		agentCfg.BackendOwner = config.FieldOwnerOperator
		s.reconcileLaunchCmdForBackend(name, &agentCfg)
		u.EffectiveBackend = agentCfg.Backend
		u.BackendChanged = backend != prevBackend
	}
	modelWarning := ""
	clearModel := body.clearsModel()
	if clearModel {
		// Back to the backend default: drop the saved model and the live
		// override, and hand ownership back so the choice is not pinned.
		agentCfg.Model = ""
		agentCfg.ModelOwner = config.FieldOwnerPack
		u.EffectiveModel = ""
		u.ModelChanged = prevModel != ""
	} else if body.Model != "" {
		model := sanitizeString(body.Model)
		// Refuse an id the effective backend's CLI is certain to reject
		// (a dotted claude-… id on claude), and only warn about a
		// well-formed id hive's list does not know — it may be newer than
		// the list. Without this the save succeeded and the agent then
		// restart-looped on "There's an issue with the selected model".
		if err := malformedModelIDError(u.EffectiveBackend, model); err != nil {
			return agentModelsUpdate{}, err
		}
		modelWarning = s.unknownModelIDWarning(u.EffectiveBackend, model)
		agentCfg.Model = model
		agentCfg.ModelOwner = config.FieldOwnerOperator
		u.EffectiveModel = agentCfg.Model
		u.ModelChanged = agentCfg.Model != prevModel
	}
	// A backend change with no model in the request keeps the saved model,
	// so re-spell it for the new backend: the Copilot spelling
	// claude-sonnet-5.5 is refused by the Claude CLI, and a model the new
	// backend cannot run at all is cleared rather than kept.
	if u.BackendChanged && body.Model == "" && agentCfg.Model != "" {
		respelled, ok := crux.ModelForBackend(agentCfg.Model, u.EffectiveBackend)
		if !ok {
			modelWarning = fmt.Sprintf("model %q cannot run on the %s backend, so it was cleared and the agent launches on the backend's default model; pick a %s model to choose one.",
				agentCfg.Model, u.EffectiveBackend, u.EffectiveBackend)
		}
		agentCfg.Model = respelled
		u.EffectiveModel = agentCfg.Model
	}
	// Once this request names a backend or a model, the saved config is what
	// the agent must launch with. A live model override that still differs
	// (left by a card dropdown, a pin, or a boot replay of hive-state) would
	// otherwise keep winning at launch and be persisted again, so the
	// operator's write never took effect: a PUT carrying only the backend the
	// agent already ran on left a stale override in place with no restart.
	if (body.Backend != "" || body.Model != "" || clearModel) && liveModelOverride != "" && liveModelOverride != agentCfg.Model {
		u.ModelChanged = true
		u.EffectiveModel = agentCfg.Model
	}
	u.ModelWarning = modelWarning
	if body.ReasoningEffort != nil {
		effort := sanitizeString(*body.ReasoningEffort)
		// Same set-time rejection rationale as ValidateBackend above: an
		// unsupported effort persisted happily would surface hours later as
		// a broken launch command. Validated against the backend/model the
		// agent will actually launch with, including values set in this
		// same request. omp is per-model, not backend-wide.
		if err := s.validateAgentReasoningEffort(u.EffectiveBackend, u.EffectiveModel, effort); err != nil {
			return agentModelsUpdate{}, err
		}
		u.EffortChanged = effort != agentCfg.ReasoningEffort
		agentCfg.ReasoningEffort = effort
	}
	u.Cfg = agentCfg
	return u, nil
}

func (s *Server) handleAgentConfigModels(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	name := r.PathValue("name")
	var body agentModelsBody
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	// Held from the first read of the current values through the save, so a
	// concurrent section write cannot interleave with this one.
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	agentCfg, ok := s.deps.Config.Agents[name]
	if !ok {
		jsonError(w, "agent not found", http.StatusNotFound)
		return
	}

	viaProposal, viaClaimed := s.chatConfigVia(r, name, "models", func(f string) bool {
		return (f == "model" && body.Model != "") || (f == "reasoning_effort" && body.ReasoningEffort != nil)
	})
	// A card Apply (#19985) is bound to its stored proposal here, under
	// agentConfigMu; without the header this is a normal dialog save.
	apply, applyOK := s.chatConfigApplyBegin(w, r, name, "models", chatConfigModelsBodyJSON(body))
	if !applyOK {
		return
	}
	if apply != nil {
		w = apply.w
		defer apply.finish()
		viaProposal, viaClaimed = &apply.p, true
	}

	u, err := s.validateModelsBody(name, agentCfg, body)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	agentCfg = u.Cfg
	modelWarning := u.ModelWarning
	prevCfg := s.deps.Config.Agents[name]
	s.deps.Config.Agents[name] = agentCfg

	// The reconcile above guarantees no backend/launch_cmd contradiction
	// reaches the save guard, so a failure here is an I/O problem or a hive
	// with nothing writable. Report it and restore the previous config rather
	// than answer 200 for a change that is gone on the next restart (#19847).
	if status, err := s.saveConfigStrict(); err != nil {
		s.deps.Config.Agents[name] = prevCfg
		s.logger.Error("failed to persist config after model update", "agent", name, "error", err)
		jsonError(w, "model/method choice for "+name+" not saved: "+err.Error(), status)
		return
	}
	s.persistAgentModelsOverlay(name, agentCfg)

	// Sync updated backend/model into the agent process so status builders
	// reflect the change without requiring a restart.
	if err := s.updateAgentProcessConfig(name, agentCfg); err != nil {
		s.logger.Warn("failed to sync agent config to process", "agent", name, "error", err)
	}
	viaBefore, viaAfter := "", ""
	if viaProposal != nil {
		switch viaProposal.Field {
		case "model":
			viaBefore, viaAfter = u.PrevModel, u.EffectiveModel
		case "reasoning_effort":
			viaBefore, viaAfter = prevCfg.ReasoningEffort, agentCfg.ReasoningEffort
		}
	}
	s.auditFromRequest(r, "config_agent_models", chatConfigViaDetail(auditDetail("backend", agentCfg.Backend, "model", agentCfg.Model, "reasoning_effort", agentCfg.ReasoningEffort), viaProposal, viaClaimed, viaBefore, viaAfter), name)
	if viaProposal != nil {
		s.chatConfigProposals.remove(viaProposal.ID)
	}

	resp := withModelWarning(map[string]any{"ok": true, "status": "updated", "agent": name, "applied": true, "restarted": false}, modelWarning)
	s.noteModelIDNormalization(name, modelWarning)
	if restarted, restartErr := s.applyAgentModelsToRuntime(r, name, agentCfg, u); restartErr != nil {
		resp["status"] = "updated; applied to the launch configuration but the restart failed — restart the agent to pick it up"
		resp["restart_error"] = restartErr.Error()
	} else if restarted {
		resp["restarted"] = true
	}
	s.propagateModelsUpdate(name, agentCfg, u)
	resp["minStatusSeq"] = s.refreshAndPersistSeq()
	jsonResponse(w, resp)
}

func (s *Server) handleAgentConfigPipeline(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	name := r.PathValue("name")
	if _, ok := s.deps.Config.Agents[name]; !ok {
		jsonError(w, "agent not found", http.StatusNotFound)
		return
	}

	var body map[string]bool
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	s.pipelineMu.Lock()
	s.agentPipelines[name] = body
	s.pipelineMu.Unlock()

	s.auditFromRequest(r, "config_agent_pipeline", auditDetail("section", "pipeline"), name)
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated", "agent": name})
}

func (s *Server) handleAgentConfigHooks(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	name := r.PathValue("name")
	if _, ok := s.deps.Config.Agents[name]; !ok {
		jsonError(w, "agent not found", http.StatusNotFound)
		return
	}

	var body map[string][]any
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	s.hooksMu.Lock()
	s.agentHooks[name] = body
	s.hooksMu.Unlock()

	s.auditFromRequest(r, "config_agent_hooks", auditDetail("section", "hooks"), name)
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated", "agent": name})
}

func (s *Server) handleAgentConfigRestrictions(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	// Held through the file write, matching the sibling section handlers
	// (general, cadences, models, channels), so a concurrent section save
	// cannot interleave with this one.
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	name := r.PathValue("name")
	if _, ok := s.deps.Config.Agents[name]; !ok {
		jsonError(w, "agent not found", http.StatusNotFound)
		return
	}

	var body struct {
		Agent []restriction `json:"agent"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	restFile := filepath.Join(agentStatsDataDir, name, "restrictions.conf")
	_ = os.MkdirAll(filepath.Join(agentStatsDataDir, name), 0o755)

	var lines []string
	for _, r := range body.Agent {
		pattern := strings.ReplaceAll(r.Pattern, "\n", "")
		pattern = strings.ReplaceAll(pattern, "\r", "")
		reason := strings.ReplaceAll(r.Reason, "\n", "")
		reason = strings.ReplaceAll(reason, "\r", "")
		line := pattern
		if reason != "" {
			line += "|" + reason
		}
		lines = append(lines, line)
	}
	if err := atomicfile.WriteFile(restFile, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		s.logger.Warn("restrictions file write failed", "error", err)
	}

	s.auditFromRequest(r, "config_agent_restrictions", auditDetail("section", "restrictions"), name)
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated", "agent": name})
}

func (s *Server) handleAgentConfigStats(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	// Held through the file write, matching the sibling section handlers
	// (general, cadences, models, channels), so a concurrent section save
	// cannot interleave with this one.
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	name := r.PathValue("name")
	if _, ok := s.deps.Config.Agents[name]; !ok {
		jsonError(w, "agent not found", http.StatusNotFound)
		return
	}

	var body struct {
		Stats []any `json:"stats"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	statsFile := agentStatsPath(name)
	_ = os.MkdirAll(filepath.Dir(statsFile), 0o755)

	data, err := json.Marshal(body)
	if err == nil {
		if err := atomicfile.WriteFile(statsFile, data, 0o644); err != nil {
			s.logger.Warn("stats file write failed", "error", err)
		}
	}

	s.auditFromRequest(r, "config_agent_stats", auditDetail("section", "stats"), name)
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated", "agent": name})
}

func (s *Server) handleAgentConfigChannels(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	name := r.PathValue("name")
	agentCfg, ok := s.deps.Config.Agents[name]
	if !ok {
		jsonError(w, "agent not found", http.StatusNotFound)
		return
	}

	var body struct {
		Channels []config.ChannelConfig `json:"channels"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	// Fail fast on channel types with no trigger runtime (#5591): persisting
	// them would validate a config that silently never kicks the agent.
	if err := config.ValidateChannels(name, body.Channels); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	agentCfg.Channels = body.Channels
	s.deps.Config.Agents[name] = agentCfg
	s.auditFromRequest(r, "config_agent_channels", auditDetail("section", "channels"), name)
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated", "agent": name})
}

func (s *Server) handleAgentConfigTools(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	name := r.PathValue("name")
	agentCfg, ok := s.deps.Config.Agents[name]
	if !ok {
		jsonError(w, "agent not found", http.StatusNotFound)
		return
	}

	var body config.ToolsConfig
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	agentCfg.Tools = &body
	s.deps.Config.Agents[name] = agentCfg
	s.auditFromRequest(r, "config_agent_tools", auditDetail("section", "tools"), name)
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated", "agent": name})
}

func (s *Server) handleAgentConfigConnections(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	name := r.PathValue("name")
	agentCfg, ok := s.deps.Config.Agents[name]
	if !ok {
		jsonError(w, "agent not found", http.StatusNotFound)
		return
	}

	var body struct {
		Connections []config.ConnectionConfig `json:"connections"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	agentCfg.Connections = body.Connections
	s.deps.Config.Agents[name] = agentCfg
	s.auditFromRequest(r, "config_agent_connections", auditDetail("section", "connections"), name)
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated", "agent": name})
}

const maskedSecret = "***"

func maskConnectionAuth(conns []config.ConnectionConfig) []config.ConnectionConfig {
	if len(conns) == 0 {
		return conns
	}
	result := make([]config.ConnectionConfig, len(conns))
	copy(result, conns)
	for i, c := range result {
		result[i].URI = uriWithoutTokenQuery(c.URI)
		if c.Auth != nil {
			masked := *c.Auth
			if masked.EnvVar != "" {
				masked.EnvVar = masked.EnvVar + " (" + maskedSecret + ")"
			}
			result[i].Auth = &masked
		}
	}
	return result
}

func uriWithoutTokenQuery(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return raw
	}
	q := u.Query()
	if !q.Has(taskmcp.TokenQueryParam) {
		return raw
	}
	q.Del(taskmcp.TokenQueryParam)
	u.RawQuery = q.Encode()
	return u.String()
}

func (s *Server) handleAgentPrompt(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := s.deps.Config.Agents[name]; !ok {
		jsonError(w, "agent not found", http.StatusNotFound)
		return
	}

	rawParam := r.URL.Query().Get("raw")
	var template string
	if rawParam == "1" {
		template = s.loadPromptTemplateRaw(name)
	} else {
		template = s.loadPromptTemplate(name)
	}

	const repoBaseURL = "https://github.com/hivecommons/hive/blob/HEAD/"
	sourceFiles := []map[string]string{}

	templateName := ""
	if ac, ok := s.deps.Config.Agents[name]; ok && ac.KickTemplate != "" {
		templateName = ac.KickTemplate
	}
	if templateName == "" {
		templateName = name + ".md"
	}

	// Only link to a repo path that exists (hivecommons/hive#7390). The
	// editor used to render "src/pkg/policies/defaults/<kick_template>" for
	// whatever name was configured, and the link 404'd for a dangling one —
	// the operator's first clue that anything was wrong, and a misleading
	// one (it read as "the file was removed", not "it never existed").
	_, embeddedErr := policies.DefaultPolicies.ReadFile("defaults/" + templateName)
	src := map[string]string{
		"label": "Kick template",
		"path":  "src/pkg/policies/defaults/" + templateName,
		"note":  "kick_template: " + templateName,
	}
	if embeddedErr == nil {
		src["url"] = repoBaseURL + "src/pkg/policies/defaults/" + templateName
	} else {
		src["note"] = "kick_template: " + templateName + " — not shipped in pkg/policies/defaults (no repo link)"
	}
	sourceFiles = append(sourceFiles, src)

	resp := map[string]interface{}{
		"agent":       name,
		"prompt":      template,
		"sourceFiles": sourceFiles,
		// templateFile: whether the editor shows a user override or the
		// shipped default, and where a Save writes (#13005).
		"templateFile": promptTemplateFileStatus(templateName),
	}
	// template: how the configured kick_template actually resolves, from the
	// scheduler's own chain, so the editor can say "template not found:
	// review.md — kicks fall back to <source>" instead of showing an empty
	// box that looks like a lost file and, once typed into and saved,
	// becomes a live override.
	if s.deps.Scheduler != nil {
		resp["template"] = s.deps.Scheduler.ResolveTemplate(name)
	}
	jsonResponse(w, resp)
}

// loadPromptTemplateRaw returns the raw template content without variable substitution.
func (s *Server) loadPromptTemplateRaw(name string) string {
	templateName := ""
	if s.deps != nil && s.deps.Config != nil {
		if ac, ok := s.deps.Config.Agents[name]; ok && ac.KickTemplate != "" {
			templateName = ac.KickTemplate
		}
	}
	if templateName == "" {
		templateName = name + ".md"
	}

	paths := []string{
		fmt.Sprintf("/data/policies/examples/kubestellar/agents/%s", templateName),
	}
	if s.deps != nil && s.deps.Config != nil {
		policyDir := s.deps.Config.Policies.LocalDir
		if policyDir != "" {
			paths = append(paths,
				fmt.Sprintf("%s/examples/kubestellar/agents/%s", policyDir, templateName),
				fmt.Sprintf("%s/%s%s", policyDir, s.deps.Config.Policies.Path, templateName),
			)
		}
	}
	// Check the user-saved templates first: the writable override (written
	// when the shipped copy is read-only, #13005), then the save dir.
	for _, userPath := range []string{
		filepath.Join(promptTemplateOverrideDir, templateName),
		filepath.Join(promptTemplateSaveDir, templateName),
	} {
		if data, err := os.ReadFile(userPath); err == nil {
			return string(data)
		}
	}
	for _, p := range paths {
		if data, err := os.ReadFile(p); err == nil {
			return string(data)
		}
	}
	if data, err := policies.DefaultPolicies.ReadFile("defaults/" + templateName); err == nil {
		return string(data)
	}
	return ""
}

const defaultPromptTemplateSaveDir = "/data/policies"

// promptTemplateSaveDir is the durable location for operator-saved and baked
// prompt templates. Tests redirect it before any server is constructed so a
// prompt-save exercise cannot overwrite a live template on a hive host.
var promptTemplateSaveDir = defaultPromptTemplateSaveDir

// promptTemplateOverrideDir receives a saved template when the copy in
// promptTemplateSaveDir cannot be written in place — on a hosted hive the
// shipped/seeded /data/policies files can be read-only or owned by another uid
// (hivecommons/hive#13005). The scheduler probes the same directory first at
// kick time (policies.UserOverrideDir). Tests redirect it like
// promptTemplateSaveDir.
var promptTemplateOverrideDir = policies.UserOverrideDir

// promptTemplateFile tells the editor which file it is showing and where a
// Save will land, so a read-only shipped template is identified up front.
type promptTemplateFile struct {
	// Path is the on-disk file the editor content came from ("" when it is
	// served from the embedded defaults).
	Path string `json:"path,omitempty"`
	// Override is true when Path is a user override in the override dir.
	Override bool `json:"override"`
	// ReadOnly is true when the shipped/default copy cannot be written in
	// place, so saves go to the override dir instead.
	ReadOnly bool `json:"readOnly"`
	// DefaultPath is the shipped/default location in the policies dir.
	DefaultPath string `json:"defaultPath"`
	// SavePath is where the next Save will write.
	SavePath string `json:"savePath"`
}

// isUnwritableErr reports whether err means the path cannot be written by
// this process (permission denied or a read-only filesystem), as opposed to a
// transient or unrelated failure.
func isUnwritableErr(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS)
}

// promptTemplateFileStatus describes templateName's on-disk state. It opens
// the default copy for writing (without truncating) to detect a read-only file
// rather than guessing from mode bits, which ignore ownership and mounts.
func promptTemplateFileStatus(templateName string) promptTemplateFile {
	overridePath := filepath.Join(promptTemplateOverrideDir, templateName)
	defaultPath := filepath.Join(promptTemplateSaveDir, templateName)
	st := promptTemplateFile{DefaultPath: defaultPath, SavePath: defaultPath}
	if f, err := os.OpenFile(defaultPath, os.O_WRONLY, 0); err == nil {
		_ = f.Close()
	} else if isUnwritableErr(err) {
		st.ReadOnly = true
		st.SavePath = overridePath
	}
	switch {
	case fileExists(overridePath):
		st.Path, st.Override, st.SavePath = overridePath, true, overridePath
	case fileExists(defaultPath):
		st.Path = defaultPath
	}
	return st
}

// writePromptTemplate saves content for templateName. An existing override is
// updated in place (it shadows the default, so writing the default would be
// invisible). Otherwise the default copy is written, falling back to the
// override dir when that copy or its directory is not writable (#13005).
func writePromptTemplate(templateName string, content []byte) (savePath string, override bool, err error) {
	overridePath := filepath.Join(promptTemplateOverrideDir, templateName)
	writeOverride := func() error {
		if err := os.MkdirAll(promptTemplateOverrideDir, 0o755); err != nil {
			return err
		}
		return os.WriteFile(overridePath, content, 0o644)
	}
	if fileExists(overridePath) {
		if err := writeOverride(); err != nil {
			return overridePath, true, err
		}
		return overridePath, true, nil
	}

	defaultPath := filepath.Join(promptTemplateSaveDir, templateName)
	defaultErr := os.MkdirAll(promptTemplateSaveDir, 0o755)
	if defaultErr == nil {
		defaultErr = os.WriteFile(defaultPath, content, 0o644)
	}
	if defaultErr == nil {
		return defaultPath, false, nil
	}
	if !isUnwritableErr(defaultErr) {
		return defaultPath, false, defaultErr
	}
	if err := writeOverride(); err != nil {
		return overridePath, true, fmt.Errorf("%s is read-only (%v) and the writable override %s could not be written either: %w", defaultPath, defaultErr, overridePath, err)
	}
	return overridePath, true, nil
}

func (s *Server) handleAgentPromptSave(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	name := r.PathValue("name")
	if _, ok := s.deps.Config.Agents[name]; !ok {
		jsonError(w, "agent not found", http.StatusNotFound)
		return
	}

	var body struct {
		Template string `json:"template"`
		// PromptSource + KeepLinked let the Prompt Template tab import the kick
		// prompt from a GitHub repo. When PromptSource is set:
		//   - KeepLinked=true  → persist prompt_source (live: resolved at kick time)
		//   - KeepLinked=false → FetchOnce + bake into the template file, and CLEAR
		//     any existing prompt_source so the prompt is a plain, unlinked copy.
		// When PromptSource is nil this behaves exactly as before (save inline text).
		PromptSource *struct {
			Owner string `json:"owner"`
			Repo  string `json:"repo"`
			Path  string `json:"path"`
			Ref   string `json:"ref"`
		} `json:"promptSource"`
		KeepLinked bool `json:"keepLinked"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body: "+err.Error(), http.StatusBadRequest)
		return
	}

	agentCfg := s.deps.Config.Agents[name]

	// Repo-sourced prompt import (Prompt Template tab).
	if body.PromptSource != nil {
		ps := &config.PromptSourceConfig{
			Type:  "github",
			Owner: sanitizeString(body.PromptSource.Owner),
			Repo:  sanitizeString(body.PromptSource.Repo),
			Path:  sanitizeString(body.PromptSource.Path),
			Ref:   sanitizeString(body.PromptSource.Ref),
		}
		if !ps.IsSet() {
			jsonError(w, "prompt source: owner, repo, and path are all required", http.StatusBadRequest)
			return
		}
		agentCfg.PromptSource = ps
		// bakePromptSource validates against the seed-only allowlist (rejecting a
		// non-allowlisted repo server-side), fetches once, writes the baked prompt
		// to the template file, and repoints KickTemplate.
		if err := s.bakePromptSource(r.Context(), name, &agentCfg); err != nil {
			jsonError(w, "prompt source: "+err.Error(), http.StatusBadRequest)
			return
		}
		if !body.KeepLinked {
			// Bake-only: the prompt is now a plain copy on disk; drop the live link.
			agentCfg.PromptSource = nil
		}
		s.deps.Config.Agents[name] = agentCfg
		if err := s.saveConfig(); err != nil {
			s.logger.Error("failed to persist config after prompt import", "agent", name, "error", err)
		}
		if agentsDir := s.deps.Config.Data.AgentsDir; agentsDir != "" {
			if err := config.SaveAgentFile(agentsDir, name, agentCfg); err != nil {
				s.logger.Error("failed to persist agent overlay after prompt import", "agent", name, "error", err)
			}
		}
		s.refreshAndPersist()
		s.auditFromRequest(r, "config_agent_prompt", auditDetail("section", "prompt"), name)
		s.logger.Info("prompt imported from repo", "agent", name, "linked", body.KeepLinked)
		okResponse(w, map[string]string{"status": "imported", "agent": name, "kickTemplate": agentCfg.KickTemplate})
		return
	}

	templateFileName := name + ".md"
	if agentCfg.KickTemplate != "" {
		templateFileName = agentCfg.KickTemplate
	}

	savePath, override, err := writePromptTemplate(templateFileName, []byte(body.Template))
	if err != nil {
		jsonError(w, "failed to save template: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Point the agent's KickTemplate to the saved file
	agentCfg.KickTemplate = templateFileName
	s.deps.Config.Agents[name] = agentCfg

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after template save", "agent", name, "error", err)
	}
	s.refreshAndPersist()

	s.auditFromRequest(r, "config_agent_prompt", auditDetail("section", "prompt"), name)
	s.logger.Info("prompt template saved", "agent", name, "path", savePath, "override", override)
	jsonResponse(w, map[string]any{"ok": true, "status": "saved", "path": savePath, "override": override})
}

const exportAPIVersion = "hive.kubestellar.io/v1"

const exportKind = "AgentDefinition"

func (s *Server) handleAgentExport(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	agentCfg, ok := s.deps.Config.Agents[name]
	if !ok {
		jsonError(w, "agent not found", http.StatusNotFound)
		return
	}

	rawTemplate := s.loadPromptTemplateRaw(name)

	includeRepos := true
	if agentCfg.IncludeRepos != nil {
		includeRepos = *agentCfg.IncludeRepos
	}

	// Collect cadences from governor modes
	cadences := map[string]string{}
	for modeName, modeCfg := range s.deps.Config.Governor.Modes {
		if c, ok := modeCfg.Cadences[name]; ok {
			cadences[modeName] = c.String()
		}
	}

	yamlContent := s.buildExportYAML(name, agentCfg, cadences, includeRepos, rawTemplate)

	accept := r.Header.Get("Accept")
	if strings.Contains(accept, "text/yaml") || strings.Contains(accept, "application/yaml") {
		w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s.yaml", name))
		_, _ = w.Write([]byte(yamlContent))
		return
	}

	jsonResponse(w, map[string]interface{}{
		"name": name,
		"yaml": yamlContent,
	})
}

func (s *Server) buildExportYAML(name string, cfg config.AgentConfig, cadences map[string]string, includeRepos bool, promptTemplate string) string {
	var b strings.Builder

	b.WriteString(fmt.Sprintf("apiVersion: %s\n", exportAPIVersion))
	b.WriteString(fmt.Sprintf("kind: %s\n", exportKind))
	b.WriteString("metadata:\n")
	b.WriteString(fmt.Sprintf("  name: %s\n", name))
	if cfg.DisplayName != "" {
		b.WriteString(fmt.Sprintf("  displayName: %q\n", cfg.DisplayName))
	}
	if cfg.Description != "" {
		b.WriteString(fmt.Sprintf("  description: %q\n", cfg.Description))
	}
	if cfg.Emoji != "" {
		b.WriteString(fmt.Sprintf("  emoji: %q\n", cfg.Emoji))
	}
	if cfg.Color != "" {
		b.WriteString(fmt.Sprintf("  color: %q\n", cfg.Color))
	}
	hasNewFeatures := len(cfg.Channels) > 0 || cfg.Tools != nil || len(cfg.Connections) > 0
	if hasNewFeatures {
		b.WriteString("  specVersion: 1\n")
	}
	b.WriteString("spec:\n")
	b.WriteString(fmt.Sprintf("  backend: %s\n", valueOrDefault(cfg.Backend, "copilot")))
	if cfg.Model != "" {
		b.WriteString(fmt.Sprintf("  model: %s\n", cfg.Model))
	}
	if cfg.Role != "" {
		b.WriteString(fmt.Sprintf("  role: %s\n", cfg.Role))
	}
	if cfg.Mode != "" {
		b.WriteString(fmt.Sprintf("  mode: %s\n", cfg.Mode))
	}
	b.WriteString(fmt.Sprintf("  sortOrder: %d\n", cfg.SortOrder))
	b.WriteString(fmt.Sprintf("  beadRole: %s\n", cfg.GetBeadRole()))
	b.WriteString(fmt.Sprintf("  staleTimeout: %d\n", cfg.StaleTimeout))
	b.WriteString(fmt.Sprintf("  restartStrategy: %s\n", valueOrDefault(cfg.RestartStrategy, "immediate")))
	b.WriteString(fmt.Sprintf("  clearOnKick: %t\n", cfg.ClearOnKick))
	b.WriteString(fmt.Sprintf("  includeRepos: %t\n", includeRepos))

	if len(cfg.LaneKeywords) > 0 {
		b.WriteString("  laneKeywords:\n")
		for _, kw := range cfg.LaneKeywords {
			b.WriteString(fmt.Sprintf("    - %s\n", kw))
		}
	}
	if len(cfg.DetectKeywords) > 0 {
		b.WriteString("  detectKeywords:\n")
		for _, kw := range cfg.DetectKeywords {
			b.WriteString(fmt.Sprintf("    - %s\n", kw))
		}
	}
	if len(cfg.Aliases) > 0 {
		b.WriteString("  aliases:\n")
		for _, a := range cfg.Aliases {
			b.WriteString(fmt.Sprintf("    - %s\n", a))
		}
	}

	if len(cfg.Channels) > 0 {
		b.WriteString("  channels:\n")
		for _, ch := range cfg.Channels {
			b.WriteString(fmt.Sprintf("    - type: %s\n", ch.Type))
			if ch.Enabled != nil {
				b.WriteString(fmt.Sprintf("      enabled: %t\n", *ch.Enabled))
			}
		}
	}

	if cfg.Tools != nil {
		b.WriteString("  tools:\n")
		if cfg.Tools.Preset != "" {
			b.WriteString(fmt.Sprintf("    preset: %s\n", cfg.Tools.Preset))
		}
		// The allowlist rides the export too: it is part of the portable
		// agent definition (AGENT-DEFINITION.md, hivecommons/hive#26696) and
		// is enforced at launch, so an export that dropped it would
		// re-import as an agent whose CLI starts with the full default tool
		// set. Quoted like the rule patterns below: the in-memory config the
		// dashboard serves can bypass load validation.
		if len(cfg.Tools.Allow) > 0 {
			b.WriteString("    allow:\n")
			for _, name := range cfg.Tools.Allow {
				b.WriteString(fmt.Sprintf("      - %q\n", name))
			}
		}
		if len(cfg.Tools.Rules) > 0 {
			b.WriteString("    rules:\n")
			for _, r := range cfg.Tools.Rules {
				b.WriteString(fmt.Sprintf("      - pattern: %q\n", r.Pattern))
				b.WriteString(fmt.Sprintf("        action: %s\n", r.Action))
				if r.Reason != "" {
					b.WriteString(fmt.Sprintf("        reason: %q\n", r.Reason))
				}
			}
		}
	}

	if len(cfg.Connections) > 0 {
		b.WriteString("  connections:\n")
		for _, c := range maskConnectionAuth(cfg.Connections) {
			b.WriteString(fmt.Sprintf("    - name: %s\n", c.Name))
			b.WriteString(fmt.Sprintf("      type: %s\n", c.Type))
			if c.URI != "" {
				b.WriteString(fmt.Sprintf("      uri: %q\n", c.URI))
			}
			if c.EnvName != "" {
				b.WriteString(fmt.Sprintf("      env_name: %s\n", c.EnvName))
			}
			if c.Auth != nil {
				b.WriteString("      auth:\n")
				b.WriteString(fmt.Sprintf("        type: %s\n", c.Auth.Type))
				if c.Auth.EnvVar != "" {
					b.WriteString(fmt.Sprintf("        env_var: %s\n", c.Auth.EnvVar))
				}
				if c.Auth.File != "" {
					b.WriteString(fmt.Sprintf("        file: %s\n", c.Auth.File))
				}
			}
			if len(c.Options) > 0 {
				b.WriteString("      options:\n")
				for k, v := range c.Options {
					b.WriteString(fmt.Sprintf("        %s: %q\n", k, v))
				}
			}
		}
	}

	if len(cadences) > 0 {
		b.WriteString("  cadences:\n")
		modeOrder := []string{"idle", "quiet", "busy", "surge"}
		for _, mode := range modeOrder {
			if c, ok := cadences[mode]; ok {
				if strings.Contains(c, "\n") {
					b.WriteString(fmt.Sprintf("    %s:\n", mode))
					for _, line := range strings.Split(c, "\n") {
						if strings.TrimSpace(line) == "" {
							continue
						}
						b.WriteString("      " + line + "\n")
					}
				} else {
					b.WriteString(fmt.Sprintf("    %s: %s\n", mode, c))
				}
			}
		}
	}

	if promptTemplate != "" {
		b.WriteString("  promptTemplate: |\n")
		for _, line := range strings.Split(promptTemplate, "\n") {
			b.WriteString("    " + line + "\n")
		}
	}

	return b.String()
}

func valueOrDefault(v, dflt string) string {
	if v != "" {
		return v
	}
	return dflt
}

// statSourcesFor returns the stat sources the Stats tab may offer an agent.
// agentCfg == nil means unscoped (every source).
func statSourcesFor(agentCfg *config.AgentConfig) map[string]any {
	sources := map[string]any{
		"status": map[string]any{
			"label":  "Repo Status",
			"fields": []string{"actionableCount", "openPrCount", "mergeableCount"},
		},
		"agentMetrics": map[string]any{
			"label": "Agent Metrics",
			"fields": []string{
				"stars", "forks", "contributors", "adopters", "acmm",
				"outreachOpen", "outreachMerged", "coverage", "prs", "closed",
			},
		},
		"tokens": map[string]any{
			"label":  "Token Usage",
			"fields": []string{"input", "output", "cacheRead", "cacheCreate", "sessions", "messages"},
		},
	}
	return sources
}

var statStyles = []string{"number", "dot", "pct", "pct-bar", "spark"}

// handleStatSources answers the stat source catalogue. With ?agent=<name> the
// catalogue is scoped to the requested agent when future sources need it.
func (s *Server) handleStatSources(w http.ResponseWriter, r *http.Request) {
	var scope *config.AgentConfig
	if name := r.URL.Query().Get("agent"); name != "" {
		if agentCfg, ok := s.deps.Config.Agents[name]; ok {
			scope = &agentCfg
		}
	}
	jsonResponse(w, map[string]any{"sources": statSourcesFor(scope), "styles": statStyles})
}

var defaultPipelineSteps = map[string]bool{
	"resolve-beads":  true,
	"track-prs":      true,
	"stale-check":    true,
	"repo-scan":      true,
	"coverage-gate":  true,
	"prompt-compose": true,
	"budget-check":   true,
	"api-collect":    true,
	"final-compose":  true,
}

func (s *Server) getAgentPipeline(name string) map[string]bool {
	s.pipelineMu.RLock()
	defer s.pipelineMu.RUnlock()
	if p, ok := s.agentPipelines[name]; ok {
		return p
	}
	result := make(map[string]bool, len(defaultPipelineSteps))
	for k, v := range defaultPipelineSteps {
		result[k] = v
	}
	return result
}

func (s *Server) getAgentHooks(name string) map[string][]any {
	s.hooksMu.RLock()
	defer s.hooksMu.RUnlock()
	if h, ok := s.agentHooks[name]; ok {
		return h
	}
	return map[string][]any{"preKick": {}, "postIdle": {}}
}

func agentSandboxSubstrateOrEmpty(a config.AgentConfig) config.SandboxSubstrateConfig {
	if a.Sandbox == nil {
		return config.SandboxSubstrateConfig{}
	}
	return substrateOrEmpty(a.Sandbox.Substrate)
}

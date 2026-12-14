package dashboard

import (
	"fmt"
	"slices"
	"strings"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
)

// Copilot per-model reasoning effort (hivecommons/hive#23087).
//
// The Copilot SDK catalog advertises, per model, which reasoning-effort levels
// that model offers and which one it defaults to. Those levels — never Claude
// Code's ladder, and never every value the CLI flag parses — are the only ones
// an operator may set, and the effort reaches the CLI as
// `--reasoning-effort <v>` on the next session (crux/agent copilotEffortFlag).
// Copilot Fusion (Auto) has no per-model effort: Fusion picks the model per
// task, and its tier and routing profile are separate Copilot settings.

// copilotReasoningEffortsForModel returns the effort levels the Copilot
// catalog advertises for model, and whether that catalog is the CLI's own
// (live or replayed last-good) and so can speak for the model at all. A
// static fallback or the HTTP chat-completions inventory carries no effort
// metadata, so it reports known=false rather than "this model has none".
func (s *Server) copilotReasoningEffortsForModel(model string) (levels []string, known bool) {
	if s == nil || s.cliModels == nil || model == "" {
		return nil, false
	}
	r, ok := s.cliModels.getStale(config.CopilotBackend)
	if !ok || !r.authoritative() {
		if r, ok = s.cliModels.lastGoodFor(config.CopilotBackend); !ok {
			return nil, false
		}
	}
	return matchCopilotEffortLevels(r.reasoningEfforts, model), true
}

// matchCopilotEffortLevels looks model up in a catalog effort map, tolerating
// the dotted/dashed separator drift CanonicalizeCopilotModel normalizes.
func matchCopilotEffortLevels(efforts map[string][]string, model string) []string {
	if levels := efforts[model]; len(levels) > 0 {
		return append([]string(nil), levels...)
	}
	canon := crux.CanonicalizeCopilotModel(model)
	for id, levels := range efforts {
		if strings.EqualFold(id, model) || strings.EqualFold(crux.CanonicalizeCopilotModel(id), canon) {
			return append([]string(nil), levels...)
		}
	}
	return nil
}

// validateCopilotReasoningEffort is the set-time check for a copilot agent's
// effort: empty (the model's own default) is always valid; anything else
// needs a concrete model whose advertised levels include it. Each refusal
// says what to do instead, so an unsupported combination is never a silent
// fallback at launch.
func (s *Server) validateCopilotReasoningEffort(model, effort string) error {
	if effort == "" {
		return nil
	}
	if strings.TrimSpace(model) == "" {
		return fmt.Errorf("choose a concrete Copilot model before setting a reasoning effort: with no model the CLI picks one, so there is no model whose effort levels apply")
	}
	if strings.EqualFold(model, config.CopilotAutoModel) {
		return fmt.Errorf("the Copilot Fusion (Auto) model picks the model per task, so it has no per-model reasoning effort; choose a concrete Copilot model to set one (the Fusion tier is a separate setting, not a reasoning effort)")
	}
	levels, known := s.copilotReasoningEffortsForModel(model)
	if len(levels) == 0 {
		if !known {
			return fmt.Errorf("cannot verify reasoning-effort support for Copilot model %q: the Copilot CLI's model catalog has not been discovered yet (it is the only source of per-model effort levels); retry once model discovery succeeds", model)
		}
		return fmt.Errorf("the Copilot model %q does not advertise reasoning-effort levels; leave the effort at default", model)
	}
	if slices.Contains(levels, effort) {
		return nil
	}
	return fmt.Errorf("invalid reasoning effort %q for Copilot model %q (accepted: %s)", effort, model, strings.Join(levels, ", "))
}

// copilotEffortUnsupportedAfterSwitch reports whether a configured effort can
// no longer apply once a copilot agent switches to model: always for Fusion
// (Auto) or no model, and for a concrete model only when the CLI catalog is
// known and does not offer the level. With no catalog the effort is kept —
// absence of metadata proves nothing — and the launch path still drops any
// value the CLI cannot parse.
func (s *Server) copilotEffortUnsupportedAfterSwitch(model, effort string) bool {
	if effort == "" {
		return false
	}
	if strings.TrimSpace(model) == "" || strings.EqualFold(model, config.CopilotAutoModel) {
		return true
	}
	levels, known := s.copilotReasoningEffortsForModel(model)
	return known && !slices.Contains(levels, effort)
}

// clearCopilotEffortUnsupportedByModel clears a copilot agent's configured
// reasoning effort when the model it is switching to cannot take it, and
// returns the operator-facing warning saying so ("" when nothing changed).
// The clear is persisted exactly as handleEffortSet persists an effort, so
// the next session launches at the new model's own default instead of with a
// level the model rejects. Callers hold agentConfigMu.
func (s *Server) clearCopilotEffortUnsupportedByModel(name, backend, model string) string {
	if backend != config.CopilotBackend || s.deps == nil || s.deps.Config == nil {
		return ""
	}
	ac, ok := s.deps.Config.Agents[name]
	if !ok || !s.copilotEffortUnsupportedAfterSwitch(model, ac.ReasoningEffort) {
		return ""
	}
	prev := ac.ReasoningEffort
	ac.ReasoningEffort = ""
	s.deps.Config.Agents[name] = ac
	if s.deps.AgentMgr != nil {
		if err := s.updateAgentProcessConfig(name, ac); err != nil && s.logger != nil {
			s.logger.Warn("failed to sync agent config to process", "agent", name, "error", err)
		}
	}
	if err := s.saveConfig(); err != nil && s.logger != nil {
		s.logger.Error("failed to persist config after clearing reasoning effort", "agent", name, "error", err)
	}
	if agentsDir := s.deps.Config.Data.AgentsDir; agentsDir != "" {
		if err := config.SaveAgentFile(agentsDir, name, ac); err != nil && s.logger != nil {
			s.logger.Error("failed to persist agent overlay after clearing reasoning effort", "agent", name, "error", err)
		}
	}
	if s.logger != nil {
		s.logger.Info("audit: reasoning effort cleared by model switch", "agent", name, "model", model, "previous_effort", prev)
	}
	shown := model
	if strings.EqualFold(model, config.CopilotAutoModel) {
		shown = "Copilot Fusion (Auto)"
	}
	return fmt.Sprintf("reasoning effort %q cleared: %s does not offer it, so the new session runs at the model's own default effort", prev, shown)
}

// joinWarnings joins non-empty operator warnings with "; ".
func joinWarnings(ws ...string) string {
	var out []string
	for _, w := range ws {
		if w != "" {
			out = append(out, w)
		}
	}
	return strings.Join(out, "; ")
}

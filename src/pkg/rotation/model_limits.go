package rotation

import (
	"slices"
	"strings"
)

// A provider can limit one model separately from the whole plan: Claude's
// weekly_scoped window counts the Fable model alone. Such a limit constrains
// that model, never the provider (docs/rfc-5698, "Capacity reading"). The
// provider's own figures leave it out (claudeBindingWindow); the functions
// here add it back for a caller that knows which model it runs
// (hivecommons/hive#26668).

// claudeModelFamilies holds the four Claude family words. pkg/modelfamily's
// cliAliasFamilies keys the same four for the CLI aliases; keep the two in
// step — a family missing here silently stops holding its agents.
var claudeModelFamilies = []string{"fable", "haiku", "opus", "sonnet"}

// claudeModelFamily is the one Claude family name contains as a whole word
// ("Fable", "claude-fable-5", "opus[1m]"), or "" when it contains none or two.
func claudeModelFamily(name string) string {
	family := ""
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return r < 'a' || r > 'z' })
	for _, word := range words {
		if !slices.Contains(claudeModelFamilies, word) || word == family {
			continue
		}
		if family != "" {
			return ""
		}
		family = word
	}
	return family
}

// modelLimitUsed is the highest percent used among the windows that limit
// model's own family, and 0 when there is none or model is unknown.
func (h Headroom) modelLimitUsed(model string) int {
	family := claudeModelFamily(model)
	if family == "" {
		return 0
	}
	used := 0
	for _, w := range h.Limits {
		if claudeModelFamily(w.Scope[codexScopeModelKey]) == family {
			used = max(used, w.PercentUsed)
		}
	}
	return used
}

// ForModel is r as an agent running model sees it: a reading whose limit for
// that model has less left than the plan shows the smaller figure.
func (r HeadroomResponse) ForModel(model string) HeadroomResponse {
	providers := slices.Clone(r.Providers)
	for i, h := range providers {
		if used := h.modelLimitUsed(model); used > 0 {
			providers[i].PctRemaining = min(h.PctRemaining, max(0, fullPct-used))
		}
	}
	r.Providers = providers
	return r
}

// modelLimitReached reports whether h's limit for model alone is used up,
// past the same threshold that marks a provider exhausted. An empty model
// (none configured, or a caller that must not filter by model) never
// reaches it, which is how nextBackend's model-less callers opt out.
func (m *Manager) modelLimitReached(h Headroom, model string) bool {
	return h.ProbeErr == nil && h.modelLimitUsed(model) >= m.cfg.EffectiveThreshold()
}

// ExhaustedForModel is Exhausted for an agent running model: also true when
// the provider's limit for that one model is used up.
func (m *Manager) ExhaustedForModel(backend, model string) bool {
	if m.Exhausted(backend) {
		return true
	}
	provider := m.providerForBackend(backend)
	return provider != "" && m.modelLimitReached(m.HeadroomFor(provider), model)
}

// StrandRecoveredForModel is StrandRecovered for an agent running model.
func (m *Manager) StrandRecoveredForModel(backend, model string) bool {
	return m.StrandRecovered(backend) && !m.ExhaustedForModel(backend, model)
}

// NextBackendForModel is NextBackendForCadence for an agent running model: a
// provider whose limit for that model is used up is no candidate.
func (m *Manager) NextBackendForModel(agentName, currentBackend, model string, cadenceS int) string {
	return m.nextBackend(agentName, currentBackend, model, cadenceS)
}

package dashboard

import "strings"

// copilotFusionFilterPrefix starts the name the Model Filter checks for a
// Copilot Fusion relay, followed by its tier: copilot-fusion-high.
const copilotFusionFilterPrefix = "copilot-fusion-"

// copilotFusionTierUnknown is the tier used when the relay declared none, or
// one that is not a plain token, so an undeclared tier never matches a
// pattern written for a real one.
const copilotFusionTierUnknown = "unknown"

// copilotFusionTierMaxLen bounds a declared tier, like the relay's own check.
const copilotFusionTierMaxLen = 32

// contributeFilterModel returns the name the Model Filter checks for a relay.
// Copilot Fusion reports the model "auto" (copilotAutoModel): the CLI picks
// the concrete model per task. Accepting the bare name "auto" would accept
// every backend's auto model, so a copilot relay on "auto" is checked as
// copilot-fusion-<tier> instead. Every other relay keeps the model it
// reported. The reported model itself is never changed: this name is only
// for hub.contribute_allow_models and a contributor's model exception.
func contributeFilterModel(backend, model, fusionTier string) string {
	if !strings.EqualFold(strings.TrimSpace(backend), "copilot") ||
		!strings.EqualFold(strings.TrimSpace(model), copilotAutoModel) {
		return model
	}
	return copilotFusionFilterPrefix + copilotFusionTierName(fusionTier)
}

// copilotFusionTierName lowercases a declared tier and returns it when it is
// 1 to 32 characters of a-z, 0-9, "-" or "_"; anything else is "unknown".
func copilotFusionTierName(tier string) string {
	tier = strings.ToLower(strings.TrimSpace(tier))
	if tier == "" || len(tier) > copilotFusionTierMaxLen {
		return copilotFusionTierUnknown
	}
	for _, r := range tier {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return copilotFusionTierUnknown
		}
	}
	return tier
}

// checkRelayModelAllowed is checkModelAllowedFor for one relay. The model the
// relay reported is checked first, exactly as before, so a hive that already
// lists "auto" keeps accepting what it accepts today. Only when that is
// refused, and the relay is Copilot Fusion, is copilot-fusion-<tier> checked.
func (h *ContributeWSHub) checkRelayModelAllowed(p *ContributorProfile, backend, model, fusionTier string) (bool, []string) {
	ok, accepted := h.checkModelAllowedFor(p, model)
	if ok {
		return true, accepted
	}
	if name := contributeFilterModel(backend, model, fusionTier); name != model {
		return h.checkModelAllowedFor(p, name)
	}
	return false, accepted
}

package rotation

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
)

// Observed availability (#21342). Some providers cannot be measured: Claude on
// the long-lived OAuth token fails its probe open on purpose, and backends
// such as muse or opencode have no probe at all. The hive still knows when
// such a provider is spent, because its agents fail on quota and rate limits
// (the same evidence /api/status reports as providers[].availability_state).
// When a provider's probe fails open, or it has none, that observation is the
// headroom source.

// FallbackAssignment records an agent parked on a fallback ladder target and
// the overrides it had before, so they can be restored after the hold window.
type FallbackAssignment struct {
	// Index is the ladder rung the agent is on.
	Index int
	// Since is when the agent first left its own backend.
	Since time.Time
	// OrigBackend is the effective backend the agent left.
	OrigBackend string
	// OrigBackendOverride and OrigModelOverride are the agent's overrides
	// before the first fallback step; empty means none was set.
	OrigBackendOverride string
	OrigModelOverride   string
}

func (m *Manager) initObserved() {
	m.observed = make(map[string]string)
	m.lastObservedExhausted = make(map[string]time.Time)
	m.fallbacks = make(map[string]FallbackAssignment)
}

func (m *Manager) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

// observedExhaustedState reports whether an availability state means the
// provider is not serving. Both the ADR-0024 spellings (quota-exhausted,
// rate-limited) and the underscore/short forms are accepted.
func observedExhaustedState(state string) bool {
	switch strings.ReplaceAll(strings.ToLower(strings.TrimSpace(state)), "_", "-") {
	case "exhausted", crux.ProviderQuotaExhausted, crux.ProviderRateLimited, "limited", crux.ProviderUnavailable:
		return true
	}
	return false
}

// SetObservedAvailability replaces the observed availability state per
// backend name (the key /api/status uses for providers[]). It is the
// headroom source for a provider whose probe fails open or that has no probe.
func (m *Manager) SetObservedAvailability(byBackend map[string]string) {
	now := m.clock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastObservedExhausted == nil {
		m.lastObservedExhausted = make(map[string]time.Time)
	}
	// A backend that was exhausted and dropped out of the map was still
	// exhausted until this refresh, so the clear window starts now.
	for backend, state := range m.observed {
		if observedExhaustedState(state) {
			m.lastObservedExhausted[backend] = now
		}
	}
	m.observed = make(map[string]string, len(byBackend))
	for backend, state := range byBackend {
		backend = strings.TrimSpace(backend)
		if backend == "" {
			continue
		}
		m.observed[backend] = state
		if observedExhaustedState(state) {
			m.lastObservedExhausted[backend] = now
		}
	}
}

func (m *Manager) observedExhausted(backends ...string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, b := range backends {
		if observedExhaustedState(m.observed[b]) {
			return true
		}
	}
	return false
}

// observedRecovered reports whether backends that were observed exhausted
// have stayed clear for the fallback hold window. A backend never observed
// exhausted gives no recovery evidence.
func (m *Manager) observedRecovered(backends []string) bool {
	now := m.clock()
	hold := m.cfg.EffectiveFallbackHold()
	m.mu.RLock()
	defer m.mu.RUnlock()
	seen := false
	for _, b := range backends {
		if observedExhaustedState(m.observed[b]) {
			return false
		}
		last, ok := m.lastObservedExhausted[b]
		if !ok {
			continue
		}
		if now.Sub(last) < hold {
			return false
		}
		seen = true
	}
	return seen
}

// effectiveHeadroom is HeadroomFor with observed availability applied: a
// provider whose probe failed open (or never ran) reads as exhausted while
// any of its backends is observed failing on quota, rate limits or
// availability. A successful probe always wins.
func (m *Manager) effectiveHeadroom(provider string) Headroom {
	h := m.HeadroomFor(provider)
	if h.ProbeErr == nil {
		return h
	}
	if m.observedExhausted(m.cfg.Providers[provider].Backends...) {
		return Headroom{Provider: provider, Available: false, CapturedAt: m.clock().UTC()}
	}
	return h
}

func (m *Manager) isFallbackBackend(backend string) bool {
	if backend == "" {
		return false
	}
	for _, t := range m.cfg.FallbackLadder {
		if strings.TrimSpace(t.Backend) == backend {
			return true
		}
	}
	return false
}

// fallbackTargetExhausted reports whether a ladder target is known to be out
// of service: by its provider's headroom when the backend is a configured
// rotation provider, otherwise by observation alone.
func (m *Manager) fallbackTargetExhausted(backend string) bool {
	if provider := m.providerForBackend(backend); provider != "" {
		h := m.effectiveHeadroom(provider)
		return h.ProbeErr == nil && !h.Available
	}
	return m.observedExhausted(backend)
}

// NextFallback returns the next usable governor.rotation.fallback_ladder
// target for agentName, which is currently on currentBackend. An agent not
// yet on the ladder starts at the first rung; one already on it only steps
// further down. A target needs no probe: it is skipped only when it is the
// current backend or is observed (or measured) exhausted. ok is false when
// the ladder is empty or spent.
func (m *Manager) NextFallback(agentName, currentBackend string) (target config.RotationFallbackTarget, index int, ok bool) {
	start := 0
	if a, on := m.FallbackFor(agentName); on {
		start = a.Index + 1
	}
	for i := start; i < len(m.cfg.FallbackLadder); i++ {
		t := m.cfg.FallbackLadder[i]
		backend := strings.TrimSpace(t.Backend)
		if backend == "" || backend == currentBackend {
			continue
		}
		if m.fallbackTargetExhausted(backend) {
			continue
		}
		return config.RotationFallbackTarget{Backend: backend, Model: strings.TrimSpace(t.Model)}, i, true
	}
	return config.RotationFallbackTarget{}, -1, false
}

// RecordFallback notes that agentName moved to ladder rung index. The first
// step captures the agent's own overrides and start time; later steps keep
// them, so the hold window runs from when the agent left its own backend.
func (m *Manager) RecordFallback(agentName string, index int, origBackend, origBackendOverride, origModelOverride string) {
	now := m.clock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fallbacks == nil {
		m.fallbacks = make(map[string]FallbackAssignment)
	}
	if a, ok := m.fallbacks[agentName]; ok {
		a.Index = index
		m.fallbacks[agentName] = a
		return
	}
	m.fallbacks[agentName] = FallbackAssignment{
		Index:               index,
		Since:               now,
		OrigBackend:         origBackend,
		OrigBackendOverride: origBackendOverride,
		OrigModelOverride:   origModelOverride,
	}
}

// FallbackFor returns agentName's fallback assignment, if it is on the ladder.
func (m *Manager) FallbackFor(agentName string) (FallbackAssignment, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	a, ok := m.fallbacks[agentName]
	return a, ok
}

// ClearFallback forgets agentName's fallback assignment after a restore.
func (m *Manager) ClearFallback(agentName string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.fallbacks, agentName)
}

// FallbackRestoreDue reports whether agentName is on the ladder, its hold
// window has elapsed and its own backend is no longer exhausted, so its own
// backend and model should be restored.
func (m *Manager) FallbackRestoreDue(agentName string) (FallbackAssignment, bool) {
	a, ok := m.FallbackFor(agentName)
	if !ok {
		return FallbackAssignment{}, false
	}
	if m.clock().Sub(a.Since) < m.cfg.EffectiveFallbackHold() {
		return a, false
	}
	if m.Exhausted(a.OrigBackend) {
		return a, false
	}
	// Once every agent is parked the original backend drops out of the
	// observed map and reads clear; require the hold window to have passed
	// since it was last seen exhausted so a restore cannot flap.
	if m.observedExhaustedWithin(a.OrigBackend, m.cfg.EffectiveFallbackHold()) {
		return a, false
	}
	return a, true
}

func (m *Manager) observedExhaustedWithin(backend string, window time.Duration) bool {
	now := m.clock()
	m.mu.RLock()
	defer m.mu.RUnlock()
	last, ok := m.lastObservedExhausted[backend]
	return ok && now.Sub(last) < window
}

// rateLimitErrorClass is the pane classifier's provider error class for a
// rate-limit refusal (crux/agent pane_classify.go).
const rateLimitErrorClass = "rate_limit"

// quotaErrorClass is the pane classifier's provider error class for a quota
// refusal.
const quotaErrorClass = "quota"

// ObservedAvailabilityFromProcesses derives per-backend availability from the
// agents' own failures, with the same ADR-0024 roll-up /api/status reports,
// plus the pane classifier's live quota and rate-limit refusals. Keys are
// effective backend names.
func ObservedAvailabilityFromProcesses(statuses map[string]*crux.Process) map[string]string {
	evidence := make([]crux.ProviderAgentEvidence, 0, len(statuses))
	rateLimited := make(map[string]bool)
	for name, proc := range statuses {
		if proc == nil {
			continue
		}
		backend := proc.Config.Backend
		if proc.BackendOverride != "" {
			backend = proc.BackendOverride
		}
		backend = strings.ToLower(strings.TrimSpace(backend))
		evidence = append(evidence, crux.ProviderAgentEvidence{
			Agent:          name,
			Provider:       backend,
			Enabled:        proc.Config.Enabled,
			NeedsLogin:     proc.NeedsLogin,
			QuotaExhausted: proc.QuotaExhausted || proc.ProviderErrorClass == quotaErrorClass,
			AuthStatus:     proc.BackendAuth.Status,
		})
		if proc.Config.Enabled && proc.ProviderErrorClass == rateLimitErrorClass {
			rateLimited[backend] = true
		}
	}
	out := make(map[string]string)
	for _, p := range crux.RollUpProviderStatus(evidence) {
		out[p.Provider] = p.AvailabilityState
	}
	for backend := range rateLimited {
		if !observedExhaustedState(out[backend]) {
			out[backend] = crux.ProviderRateLimited
		}
	}
	return out
}

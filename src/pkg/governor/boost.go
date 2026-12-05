package governor

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

const (
	DefaultBoostDuration = 24 * time.Hour
	MinBoostDuration     = time.Hour
	MaxBoostDuration     = 72 * time.Hour
)

// BoostState is runtime-only; callers persist it separately from configuration.
// Agents contains agent names or roles. An empty list selects scanner roles.
type BoostState struct {
	StartedAt    time.Time `json:"started_at"`
	ExpiresAt    time.Time `json:"expires_at"`
	Agents       []string  `json:"agents,omitempty"`
	AutoscaleMax bool      `json:"autoscale_max,omitempty"`
}

func copyBoost(boost *BoostState) *BoostState {
	if boost == nil {
		return nil
	}
	copy := *boost
	copy.Agents = append([]string(nil), boost.Agents...)
	return &copy
}

// SetBoostObserver installs a synchronous, post-unlock change notification.
// The observer may read the governor and persist its latest snapshot.
func (g *Governor) SetBoostObserver(observer func(*BoostState)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.boostObserver = observer
}

// StartBoost starts or replaces a boost. Zero duration uses the default.
func (g *Governor) StartBoost(duration time.Duration, agents []string, autoscaleMax bool) (BoostState, error) {
	if duration == 0 {
		duration = DefaultBoostDuration
	}
	if duration < MinBoostDuration || duration > MaxBoostDuration {
		return BoostState{}, fmt.Errorf("boost duration must be between %s and %s", MinBoostDuration, MaxBoostDuration)
	}
	g.mu.Lock()
	for _, name := range agents {
		if strings.TrimSpace(name) != name || name == "" || !g.boostSelectorExistsLocked(name) {
			g.mu.Unlock()
			return BoostState{}, fmt.Errorf("unknown boost agent or role %q", name)
		}
	}
	now := g.now()
	boost := &BoostState{StartedAt: now, ExpiresAt: now.Add(duration), Agents: append([]string(nil), agents...), AutoscaleMax: autoscaleMax}
	g.state.Boost = boost
	g.updateCadences()
	g.syncContinuousModeStateLocked(now)
	observer := g.boostObserver
	result := copyBoost(boost)
	g.mu.Unlock()
	if observer != nil {
		observer(copyBoost(result))
	}
	return *result, nil
}

// StopBoost restores the current configured cadence without editing config.
func (g *Governor) StopBoost() {
	g.mu.Lock()
	if g.state.Boost == nil {
		g.mu.Unlock()
		return
	}
	g.state.Boost = nil
	g.updateCadences()
	g.syncContinuousModeStateLocked(g.now())
	observer := g.boostObserver
	g.mu.Unlock()
	if observer != nil {
		observer(nil)
	}
}

// SeedBoost restores an unexpired persisted boost without emitting a change.
func (g *Governor) SeedBoost(boost *BoostState) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.state.Boost = nil
	if boost != nil && !boost.StartedAt.IsZero() && boost.ExpiresAt.After(g.now()) &&
		boost.ExpiresAt.Sub(boost.StartedAt) >= MinBoostDuration && boost.ExpiresAt.Sub(boost.StartedAt) <= MaxBoostDuration {
		g.state.Boost = copyBoost(boost)
	}
	g.updateCadences()
	g.syncContinuousModeStateLocked(g.now())
}

func (g *Governor) expireBoostLocked() bool {
	if g.state.Boost == nil || g.now().Before(g.state.Boost.ExpiresAt) {
		return false
	}
	g.state.Boost = nil
	return true
}

func (g *Governor) activeBoostCopyLocked() *BoostState {
	if g.state.Boost == nil || !g.now().Before(g.state.Boost.ExpiresAt) {
		return nil
	}
	return copyBoost(g.state.Boost)
}

// BoostSelects reports whether the active boost targets the named agent or its role.
func (g *Governor) BoostSelects(agentName string) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.boostSelectsLocked(agentName)
}

func (g *Governor) boostSelectorExistsLocked(selector string) bool {
	for name, ac := range g.agents {
		if selector == name || selector == ac.ReplicaOf || selector == ac.Role {
			return true
		}
	}
	return false
}

func (g *Governor) boostSelectsLocked(agentName string) bool {
	ac, ok := g.agents[agentName]
	return ok && g.state.Boost.Selects(agentName, ac, g.now())
}

// Selects reports whether an unexpired boost targets an agent, its base, or its role.
func (boost *BoostState) Selects(agentName string, ac config.AgentConfig, now time.Time) bool {
	if boost == nil || !now.Before(boost.ExpiresAt) {
		return false
	}
	base := agentName
	if ac.ReplicaOf != "" {
		base = ac.ReplicaOf
	}
	role := ac.Role
	if role == "" {
		role = base
	}
	if len(boost.Agents) == 0 {
		return role == "scanner"
	}
	for _, selector := range boost.Agents {
		if selector == agentName || selector == base || selector == role {
			return true
		}
	}
	return false
}

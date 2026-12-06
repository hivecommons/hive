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
	// StartedBy is the identity that started the boost, for the audit log.
	StartedBy string `json:"started_by,omitempty"`
	// IssuesTaken counts the kicks delivered to boost-selected agents since
	// the boost started. A boosted scanner takes one issue per kick.
	IssuesTaken int `json:"issues_taken"`
}

// BoostEventKind says why a boost changed.
type BoostEventKind string

const (
	BoostEventStarted    BoostEventKind = "started"
	BoostEventStopped    BoostEventKind = "stopped"
	BoostEventExpired    BoostEventKind = "expired"
	BoostEventQueueEmpty BoostEventKind = "queue_empty"
	BoostEventBudget     BoostEventKind = "budget"
)

// BoostEvent describes one boost change. Boost is the boost the event is
// about: the new one for a start, the ended one (with its final
// IssuesTaken) otherwise. By is the identity that asked for a start or an
// operator stop; it is empty for an expiry or an automatic stop.
type BoostEvent struct {
	Kind  BoostEventKind
	Boost BoostState
	By    string
}

// Active reports whether the event leaves a boost running.
func (e BoostEvent) Active() bool { return e.Kind == BoostEventStarted }

// UsageGauge reads the subscription usage gauge: the percent of plan usage
// consumed, and false when no provider has a reading. The governor calls it
// under its lock, so it must not call back into the governor.
type UsageGauge func() (pctUsed float64, ok bool)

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
func (g *Governor) SetBoostObserver(observer func(BoostEvent)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.boostObserver = observer
}

// SetBoostUsageGauge installs the subscription usage gauge that stands in for
// the token budget when governor.budget.total_tokens is 0.
func (g *Governor) SetBoostUsageGauge(gauge UsageGauge) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.boostUsageGauge = gauge
}

// StartBoost starts or replaces a boost on behalf of by. Zero duration uses
// the default.
func (g *Governor) StartBoost(duration time.Duration, agents []string, autoscaleMax bool, by string) (BoostState, error) {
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
	boost := &BoostState{StartedAt: now, ExpiresAt: now.Add(duration), Agents: append([]string(nil), agents...), AutoscaleMax: autoscaleMax, StartedBy: by}
	g.state.Boost = boost
	g.updateCadences()
	g.syncContinuousModeStateLocked(now)
	observer := g.boostObserver
	result := copyBoost(boost)
	g.mu.Unlock()
	if observer != nil {
		observer(BoostEvent{Kind: BoostEventStarted, Boost: *copyBoost(result), By: by})
	}
	return *result, nil
}

// StopBoost ends the running boost on behalf of by and restores the current
// configured cadence without editing config. It reports false when no boost
// was running.
func (g *Governor) StopBoost(by string) bool {
	g.mu.Lock()
	ended := g.activeBoostCopyLocked()
	if ended == nil {
		g.state.Boost = nil
		g.mu.Unlock()
		return false
	}
	g.state.Boost = nil
	g.updateCadences()
	g.syncContinuousModeStateLocked(g.now())
	observer := g.boostObserver
	g.mu.Unlock()
	if observer != nil {
		observer(BoostEvent{Kind: BoostEventStopped, Boost: *ended, By: by})
	}
	return true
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

// endBoostLocked clears the running boost and reports it as ended for kind.
func (g *Governor) endBoostLocked(kind BoostEventKind) *BoostEvent {
	ended := g.state.Boost
	g.state.Boost = nil
	return &BoostEvent{Kind: kind, Boost: *copyBoost(ended)}
}

// expireBoostLocked ends a boost whose time ran out.
func (g *Governor) expireBoostLocked() *BoostEvent {
	if g.state.Boost == nil || g.now().Before(g.state.Boost.ExpiresAt) {
		return nil
	}
	return g.endBoostLocked(BoostEventExpired)
}

// stopBoostIfDoneLocked ends a running boost early once the contributor queue
// is empty or the token budget has reached continuous_budget_pct for every
// agent it selects. checkQueue is false on the first evaluation after boot,
// before the queue counts are trustworthy.
func (g *Governor) stopBoostIfDoneLocked(queueIssues, queuePRs int, checkQueue bool) *BoostEvent {
	boost := g.state.Boost
	if boost == nil {
		return nil
	}
	now := g.now()
	selected, nonScanner := 0, false
	budgetBlocked := true
	for name, ac := range g.agents {
		if !ac.Enabled || !boost.Selects(name, ac, now) {
			continue
		}
		selected++
		if _, role := boostBaseAndRole(name, ac); role != "scanner" {
			nonScanner = true
		}
		if !g.boostBudgetBlockedLocked(ac) {
			budgetBlocked = false
		}
	}
	if selected == 0 {
		return nil
	}
	if budgetBlocked {
		return g.endBoostLocked(BoostEventBudget)
	}
	// A scanner works issues; any other selected role (a reviewer, say) also
	// has pull requests to work, so they keep the boost alive.
	if checkQueue && queueIssues == 0 && (!nonScanner || queuePRs == 0) {
		return g.endBoostLocked(BoostEventQueueEmpty)
	}
	return nil
}

// boostBudgetBlockedLocked reports whether ac's continuous budget guard has
// tripped. With no token budget configured the subscription usage gauge is
// the budget.
func (g *Governor) boostBudgetBlockedLocked(ac config.AgentConfig) bool {
	if g.continuousBudgetBlockedLocked(ac) {
		return true
	}
	if g.budget.IgnoreAll || g.budget.WeeklyLimit > 0 || g.boostUsageGauge == nil {
		return false
	}
	used, ok := g.boostUsageGauge()
	return ok && used >= float64(ac.EffectiveContinuousBudgetPct())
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
	base, role := boostBaseAndRole(agentName, ac)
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

// boostBaseAndRole resolves a replica to its base agent and an agent to its
// role, which defaults to the base name.
func boostBaseAndRole(agentName string, ac config.AgentConfig) (base, role string) {
	base = agentName
	if ac.ReplicaOf != "" {
		base = ac.ReplicaOf
	}
	role = ac.Role
	if role == "" {
		role = base
	}
	return base, role
}

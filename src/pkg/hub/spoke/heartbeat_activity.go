package spoke

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/governor"
)

// AgentActivityFor gathers the per-agent liveness evidence the hub needs to
// tell a deliberately-paused agent from one that is running but unable to work.
func AgentActivityFor(mgr crux.ActivityObserver, cfg *config.Config, govState governor.State, currentMode, name string, proc *crux.Process, onDemandFromPack map[string]bool) AgentActivity {
	act := AgentActivity{
		Paused: proc.Paused,
		// Pause provenance (#4041): ride WHO/WHY/WHEN to the hub so the fleet
		// view can tell a deliberate owner quiesce from a malfunction.
		PausedTrigger:  proc.PausedTrigger,
		PausedReason:   proc.PausedReason,
		PausedBy:       proc.PausedBy,
		PausedAt:       proc.PausedAt,
		NeedsLogin:     proc.NeedsLogin,
		QuotaExhausted: proc.QuotaExhausted,
		LastActivityAt: proc.LastPaneChange,
		// A missing tmux session is only meaningful for an agent the manager
		// believes is running; SessionMissing enforces that itself.
		SessionMissing: mgr.SessionMissing(name),
	}
	if proc.StartedAt != nil {
		act.StartedAt = *proc.StartedAt
	}
	act.KickInterval = HeartbeatKickInterval(govState, name, proc, onDemandFromPack)

	// EXPECTED leg: does the governor's current mode schedule this agent on a
	// kicking cadence right now? Shared with the dashboard's offByCadence via
	// config.ExpectedActive so the two never disagree.
	if cfg != nil {
		onDemandAgent := false
		enabled := false
		if ac, ok := cfg.Agents[name]; ok {
			onDemandAgent = ac.OnDemand
			enabled = ac.Enabled
		}
		act.ExpectedActive = cfg.ExpectedActive(name, currentMode, onDemandAgent, onDemandFromPack)
		act.Enabled = enabled
	}

	// ABLE leg: the exact ACMM capability gates the spoke enforces. ok=false
	// (unknown agent) leaves all three false, read hub-side as UNKNOWN.
	if canIssue, canPR, canMerge, ok := mgr.AgentCapabilities(name); ok {
		act.CanOpenIssue = canIssue
		act.CanOpenPR = canPR
		act.CanMerge = canMerge
	}

	// Backend lets the hub interpret NeedsLogin (interactive vs inference).
	if backend, ok := mgr.EffectiveBackend(name); ok {
		act.Backend = backend
	}
	// Model is the agent's effective model, with the precedence the launch
	// path's status count uses: a runtime override wins, then a pinned
	// model, then the configured model.
	act.Model = proc.Config.Model
	if proc.PinnedModel != "" {
		act.Model = proc.PinnedModel
	}
	if proc.ModelOverride != "" {
		act.Model = proc.ModelOverride
	}
	ApplyBackendAuth(&act, mgr, name, proc)
	if total, last24h, lastRestartAt, lastReason, ok := mgr.RestartTelemetry(name); ok {
		act.Restarts = AgentRestartTelemetry{
			Total:      total,
			Last24h:    last24h,
			LastReason: lastReason,
		}
		if !lastRestartAt.IsZero() {
			act.Restarts.LastRestartAt = lastRestartAt.UTC().Format(time.RFC3339)
		}
	}

	return act
}

// AgentActivitiesFor is AgentActivityFor for every agent in statuses, keyed by
// agent name, with the agents probed concurrently. Each agent costs a tmux
// has-session (SessionMissing), credential-file reads and several runtime
// calls that wait on the agent manager's lock, and the hub heartbeat runs this
// inside its 10 s collect budget. Probed one after another, a slow tmux server
// or a contended manager lock was paid once per agent, and the agents section
// overran the budget while still in flight (#23939). Probed together, the
// section costs the slowest agent.
//
// A panic in any probe is re-raised on the caller's goroutine once every probe
// has finished, where the heartbeat collect already recovers it; a panic left
// on a probe goroutine would crash the hive.
func AgentActivitiesFor(mgr crux.ActivityObserver, cfg *config.Config, govState governor.State, currentMode string, statuses map[string]*crux.Process, onDemandFromPack map[string]bool) map[string]AgentActivity {
	type probed struct {
		name     string
		act      AgentActivity
		panicked any
	}
	results := make(chan probed, len(statuses))
	for name, proc := range statuses {
		go func() {
			r := probed{name: name}
			defer func() {
				r.panicked = recover()
				results <- r
			}()
			r.act = AgentActivityFor(mgr, cfg, govState, currentMode, name, proc, onDemandFromPack)
		}()
	}
	out := make(map[string]AgentActivity, len(statuses))
	var panicked any
	for range statuses {
		r := <-results
		if r.panicked != nil {
			panicked = r.panicked
			continue
		}
		out[r.name] = r.act
	}
	if panicked != nil {
		panic(panicked)
	}
	return out
}

// ApplyBackendAuth copies the agent's backend-auth canary (#6558) onto act,
// plus whether its credential is refreshable without a human login
// (ADR-0024). Shared by both heartbeat build paths so neither drops it.
func ApplyBackendAuth(act *AgentActivity, mgr crux.ActivityObserver, name string, proc *crux.Process) {
	if act == nil || proc == nil {
		return
	}
	if status := proc.BackendAuth.Status; status != "" && status != crux.BackendAuthOK {
		act.BackendAuthStatus = status
		act.BackendAuthSince = proc.BackendAuth.Since
		act.BackendAuthLastError = proc.BackendAuth.LastError
	}
	if mgr == nil {
		return
	}
	if refreshable, known := mgr.AgentCredentialRefreshable(name); known {
		act.BackendAuthRefreshable = &refreshable
	}
}

// ProviderStatusForHeartbeat rolls the heartbeat's agents up per provider
// (ADR-0024, #12611). The provider is the agent's effective backend.
func ProviderStatusForHeartbeat(agents []AgentSummary) []crux.ProviderStatus {
	evidence := make([]crux.ProviderAgentEvidence, 0, len(agents))
	for _, a := range agents {
		e := crux.ProviderAgentEvidence{
			Agent:          a.Name,
			Provider:       a.Backend,
			Enabled:        a.Enabled,
			NeedsLogin:     a.NeedsLogin,
			QuotaExhausted: a.QuotaExhausted,
			AuthStatus:     a.BackendAuthStatus,
			Refreshable:    a.BackendAuthRefreshable,
		}
		if t, err := time.Parse(time.RFC3339, a.BackendAuthSince); err == nil {
			e.AuthSince = t
		}
		evidence = append(evidence, e)
	}
	return crux.RollUpProviderStatus(evidence)
}

func HeartbeatKickInterval(govState governor.State, name string, proc *crux.Process, onDemandFromPack map[string]bool) time.Duration {
	if proc == nil || !proc.Config.UsesGovernorKick() || proc.Config.OnDemand || onDemandFromPack[name] {
		return 0
	}
	cadence, ok := govState.Cadences[name]
	if !ok || cadence.Paused {
		return 0
	}
	if cadence.Schedule != "" && cadence.Schedule.Mode() != config.CadenceModeInterval {
		return scheduledKickGap(cadence, govState.LastKick[name], time.Now())
	}
	if cadence.Interval <= 0 {
		return 0
	}
	return cadence.Interval
}

// scheduledKickGap is the cadence evidence for a times/cron agent: the gap
// from the slot it last fired at to the slot it fires at next. The hub's
// idle rule compares pane quiet against this (plus slack), so without it a
// "09:00,12:00,15:00 weekdays" agent reads as idle-with-work every evening
// and all weekend — exactly when it is supposed to be quiet. With no fired
// slot yet the gap runs from now to the first slot. Zero means no evidence.
func scheduledKickGap(cadence governor.AgentCadence, lastKick, now time.Time) time.Duration {
	base := cadence.LastOccurrence
	if base.IsZero() {
		base = lastKick
	}
	if base.IsZero() || base.After(now) {
		base = now
	}
	next, ok := cadence.Schedule.NextAfter(base)
	if !ok || !next.After(base) {
		return 0
	}
	return next.Sub(base)
}

func QuotaExhaustedAgentCount(agents []AgentSummary) int {
	count := 0
	for _, a := range agents {
		if a.QuotaExhausted && !a.Paused &&
			!strings.EqualFold(a.State, "paused") &&
			strings.EqualFold(a.State, "running") {
			count++
		}
	}
	return count
}

func QuotaExhaustedProcessCount(statuses map[string]*crux.Process) int {
	count := 0
	for _, proc := range statuses {
		if proc != nil && proc.QuotaExhausted && !proc.Paused && proc.State == crux.StateRunning {
			count++
		}
	}
	return count
}

func QuotaExhaustedAgentReason(count int) string {
	if count <= 0 {
		return ""
	}
	return fmt.Sprintf("%d agent(s) out of provider quota", count)
}

// InferenceBudgetProvider supplies the current provider spending-limit latch.
type InferenceBudgetProvider func() (cause string, since, lastRebuff time.Time, rebuffs int)

func ProviderLimitHeartbeatFields(agents []AgentSummary, budget InferenceBudgetProvider) (reason string, rebuffs int, hiveWide bool, agentNames []string) {
	if budget != nil {
		errMsg, _, _, rebuffs := budget()
		if errMsg != "" {
			if rebuffs > 1 {
				return fmt.Sprintf("provider spending limit reached — %d refused calls: %s", rebuffs, errMsg), rebuffs, true, nil
			}
			return "provider spending limit reached — " + errMsg, rebuffs, true, nil
		}
	}
	names := make([]string, 0, len(agents))
	for _, a := range agents {
		if a.QuotaExhausted && !a.Paused && !strings.EqualFold(a.State, agentStatePaused) {
			names = append(names, a.Name)
		}
	}
	sort.Strings(names)
	return QuotaExhaustedAgentReason(len(names)), 0, false, names
}

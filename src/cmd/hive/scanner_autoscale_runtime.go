package main

import (
	"context"
	"log/slog"
	"sync"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/review/autoscale"
	"github.com/hivecommons/hive/pkg/rotation"
)

// scannerAutoscaleSkipReason is the agents_skipped annotation for a draining
// scanner withheld from the cadence kick.
const scannerAutoscaleSkipReason = "scanner-autoscale draining"

// scannerLane names the scanner lane the shared controller sizes
// (hivecommons/hive#21236).
var scannerLane = autoscale.Lane{Name: "scanner"}

// scannerAutoscaler is the scanner lane's process-wide autoscaler. Package
// level, like reviewerAutoscaler, so runEvalCycle's already-long signature
// does not grow; the eval loop is single-threaded but the dashboard reads
// Status concurrently, hence the mutex.
var scannerAutoscaler = &scannerAutoscaleRuntime{lane: scannerLane, prober: autoscale.NewProber()}

type scannerAutoscaleRuntime struct {
	replicaIdentity
	lane     autoscale.Lane
	mu       sync.Mutex
	ctrl     *autoscale.Controller
	prober   *autoscale.Prober
	headroom rotation.HeadroomReporter
	status   autoscale.Status
}

// SetHeadroomReporter wires the provider headroom probe when rotation is on.
func (r *scannerAutoscaleRuntime) SetHeadroomReporter(h rotation.HeadroomReporter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.headroom = h
}

// Draining reports whether name is a replica being retired; the planner and
// the cadence kick both withhold work from it.
func (r *scannerAutoscaleRuntime) Draining(name string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ctrl != nil && r.ctrl.Draining(name)
}

// Status is the dashboard snapshot; Enabled is false when autoscale is off.
func (r *scannerAutoscaleRuntime) Status() autoscale.Status {
	if r == nil {
		return autoscale.Status{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

// withholdDraining removes draining replicas from the cadence kick list,
// reporting them in agentsSkipped like every other gate.
func (r *scannerAutoscaleRuntime) withholdDraining(agentsDue, agentsSkipped []string, reason string) ([]string, []string) {
	if r == nil {
		return agentsDue, agentsSkipped
	}
	kept := agentsDue[:0]
	for _, name := range agentsDue {
		if r.Draining(name) {
			agentsSkipped = append(agentsSkipped, name+" ("+reason+")")
			continue
		}
		kept = append(kept, name)
	}
	return kept, agentsSkipped
}

// apply is the shared decision-and-materialise path. active is the lane's
// runtime target; setActive is the lane's single write path, which also
// re-expands the config's agent set.
func (r *scannerAutoscaleRuntime) apply(ctx context.Context, cfg *config.Config, band autoscale.Band, agent string, enabled bool, obs autoscale.Observation, active *int, setActive func(int) error, agentMgr crux.Runtime, gov *governor.Governor, logger *slog.Logger) {
	if r == nil || cfg == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	lane := r.lane.Label()
	if !enabled {
		if r.ctrl != nil {
			r.ctrl = nil
			r.status = autoscale.Status{}
			if *active != 0 {
				*active = 0
				r.reconcile(ctx, cfg, agentMgr, gov, logger, active)
			}
			logger.Info(lane + " autoscale: disabled; lane back on declared replicas")
		}
		return
	}
	if r.ctrl == nil {
		r.ctrl = autoscale.NewLane(band, r.lane, agent)
		logger.Info(lane+" autoscale: enabled", "agent", agent, "min", band.EffectiveMin(), "max", band.EffectiveMax(), "target_backlog_per_"+lane, band.EffectiveTargetBacklog(), "cooldown", band.EffectiveCooldown().String())
	} else {
		r.ctrl.ReconfigureBand(band, agent)
	}
	if *active == 0 {
		*active = band.Clamp(len(obs.Reviewers))
	}

	if gov != nil {
		boost := gov.GetState().Boost
		obs.BoostToMax = boost != nil && boost.AutoscaleMax && obs.Now.Before(boost.ExpiresAt) && gov.BoostSelects(agent)
	}

	d := r.ctrl.Observe(obs)
	switch d.Action {
	case autoscale.ActionHold:
		logger.Debug(d.String(), append([]any{"agent", agent}, excludedAttrs(obs)...)...)
	case autoscale.ActionBlocked:
		logger.Info(d.String(), append([]any{"agent", agent, "backlog", len(obs.WaitingKeys)}, excludedAttrs(obs)...)...)
	case autoscale.ActionDrain, autoscale.ActionUndrain:
		logger.Info(d.String(), "agent", agent)
	case autoscale.ActionScaleUp, autoscale.ActionRetire:
		logger.Info(d.String(), "agent", agent)
		if err := setActive(d.To); err != nil {
			logger.Warn(lane+" autoscale: expanding replicas failed", "agent", agent, "target", d.To, "error", err)
			break
		}
		r.reconcile(ctx, cfg, agentMgr, gov, logger, active)
	}
	r.status = r.withIdentityStatus(r.ctrl.Status(), cfg)
}

// reconcile pushes the config's current agent set into the agent manager
// and governor. ReconcileAgents starts nothing itself and kills the tmux
// session of any replica no longer configured, so a retire needs no
// separate stop.
func (r *scannerAutoscaleRuntime) reconcile(ctx context.Context, cfg *config.Config, agentMgr crux.Runtime, gov *governor.Governor, logger *slog.Logger, active *int) {
	if agentMgr == nil {
		return
	}
	if *active == 0 {
		if err := cfg.ExpandAgentReplicas(); err != nil {
			logger.Warn(r.lane.Label()+" autoscale: expanding replicas failed", "error", err)
			return
		}
	}
	enabled := cfg.EnabledAgents()
	for _, added := range agentMgr.ReconcileAgents(withResearchAgents(enabled)) {
		if ac, ok := cfg.Agents[added]; ok && !ac.OnDemand {
			err := agentMgr.Start(ctx, added)
			if r.noteReplicaStart(r.lane.Label(), added, err, logger) {
				continue
			}
			if err != nil {
				logger.Warn(r.lane.Label()+" autoscale: failed to start replica", "agent", added, "error", err)
			}
		}
	}
	if gov != nil {
		gov.UpdateAgents(enabled)
	}
}

func (r *scannerAutoscaleRuntime) withholdDrainingScanners(agentsDue, agentsSkipped []string) ([]string, []string) {
	return r.withholdDraining(agentsDue, agentsSkipped, scannerAutoscaleSkipReason)
}

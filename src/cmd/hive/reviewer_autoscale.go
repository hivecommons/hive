package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/review/autoscale"
	"github.com/hivecommons/hive/pkg/rotation"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// reviewerAutoscaleSkipReason is the agents_skipped annotation for a
// draining reviewer withheld from the cadence kick.
const reviewerAutoscaleSkipReason = "reviewer-autoscale draining"

// scannerAutoscaleSkipReason is the agents_skipped annotation for a draining
// scanner withheld from the cadence kick.
const scannerAutoscaleSkipReason = "scanner-autoscale draining"

// unknownProviderHeadroom tells the controller no headroom reading exists.
const unknownProviderHeadroom = -1

// reviewerLane and scannerLane name the two lanes the shared controller
// sizes (hivecommons/hive#14685, #21236).
var (
	reviewerLane = autoscale.Lane{Name: "reviewer"}
	scannerLane  = autoscale.Lane{Name: "scanner"}
)

// laneAutoscaler is one lane's process-wide autoscaler. Both lanes share the
// same controller package and guard order; only the demand signal and the
// config band differ. Package-level, like providerBudgetProbe, so
// runEvalCycle's already-long signature does not grow; the eval loop is
// single-threaded but the dashboard reads Status concurrently, hence the
// mutex.
var (
	reviewerAutoscaler = &laneAutoscaleRuntime{lane: reviewerLane, prober: autoscale.NewProber()}
	scannerAutoscaler  = &laneAutoscaleRuntime{lane: scannerLane, prober: autoscale.NewProber()}
)

type laneAutoscaleRuntime struct {
	lane     autoscale.Lane
	mu       sync.Mutex
	ctrl     *autoscale.Controller
	prober   *autoscale.Prober
	headroom rotation.HeadroomReporter
	status   autoscale.Status
	// audit records lane events in the dashboard audit trail; nil in tests
	// and before the dashboard exists.
	audit laneAuditFunc
	// unprovisioned holds replicas whose launch was refused for a missing OS
	// identity (#21682), so each is audited once and shown in Status.
	unprovisioned map[string]bool
}

// SetHeadroomReporter wires the provider headroom probe when rotation is on.
func (r *laneAutoscaleRuntime) SetHeadroomReporter(h rotation.HeadroomReporter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.headroom = h
}

// Draining reports whether name is a replica being retired; the planner and
// the cadence kick both withhold work from it.
func (r *laneAutoscaleRuntime) Draining(name string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ctrl != nil && r.ctrl.Draining(name)
}

// ProviderHeadroomPct is lowestProviderHeadroom over the wired headroom
// reporter, or unknownProviderHeadroom when none is wired. The review
// planner reads it for review.spare_ci_pending (hivecommons/hive#21829).
func (r *laneAutoscaleRuntime) ProviderHeadroomPct() float64 {
	if r == nil {
		return unknownProviderHeadroom
	}
	r.mu.Lock()
	h := r.headroom
	r.mu.Unlock()
	if h == nil {
		return unknownProviderHeadroom
	}
	return lowestProviderHeadroom(h.HeadroomResponse())
}

// Status is the dashboard snapshot; Enabled is false when autoscale is off.
func (r *laneAutoscaleRuntime) Status() autoscale.Status {
	if r == nil {
		return autoscale.Status{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

// withholdDraining removes draining replicas from the cadence kick list,
// reporting them in agentsSkipped like every other gate.
func (r *laneAutoscaleRuntime) withholdDraining(agentsDue, agentsSkipped []string, reason string) ([]string, []string) {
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

// Run folds this cycle's review plan into the reviewer lane.
func (r *laneAutoscaleRuntime) Run(ctx context.Context, cfg *config.Config, plan review.DispatchPlan, agentMgr crux.Runtime, gov *governor.Governor, logger *slog.Logger, now time.Time) {
	if cfg == nil {
		return
	}
	acfg := cfg.Review.Reviewers.Autoscale
	agent := cfg.ReviewerAutoscaleAgent()
	names := cfg.ReviewerAutoscaleReplicas()
	obs := autoscale.Observation{
		Now:                 now,
		DwellThreshold:      stagelabels.Dwell(stagelabels.ReviewPending, cfg.Governor.Labels.Stage.DwellOverrides()),
		MaxParallelReviews:  cfg.Review.EffectiveMaxParallelReviews(),
		Resources:           r.prober.Probe(now),
		ProviderHeadroomPct: unknownProviderHeadroom,
	}
	cause, _, _, _ := dashboard.InferenceBudgetExceeded()
	obs.ProviderBudgetExceeded = cause != ""
	if r.headroom != nil {
		obs.ProviderHeadroomPct = lowestProviderHeadroom(r.headroom.HeadroomResponse())
	}
	byName := make(map[string]*autoscale.Reviewer, len(names))
	for _, name := range names {
		byName[name] = nil
	}
	for _, p := range plan.State.Pending {
		if _, ok := byName[p.Agent]; ok {
			obs.InFlight++
		}
	}
	for _, name := range names {
		rv := autoscale.Reviewer{Name: name, Index: cfg.Agents[name].ReplicaIndex}
		if proc, err := agentMgr.GetStatusFast(name); err == nil && proc != nil {
			rv.Busy = proc.TurnInFlight()
			rv.Saturated = proc.KicksUndeliverable > 0
		}
		for _, p := range plan.State.Pending {
			if p.Agent == name {
				rv.Busy = true
				break
			}
		}
		obs.Reviewers = append(obs.Reviewers, rv)
	}
	for _, w := range plan.Waiting {
		obs.WaitingKeys = append(obs.WaitingKeys, w.Key())
	}
	r.apply(ctx, cfg, acfg, agent, cfg.ReviewerAutoscaleEnabled(), obs, &cfg.ReviewerAutoscaleActive, cfg.SetReviewerAutoscaleActive, agentMgr, gov, logger)
}

// excludedAttrs adds the #21427 PR-covered count to a decision log only when
// it is non-zero, so the reviewer lane's log shape is untouched and a scanner
// operator can see why the demand signal was smaller than the candidate list.
func excludedAttrs(obs autoscale.Observation) []any {
	if obs.ExcludedPREvidence <= 0 {
		return nil
	}
	return []any{"covered_by_prs", obs.ExcludedPREvidence}
}

// apply is the shared decision-and-materialise path. active is the lane's
// runtime target; setActive is the lane's single write path, which also
// re-expands the config's agent set.
func (r *laneAutoscaleRuntime) apply(ctx context.Context, cfg *config.Config, band autoscale.Band, agent string, enabled bool, obs autoscale.Observation, active *int, setActive func(int) error, agentMgr crux.Runtime, gov *governor.Governor, logger *slog.Logger) {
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
	if gov != nil {
		boost := gov.GetState().Boost
		obs.BoostToMax = boost != nil && boost.AutoscaleMax && obs.Now.Before(boost.ExpiresAt) && gov.BoostSelects(agent)
	}
	if *active == 0 {
		*active = band.Clamp(len(obs.Reviewers))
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
func (r *laneAutoscaleRuntime) reconcile(ctx context.Context, cfg *config.Config, agentMgr crux.Runtime, gov *governor.Governor, logger *slog.Logger, active *int) {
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
			if r.noteReplicaStart(added, err, logger) {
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

// lowestProviderHeadroom is the smallest remaining quota across providers
// with a reading, or unknownProviderHeadroom when none has one.
func lowestProviderHeadroom(resp rotation.HeadroomResponse) float64 {
	lowest := float64(unknownProviderHeadroom)
	for _, h := range resp.Providers {
		if h.CapturedAt.IsZero() && !h.Available {
			continue
		}
		pct := float64(h.PctRemaining)
		if lowest < 0 || pct < lowest {
			lowest = pct
		}
	}
	return lowest
}

// withholdDrainingReviewers keeps reviewer waiting/status behaviour on the
// reviewer lane; the scanner lane has its own wrapper.
func (r *laneAutoscaleRuntime) withholdDrainingReviewers(agentsDue, agentsSkipped []string) ([]string, []string) {
	return r.withholdDraining(agentsDue, agentsSkipped, reviewerAutoscaleSkipReason)
}

func (r *laneAutoscaleRuntime) withholdDrainingScanners(agentsDue, agentsSkipped []string) ([]string, []string) {
	return r.withholdDraining(agentsDue, agentsSkipped, scannerAutoscaleSkipReason)
}

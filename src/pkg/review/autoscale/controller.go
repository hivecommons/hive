// Package autoscale sizes a queue-bound agent lane to its backlog
// (hivecommons/hive#14685, hivecommons/hive#21236).
//
// The Controller is a pure decision function over one Observation per
// governor cycle. It never touches agents itself: the caller materialises a
// scale-up by raising the lane's replica count, honours a drain by
// withholding kicks from the named replica, and retires a drained replica
// only when the controller says its turn has ended. Time comes in on the
// Observation, so tests drive it with a fake clock and no sleeps.
//
// One controller serves every lane. A Lane names the agent family (reviewer,
// scanner) for log lines and status; the demand signal is the Observation's
// WaitingKeys and the knobs are the Band interface, so the same guard order,
// streak logic and drain semantics apply to both.
package autoscale

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Action is what the caller should do after an Observe.
type Action string

const (
	// ActionHold means no change this cycle.
	ActionHold Action = "hold"
	// ActionScaleUp means raise the lane to Decision.To replicas.
	ActionScaleUp Action = "scale-up"
	// ActionDrain means stop kicking Decision.Agent; it retires when idle.
	ActionDrain Action = "drain"
	// ActionUndrain means Decision.Agent may be kicked again: demand returned
	// before its turn ended, so keeping it is cheaper than a fresh replica.
	ActionUndrain Action = "undrain"
	// ActionRetire means Decision.Agent is idle and may now be removed,
	// lowering the lane to Decision.To replicas.
	ActionRetire Action = "retire"
	// ActionBlocked means a scale-up was wanted and a guard refused it;
	// Decision.Reason names the guard.
	ActionBlocked Action = "blocked"
)

// Guard names recorded in Decision.Reason when a wanted scale-up is refused.
const (
	GuardAtMax              = "at-max"
	GuardCooldown           = "cooldown"
	GuardSaturated          = "saturated"
	GuardProviderBudget     = "provider-budget"
	GuardProviderHeadroom   = "provider-headroom"
	GuardMaxParallelReviews = "max-parallel-reviews"
	GuardCPU                = "cpu"
	GuardMemory             = "memory"
)

const (
	// SaturationFraction is the share of active reviewers whose last kick
	// failed to reach the CLI prompt above which the lane is treated as
	// saturated: more reviewers would fail the same way, so demand is not the
	// problem.
	SaturationFraction = 0.5
	// MinProviderHeadroomPct is the provider quota remaining below which a
	// scale-up is refused; a new reviewer would only burn the last of it.
	// Below it the review dispatcher also stops spending spare slots on
	// pending-CI heads (ProviderGuard, hivecommons/hive#21830).
	MinProviderHeadroomPct = 10.0
	// mibBytes converts the cgroup's byte counters to the MiB config unit.
	mibBytes = 1024 * 1024
)

// Reviewer is one active replica of a queue-bound lane as the caller sees
// it this cycle. The name is historical: the reviewer lane was the first
// user, and the type is identical for the scanner lane.
type Reviewer struct {
	Name string
	// Index is the replica index (base agent is 1). Drains pick the highest.
	Index int
	// Busy is true while the agent is mid-turn or has a review kick in
	// flight; a draining reviewer is never retired while Busy.
	Busy bool
	// Saturated is true when the agent's most recent kicks were undeliverable
	// ("CLI did not reach input prompt").
	Saturated bool
}

// Resources is the pod's cgroup budget as of this cycle. Known is false when
// no cgroup limits could be read, which disables the resource guard rather
// than blocking (a dev laptop has no cgroup, a pod always does).
type Resources struct {
	Known      bool
	CPULimit   float64
	CPUUsed    float64
	MemLimitMB int
	// MemUsedMB is non-reclaimable resident memory: anonymous pages plus
	// kernel stack and slab. Reclaimable page cache is excluded so a large
	// on-disk cache does not read as memory pressure.
	MemUsedMB   int
	MemLimitSet bool
}

// FreeCPU is the unused share of the CPU quota in cores.
func (r Resources) FreeCPU() float64 { return r.CPULimit - r.CPUUsed }

// FreeMemMB is the unused memory in MiB; unbounded when no limit is set.
func (r Resources) FreeMemMB() int {
	if !r.MemLimitSet {
		return int(^uint(0) >> 1)
	}
	return r.MemLimitMB - r.MemUsedMB
}

// Band is the set of knobs one lane's autoscale config exposes. Both
// review.reviewers.autoscale and scanner.autoscale implement it, so the
// controller reads neither config type directly.
type Band interface {
	EffectiveMin() int
	EffectiveMax() int
	EffectiveTargetBacklog() int
	EffectiveScaleUpCycles() int
	EffectiveScaleDownCycles() int
	EffectiveCooldown() time.Duration
	EffectiveCPUPerReplica() float64
	EffectiveMemPerReplicaMB() int
	Clamp(n int) int
}

// Lane names one agent family under autoscale control.
type Lane struct {
	// Name is the lane's log and status noun: "reviewer" or "scanner".
	// Empty defaults to "reviewer" so an older caller keeps its log shape.
	Name string
}

// Label is the lane noun to render in logs, decisions and status.
func (l Lane) Label() string {
	if l.Name == "" {
		return "reviewer"
	}
	return l.Name
}

// Observation is everything the controller looks at for one cycle.
type Observation struct {
	Now       time.Time
	Reviewers []Reviewer
	// WaitingKeys identify PRs that needed a reviewer this cycle and got
	// none (repo#number@head). The controller ages them across cycles.
	WaitingKeys []string
	// InFlight is the number of review kicks currently pending on the lane.
	InFlight int
	// DwellThreshold is the stage dwell after which a waiting PR counts as
	// late regardless of the backlog ratio; zero disables the age signal.
	DwellThreshold time.Duration
	// MaxParallelReviews is review.max_parallel_reviews; zero disables the
	// slot guard.
	MaxParallelReviews int
	Resources          Resources
	// ProviderBudgetExceeded is the inference budget latch.
	ProviderBudgetExceeded bool
	// ProviderHeadroomPct is the lowest remaining quota across providers;
	// negative when unknown.
	ProviderHeadroomPct float64
	// BoostToMax requests the configured maximum without waiting for backlog.
	// Scale-up guards and cooldown still apply.
	BoostToMax bool
	// ExcludedPREvidence is how many candidate issues this cycle were left
	// out of WaitingKeys because an open PR already covers them (#21427).
	// It is reported in the decision reason so an operator can see why the
	// lane did not grow; zero leaves the reason unchanged.
	ExcludedPREvidence int
}

// Decision is the controller's answer for one cycle.
type Decision struct {
	Action Action
	From   int
	To     int
	Agent  string
	Reason string
	At     time.Time
	// Lane is the lane noun ("reviewer", "scanner"); empty reads "reviewer".
	// Runtime-only: the status block name already tells the lanes apart, so
	// the wire shape of a reviewer decision stays byte-identical.
	Lane string `json:"-"`
}

// String renders the one-line audit form, e.g.
// "reviewer autoscale: 2→3 reason=backlog=7 oldest=41m".
func (d Decision) String() string {
	lane := Lane{Name: d.Lane}.Label()
	switch d.Action {
	case ActionHold:
		return fmt.Sprintf("%s autoscale: hold at %d reason=%s", lane, d.From, d.Reason)
	case ActionDrain, ActionUndrain, ActionRetire:
		return fmt.Sprintf("%s autoscale: %d→%d %s %s reason=%s", lane, d.From, d.To, d.Action, d.Agent, d.Reason)
	case ActionBlocked:
		return fmt.Sprintf("%s autoscale: %d→%d blocked by %s", lane, d.From, d.To, d.Reason)
	default:
		return fmt.Sprintf("%s autoscale: %d→%d reason=%s", lane, d.From, d.To, d.Reason)
	}
}

// Status is the snapshot the dashboard shows.
type Status struct {
	Enabled      bool      `json:"enabled"`
	Agent        string    `json:"agent,omitempty"`
	Min          int       `json:"min"`
	Max          int       `json:"max"`
	Current      int       `json:"current"`
	Target       int       `json:"target"`
	Draining     []string  `json:"draining,omitempty"`
	Backlog      int       `json:"backlog"`
	OldestWait   string    `json:"oldestWait,omitempty"`
	UpStreak     int       `json:"upStreak"`
	DownStreak   int       `json:"downStreak"`
	LastDecision *Decision `json:"lastDecision,omitempty"`
	// Unprovisioned lists replicas the lane did not launch because their OS
	// identity (hive-<name> user, private group, readable token cache) is
	// missing, and RestartReason says what the operator must do
	// (hivecommons/hive#21682). Both are filled by the hive's lane runtime.
	Unprovisioned []string `json:"unprovisioned,omitempty"`
	RestartReason string   `json:"restartReason,omitempty"`
}

// Controller holds the sustained-signal state between cycles.
type Controller struct {
	cfg        Band
	lane       Lane
	agent      string
	firstSeen  map[string]time.Time
	draining   map[string]bool
	upStreak   int
	downStreak int
	lastAction time.Time
	last       *Decision
	backlog    int
	oldest     time.Duration
	excluded   int
	current    int
	target     int
}

// New builds a controller for the named reviewer base agent. It is the
// reviewer lane's constructor and keeps the historical reviewer log shape.
func New(cfg config.ReviewerAutoscaleConfig, agent string) *Controller {
	return NewLane(cfg, Lane{Name: "reviewer"}, agent)
}

// NewLane builds a controller for one lane.
func NewLane(cfg Band, lane Lane, agent string) *Controller {
	return &Controller{
		cfg:       cfg,
		lane:      lane,
		agent:     agent,
		firstSeen: map[string]time.Time{},
		draining:  map[string]bool{},
	}
}

// Agent is the base agent whose replicas the controller sizes.
func (c *Controller) Agent() string {
	if c == nil {
		return ""
	}
	return c.agent
}

// Reconfigure swaps the band and thresholds without losing streaks, and
// reports whether agent differs from the one the controller was managing.
// A different agent is a different lane: the streaks, the cooldown clock,
// the draining set and the last decision all described the old lane's
// reviewers, so they are dropped and the new lane starts clean. The backlog
// ages stay, because they say how long PRs have waited, whichever lane
// serves them.
func (c *Controller) Reconfigure(cfg config.ReviewerAutoscaleConfig, agent string) bool {
	c.cfg = cfg
	if agent == c.agent {
		return false
	}
	c.agent = agent
	c.draining = map[string]bool{}
	c.upStreak, c.downStreak = 0, 0
	c.lastAction = time.Time{}
	c.last = nil
	c.current, c.target = 0, 0
	return true
}

// ReconfigureBand swaps the band for any lane without losing streaks.
func (c *Controller) ReconfigureBand(cfg Band, agent string) {
	c.cfg = cfg
	c.agent = agent
}

// Draining reports whether kicks to name should be withheld.
func (c *Controller) Draining(name string) bool {
	return c != nil && c.draining[name]
}

// DrainingNames lists draining reviewers, sorted.
func (c *Controller) DrainingNames() []string {
	if c == nil || len(c.draining) == 0 {
		return nil
	}
	out := make([]string, 0, len(c.draining))
	for n := range c.draining {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Status returns the dashboard snapshot.
func (c *Controller) Status() Status {
	if c == nil {
		return Status{}
	}
	st := Status{
		Enabled:    true,
		Agent:      c.agent,
		Min:        c.cfg.EffectiveMin(),
		Max:        c.cfg.EffectiveMax(),
		Current:    c.current,
		Target:     c.target,
		Draining:   c.DrainingNames(),
		Backlog:    c.backlog,
		UpStreak:   c.upStreak,
		DownStreak: c.downStreak,
	}
	if c.oldest > 0 {
		st.OldestWait = c.oldest.Round(time.Second).String()
	}
	if c.last != nil {
		d := *c.last
		st.LastDecision = &d
	}
	return st
}

// Observe folds one cycle into the controller and returns what to do.
func (c *Controller) Observe(obs Observation) Decision {
	d := c.observe(obs)
	d.At = obs.Now
	d.Lane = c.lane.Label()
	if d.Action != ActionHold {
		c.last = &d
	}
	return d
}

func (c *Controller) observe(obs Observation) Decision {
	c.ageBacklog(obs)
	c.excluded = obs.ExcludedPREvidence
	active := len(obs.Reviewers)
	c.current = active
	c.pruneDraining(obs.Reviewers)
	serving := active - len(c.draining)
	if serving < 0 {
		serving = 0
	}
	c.target = serving
	min, max := c.cfg.EffectiveMin(), c.cfg.EffectiveMax()

	behind := c.behind(serving, obs.DwellThreshold)
	// Idle: not behind, a replica is free, and one fewer could still hold the
	// backlog. A lane with a steady trickle never reaches zero (#21804).
	spare := serving - 1
	if spare < 0 {
		spare = 0
	}
	idle := !behind && obs.InFlight < active && c.backlog <= c.cfg.EffectiveTargetBacklog()*spare
	if behind {
		c.upStreak++
		c.downStreak = 0
	} else if idle {
		c.downStreak++
		c.upStreak = 0
	} else {
		c.upStreak = 0
		c.downStreak = 0
	}
	// Lowering max below the serving count drains the surplus one replica per
	// cooldown, whatever the backlog (#21804).
	if serving > max && !obs.Now.Before(c.lastAction.Add(c.cfg.EffectiveCooldown())) {
		if name, ok := c.highestActive(obs.Reviewers); ok {
			c.draining[name] = true
			c.downStreak = 0
			c.lastAction = obs.Now
			c.target = serving - 1
			return Decision{Action: ActionDrain, From: serving, To: serving - 1, Agent: name, Reason: fmt.Sprintf("above max %d", max)}
		}
	}
	if obs.BoostToMax {
		c.downStreak = 0
		if name, ok := c.highestDraining(obs.Reviewers); ok && serving < max {
			delete(c.draining, name)
			c.lastAction = obs.Now
			c.target = serving + 1
			return Decision{Action: ActionUndrain, From: serving, To: serving + 1, Agent: name, Reason: "boost to maximum"}
		}
		if active < max {
			if guard := c.scaleUpGuard(obs, active, serving, max); guard != "" {
				return Decision{Action: ActionBlocked, From: serving, To: serving + 1, Reason: guard}
			}
			c.lastAction = obs.Now
			c.target = active + 1
			return Decision{Action: ActionScaleUp, From: active, To: active + 1, Reason: "boost to maximum"}
		}
		return Decision{Action: ActionHold, From: active, To: active, Reason: "boost to maximum"}
	}

	// A drained reviewer whose turn ended is retired before anything else:
	// it completes the earlier decision rather than being a new one.
	if name, ok := c.retirable(obs.Reviewers); ok {
		delete(c.draining, name)
		c.lastAction = obs.Now
		c.target = active - 1
		return Decision{Action: ActionRetire, From: active, To: active - 1, Agent: name, Reason: "idle"}
	}

	reason := c.reason()
	if behind && c.upStreak >= c.cfg.EffectiveScaleUpCycles() {
		// Demand came back while a reviewer was draining: keep it.
		if name, ok := c.highestDraining(obs.Reviewers); ok && serving < max {
			delete(c.draining, name)
			c.upStreak = 0
			c.lastAction = obs.Now
			c.target = serving + 1
			return Decision{Action: ActionUndrain, From: serving, To: serving + 1, Agent: name, Reason: reason}
		}
		if guard := c.scaleUpGuard(obs, active, serving, max); guard != "" {
			return Decision{Action: ActionBlocked, From: serving, To: serving + 1, Reason: guard}
		}
		c.upStreak = 0
		c.lastAction = obs.Now
		c.target = active + 1
		return Decision{Action: ActionScaleUp, From: active, To: active + 1, Reason: reason}
	}

	if idle && c.downStreak >= c.cfg.EffectiveScaleDownCycles() && serving > min && len(c.draining) == 0 {
		if !obs.Now.Before(c.lastAction.Add(c.cfg.EffectiveCooldown())) {
			if name, ok := c.highestActive(obs.Reviewers); ok {
				c.draining[name] = true
				c.downStreak = 0
				c.lastAction = obs.Now
				c.target = serving - 1
				return Decision{Action: ActionDrain, From: serving, To: serving - 1, Agent: name, Reason: fmt.Sprintf("idle for %d cycles", c.cfg.EffectiveScaleDownCycles())}
			}
		}
	}
	return Decision{Action: ActionHold, From: active, To: active, Reason: reason}
}

func (c *Controller) ageBacklog(obs Observation) {
	seen := make(map[string]bool, len(obs.WaitingKeys))
	for _, k := range obs.WaitingKeys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		seen[k] = true
		if _, ok := c.firstSeen[k]; !ok {
			c.firstSeen[k] = obs.Now
		}
	}
	for k := range c.firstSeen {
		if !seen[k] {
			delete(c.firstSeen, k)
		}
	}
	c.backlog = len(seen)
	c.oldest = 0
	for _, t := range c.firstSeen {
		if age := obs.Now.Sub(t); age > c.oldest {
			c.oldest = age
		}
	}
}

func (c *Controller) behind(serving int, dwell time.Duration) bool {
	if c.backlog == 0 {
		return false
	}
	if serving == 0 {
		return true
	}
	if c.backlog > c.cfg.EffectiveTargetBacklog()*serving {
		return true
	}
	return dwell > 0 && c.oldest > dwell
}

func (c *Controller) reason() string {
	reason := fmt.Sprintf("backlog=%d", c.backlog)
	if c.oldest > 0 {
		reason = fmt.Sprintf("backlog=%d oldest=%s", c.backlog, c.oldest.Round(time.Second))
	}
	// #21427: name the issues dropped from the demand signal because an open
	// PR already covers them, so an operator can see why the lane stayed put.
	if c.excluded > 0 {
		reason += fmt.Sprintf(" (%d covered by PRs)", c.excluded)
	}
	return reason
}

func (c *Controller) scaleUpGuard(obs Observation, active, serving, max int) string {
	if serving >= max || active >= max {
		return GuardAtMax
	}
	if obs.Now.Before(c.lastAction.Add(c.cfg.EffectiveCooldown())) {
		return GuardCooldown
	}
	if saturated(obs.Reviewers) {
		return GuardSaturated
	}
	if guard := ProviderGuard(obs.ProviderBudgetExceeded, obs.ProviderHeadroomPct); guard != "" {
		return guard
	}
	if obs.MaxParallelReviews > 0 && active >= obs.MaxParallelReviews {
		return GuardMaxParallelReviews
	}
	if obs.Resources.Known {
		if obs.Resources.CPULimit > 0 && obs.Resources.FreeCPU() < c.cfg.EffectiveCPUPerReplica() {
			return GuardCPU
		}
		// MemUsedMB is the probe's non-reclaimable resident set (anon plus
		// kernel stack and slab), not memory.current, so reclaimable page
		// cache never blocks a scale-up.
		if obs.Resources.FreeMemMB() < c.cfg.EffectiveMemPerReplicaMB() {
			return GuardMemory
		}
	}
	return ""
}

// ProviderGuard is the provider half of the scale-up guards:
// GuardProviderBudget while the inference budget latch is set,
// GuardProviderHeadroom while the lowest provider headroom is below
// MinProviderHeadroomPct, else "". A negative headroomPct means no provider
// has a reading and never fires. The review dispatch planner applies the same
// floor to its spare reviews of pending-CI heads (hivecommons/hive#21830).
func ProviderGuard(budgetExceeded bool, headroomPct float64) string {
	if budgetExceeded {
		return GuardProviderBudget
	}
	if headroomPct >= 0 && headroomPct < MinProviderHeadroomPct {
		return GuardProviderHeadroom
	}
	return ""
}

func saturated(reviewers []Reviewer) bool {
	if len(reviewers) == 0 {
		return false
	}
	n := 0
	for _, r := range reviewers {
		if r.Saturated {
			n++
		}
	}
	return float64(n) >= SaturationFraction*float64(len(reviewers))
}

func (c *Controller) pruneDraining(reviewers []Reviewer) {
	present := make(map[string]bool, len(reviewers))
	for _, r := range reviewers {
		present[r.Name] = true
	}
	for n := range c.draining {
		if !present[n] {
			delete(c.draining, n)
		}
	}
}

func (c *Controller) retirable(reviewers []Reviewer) (string, bool) {
	var best *Reviewer
	for i := range reviewers {
		r := &reviewers[i]
		if !c.draining[r.Name] || r.Busy {
			continue
		}
		if best == nil || r.Index > best.Index {
			best = r
		}
	}
	if best == nil {
		return "", false
	}
	return best.Name, true
}

func (c *Controller) highestDraining(reviewers []Reviewer) (string, bool) {
	return c.highest(reviewers, true)
}

func (c *Controller) highestActive(reviewers []Reviewer) (string, bool) {
	return c.highest(reviewers, false)
}

// highest picks the highest-index reviewer in the draining (or not) set,
// never the base replica (index 1), which is the lane's floor.
func (c *Controller) highest(reviewers []Reviewer, draining bool) (string, bool) {
	var best *Reviewer
	for i := range reviewers {
		r := &reviewers[i]
		if c.draining[r.Name] != draining || r.Index <= 1 {
			continue
		}
		if best == nil || r.Index > best.Index {
			best = r
		}
	}
	if best == nil {
		return "", false
	}
	return best.Name, true
}

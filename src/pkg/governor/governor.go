package governor

import (
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/kickoutcome"
	"github.com/hivecommons/hive/pkg/outputschema"
)

type Mode string

const (
	ModeSurge Mode = "SURGE"
	ModeBusy  Mode = "BUSY"
	ModeQuiet Mode = "QUIET"
	ModeIdle  Mode = "IDLE"
)

type AgentCadence struct {
	Agent          string
	Repo           string
	Interval       time.Duration
	Schedule       config.Cadence
	Paused         bool
	LastOccurrence time.Time
}

type ModeChange struct {
	Timestamp time.Time `json:"timestamp"`
	From      Mode      `json:"from"`
	To        Mode      `json:"to"`
	Reason    string    `json:"reason"`
}

type EvalSnapshot struct {
	Timestamp        int64                     `json:"t"`
	Mode             Mode                      `json:"govMode"`
	QueueIssues      int                       `json:"govIssues"`
	QueuePRs         int                       `json:"govPrs"`
	QueueTotal       int                       `json:"govTotal"`
	QueueHold        int                       `json:"govHold"`
	QueueActive      int                       `json:"govActive"`
	SLAViolations    int                       `json:"sla_violations,omitempty"`
	AgentsKicked     []string                  `json:"agents_kicked,omitempty"`
	Actionable       int                       `json:"actionableCount"`
	OpenPRs          int                       `json:"openPrCount"`
	Mergeable        int                       `json:"mergeableCount"`
	BeadsWorkers     int                       `json:"beadsWorkers"`
	BeadsSupervisor  int                       `json:"beadsSupervisor"`
	Repos            map[string]RepoSnapshot   `json:"repos,omitempty"`
	AgentStats       map[string]map[string]any `json:"agentStats,omitempty"`
	SuppressedLanes  []string                  `json:"suppressed_lanes,omitempty"`
	LaneQueueDepths  map[string]int            `json:"lane_queue_depths,omitempty"`
	LanePauseReasons map[string]string         `json:"lane_pause_reasons,omitempty"`
	CoveredLanes     map[string]LaneCoverage   `json:"covered_lanes,omitempty"`
}

type RepoSnapshot struct {
	Issues int  `json:"issues"`
	PRs    int  `json:"prs"`
	Mode   Mode `json:"mode,omitempty"`
}

type KickRecord struct {
	Timestamp time.Time `json:"timestamp"`
	Agent     string    `json:"agent"`
	Repo      string    `json:"repo,omitempty"`
	// Outcome is how the kicked turn ENDED, stamped after the fact by
	// RecordKickOutcome (#7421): "question", "stand-down", "no-op" or "ended".
	// Empty while the turn is running or when the manager never classified it.
	Outcome       string `json:"outcome,omitempty"`
	OutcomeReason string `json:"outcomeReason,omitempty"`
	// Reason is why an event-driven kick went out (for example "new release
	// requests 2.32.0 -> 2.33.0"), set by RecordKickWithReason. Empty for
	// cadence kicks, whose reason is the schedule itself.
	Reason string `json:"reason,omitempty"`
}

type AgentReportRecord struct {
	Timestamp time.Time `json:"timestamp"`
	Agent     string    `json:"agent"`
	Path      string    `json:"path"`
	Valid     bool      `json:"valid"`
	Lane      string    `json:"lane,omitempty"`
	Kind      string    `json:"kind,omitempty"`
	Summary   string    `json:"summary,omitempty"`
	Error     string    `json:"error,omitempty"`
}

type BudgetInfo struct {
	WeeklyLimit   int64            `json:"weekly_limit"`
	CurrentSpend  int64            `json:"current_spend"`
	CoinLimit     float64          `json:"coin_limit,omitempty"`
	CoinSpend     float64          `json:"coin_spend,omitempty"`
	CoinLabel     string           `json:"coin_label,omitempty"`
	USDLimit      float64          `json:"usd_limit,omitempty"`
	USDSpend      float64          `json:"usd_spend,omitempty"`
	ExhaustedUnit string           `json:"exhausted_unit,omitempty"`
	ByAgent       map[string]int64 `json:"by_agent"`
	ByModel       map[string]int64 `json:"by_model"`
	IgnoredAgents []string         `json:"ignored_agents"`
	// IgnoreAll disables budget kick-suppression for every agent while
	// keeping the limit, window, and alerts intact (the dashboard's
	// global "ignore budget" toggle).
	IgnoreAll bool `json:"ignore_all"`
	// ResetAt is the START of the current budget window; the window ends
	// at ResetAt + BudgetWindowDuration.
	ResetAt time.Time `json:"reset_at"`
	// WindowBaseline is the lifetime token total observed when the current
	// window opened. Spend inside the window is lifetime total minus this.
	WindowBaseline int64 `json:"window_baseline"`
	// CoinWindowBaseline is the lifetime coin total observed when the current
	// window opened, for coin-budget backends such as Bob.
	CoinWindowBaseline float64 `json:"coin_window_baseline,omitempty"`
	// USDWindowBaseline is the lifetime Bob-equivalent USD total observed when
	// the current window opened.
	USDWindowBaseline float64 `json:"usd_window_baseline,omitempty"`
}

// BudgetWindowDuration is the DEFAULT length of one budget accounting
// window; the "weekly" limit applies to spend accumulated within it. As of
// #2323 the effective window is the configured governor.budget.period_days
// (see budgetWindowDuration); this constant is the fallback used when that
// setting is unset/zero.
const BudgetWindowDuration = defaultBudgetWindowDays * 24 * time.Hour

// defaultBudgetWindowDays is the fallback budget-window length in days,
// matching config.defaultBudgetPeriodDays. Used when period_days is unset.
const defaultBudgetWindowDays = 7

// BudgetWarnPct is the DEFAULT percent of the weekly limit at which the soft
// budget warning fires. As of #2323 the effective threshold is the
// configured governor.budget.critical_pct (see budgetWarnPct); this constant
// is the fallback used when that setting is unset/zero.
const BudgetWarnPct = 90

// percentDenominator converts a percentage into a fraction of a whole.
const percentDenominator = 100

// hoursPerDay converts a day count into hours for time.Duration math.
const hoursPerDay = 24

// budgetWindowDuration returns the effective budget-window length. It reads
// the configured governor.budget.period_days (#2323 — previously this value
// was persisted but never read, so the window was silently pinned to 7 days)
// and falls back to the BudgetWindowDuration default when the setting is
// unset/zero (a 0-day window would roll every eval and break budgeting).
// Callers must hold g.mu.
func (g *Governor) budgetWindowDuration() time.Duration {
	if days := g.cfg.Budget.PeriodDays; days > 0 {
		return time.Duration(days) * hoursPerDay * time.Hour
	}
	return BudgetWindowDuration
}

// budgetWarnPct returns the effective soft-warning threshold as an integer
// percent (0-100). It reads the configured governor.budget.critical_pct
// (#2323 — previously persisted but never read, so warnings were silently
// pinned to 90%) and falls back to the BudgetWarnPct default when the
// setting is unset/zero (a 0% threshold would warn immediately). Callers
// must hold g.mu.
func (g *Governor) budgetWarnPct() int {
	if pct := g.cfg.Budget.CriticalPct; pct > 0 {
		return pct
	}
	return BudgetWarnPct
}

// BudgetTransitions reports budget threshold state from a single
// UpdateBudgetFromTotals call. WarnCrossed and ExhaustedCrossed are
// one-shot: they fire at most once per window (flags reset when the window
// rolls). The Active fields reflect the current spend level every call so
// callers can clear alerts that no longer apply.
type BudgetTransitions struct {
	WarnCrossed      bool
	ExhaustedCrossed bool
	Rolled           bool
	WarnActive       bool
	ExhaustedActive  bool
}

type State struct {
	Mode          Mode                       `json:"mode"`
	RepoModes     map[string]Mode            `json:"repo_modes,omitempty"`
	QueueIssues   int                        `json:"queue_issues"`
	QueuePRs      int                        `json:"queue_prs"`
	QueueHold     int                        `json:"queue_hold"`
	Cadences      map[string]AgentCadence    `json:"-"`
	LastKick      map[string]time.Time       `json:"last_kick"`
	Continuous    map[string]ContinuousState `json:"continuous,omitempty"`
	Boost         *BoostState                `json:"boost,omitempty"`
	PendingKicks  []string                   `json:"pending_kicks,omitempty"`
	LastEval      time.Time                  `json:"last_eval"`
	SLAViolations int                        `json:"sla_violations"`
	// BudgetExhausted mirrors the budget gate as of the last eval: the
	// weekly limit is set and window spend has reached it, so kicks for
	// non-exempt agents are suppressed.
	BudgetExhausted     bool              `json:"budget_exhausted"`
	BudgetExhaustedUnit string            `json:"budget_exhausted_unit,omitempty"`
	SuppressedLanes     []string          `json:"suppressed_lanes,omitempty"`
	LanePauseReasons    map[string]string `json:"lane_pause_reasons,omitempty"`
	// CoveredLanes are the contributor-first lanes whose kicks are withheld
	// because a contributor relay covers the role (contributor_first.go).
	// Kept separate from SuppressedLanes on purpose: that list means "paused
	// for budget" to standby dispatch.
	CoveredLanes map[string]LaneCoverage `json:"covered_lanes,omitempty"`
}

// ContinuousState is the governor's in-memory schedule/backoff for one agent
// whose config has continuous: true. It is exposed through status so operators
// can see both the planned re-kick and any backoff after an undeliverable kick.
type ContinuousState struct {
	NextKick time.Time `json:"nextKick,omitempty"`
	// LastKickEnd is when the agent's most recent kick turn ended (the moment
	// the CLI went idle and the re-kick cooldown started). Surfaced in
	// /api/status agents as lastKickEnd / idleSince (see
	// dashboard/agent_continuous_status.go) so the UI can say "idle since 16:31".
	LastKickEnd    time.Time     `json:"lastKickEnd,omitempty"`
	BackoffUntil   time.Time     `json:"backoffUntil,omitempty"`
	Backoff        time.Duration `json:"backoff,omitempty"`
	Failures       int           `json:"failures,omitempty"`
	LastError      string        `json:"lastError,omitempty"`
	Blocked        string        `json:"blocked,omitempty"`
	Kicks          int64         `json:"kicks,omitempty"`
	TokensConsumed int64         `json:"tokensConsumed,omitempty"`
	TokenBaseline  int64         `json:"-"`
	// PresumedTurnEnds counts kicks whose turn-end signal never arrived and
	// were presumed over after the continuous turn ceiling. Non-zero means
	// the manager's pane turn-end detection is missing for this agent.
	PresumedTurnEnds int64 `json:"presumedTurnEnds,omitempty"`
}

const continuousBackoffCap = 30 * time.Minute

const (
	modeHistoryCapacity = 100
	evalHistoryCapacity = 200
	kickHistoryCapacity = 500
)

// Cadence sentinel values the config layer emits. "pause"/"paused" mark an
// agent the operator does not want timer-kicked in a mode; "off" is the
// dashboard's spelling for the same thing. Kept as named constants so the
// governor and the dashboard's display logic agree on the exact strings.
const (
	cadenceValuePause  = "pause"
	cadenceValuePaused = "paused"
	cadenceValueOff    = "off"
)

// idleModeKey is the mode whose cadence entries serve as the per-agent
// fallback when the current mode defines none. This mirrors the dashboard's
// display chain (current mode → idle), so the interval the governor actually
// kicks on is always the interval the agent card shows.
const idleModeKey = "idle"

type Governor struct {
	cfg    config.GovernorConfig
	agents map[string]config.AgentConfig
	state  State
	mu     sync.RWMutex
	logger *slog.Logger

	modeHistory      []ModeChange
	evalHistory      []EvalSnapshot
	kickHistory      []KickRecord
	deferredFixKicks []deferredFixKick
	agentReports     map[string]AgentReportRecord
	kickOutcomes     map[string]KickOutcomeRecord
	// No-progress kick ledger (#22337); see kick_no_progress.go.
	noProgress                    *kickoutcome.Ledger
	noProgressObserver            NoProgressObserver
	pendingKickKeys               map[string]pendingKickKey
	parkedKicks                   map[string]parkedNoProgress
	budget                        BudgetInfo
	now                           func() time.Time
	boostObserver                 func(BoostEvent)
	boostUsageGauge               UsageGauge
	paceUsageGauge                PaceUsageGauge
	continuousAllowInitialCadence bool

	// repoCount is how many repos this hive watches, used to scale the DEFAULT
	// mode thresholds (#3498). Set via SetRepoCount; defaults to 1 so a
	// governor constructed without one behaves exactly as before scaling
	// existed.
	repoCount int

	// lastLadderWarn is the inverted ladder most recently warned about, so the
	// warning fires on the TRANSITION rather than on every re-check. Both
	// callers of warnIfLadderInvertedLocked run on hot paths — UpdateConfig on
	// the ~2-minute reload loop and on every dashboard config save — so an
	// undeduplicated warning would emit a WARN every couple of minutes forever
	// on a hive whose ladder is inverted. Zero value means "nothing warned
	// about"; it is cleared when the ladder becomes healthy so a later
	// re-inversion is reported again.
	lastLadderWarn ladderSnapshot

	// modeChangeObserver is notified after a committed mode change, outside
	// g.mu. See SetModeChangeObserver.
	modeChangeObserver ModeChangeObserver

	// resumeKicks records the last crash-recovery resume kick granted per
	// agent (see AllowResumeKick). In-memory only: after a process restart
	// the startup path re-kicks every eligible agent anyway, so persisting
	// this would not tighten the bound.
	resumeKicks map[string]time.Time

	// One-shot alert flags for the current budget window; reset when the
	// window rolls so each window alerts at most once per threshold.
	budgetWarned           bool
	budgetExhaustedAlerted bool

	// coverage is the governor's memory of which agent roles connected
	// contributor relays are covering (contributor_first.go). Fed by
	// SetContributorCoverage once per eval tick; lazily allocated.
	coverage map[string]coverageRecord

	// paceRoster is the contributor roster the budget pace offload policy
	// picks from (budget_pace_status.go), set by SetPaceOffloadRoster once
	// per eval tick. paceLastRecommendation is the last recommendation
	// ObservePaceOffload logged, so each change is logged once.
	paceRoster             []PaceContributor
	paceLastRecommendation string
}

func New(cfg config.GovernorConfig, agents map[string]config.AgentConfig, logger *slog.Logger) *Governor {
	// Record the initial mode so the timeline always has at least one entry.
	initialChange := ModeChange{
		Timestamp: time.Now(),
		From:      "",
		To:        ModeIdle,
		Reason:    "startup",
	}

	g := &Governor{
		cfg:    cfg,
		agents: agents,
		state: State{
			Mode:       ModeIdle,
			Cadences:   make(map[string]AgentCadence),
			LastKick:   make(map[string]time.Time),
			Continuous: make(map[string]ContinuousState),
		},
		logger:          logger,
		modeHistory:     []ModeChange{initialChange},
		evalHistory:     make([]EvalSnapshot, 0, evalHistoryCapacity),
		kickHistory:     make([]KickRecord, 0, kickHistoryCapacity),
		agentReports:    make(map[string]AgentReportRecord),
		kickOutcomes:    make(map[string]KickOutcomeRecord),
		pendingKickKeys: make(map[string]pendingKickKey),
		parkedKicks:     make(map[string]parkedNoProgress),
		resumeKicks:     make(map[string]time.Time),
		now:             time.Now,
		// 1 repo = scaling is a no-op, so a governor built without a repo count
		// ladders on the same absolute numbers it always did.
		repoCount: 1,
		budget: BudgetInfo{
			ByAgent: make(map[string]int64),
			ByModel: make(map[string]int64),
		},
	}
	g.syncNoProgressLocked(cfg.KickNoProgress)
	return g
}

func (g *Governor) UpdateConfig(cfg config.GovernorConfig) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cfg = cfg
	g.updateCadences()
	g.syncNoProgressLocked(cfg.KickNoProgress)
	g.syncContinuousModeStateLocked(g.now())
	// New config can change both the explicit thresholds and the scaling curve,
	// either of which can invert the ladder.
	g.warnIfLadderInvertedLocked()
}

func (g *Governor) UpdateAgents(agents map[string]config.AgentConfig) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.agents = agents
	g.updateCadences()
	now := g.now()
	for agentName := range g.state.Continuous {
		if _, ok := agents[agentName]; !ok || !g.agentContinuousInCurrentModeLocked(agentName) {
			delete(g.state.Continuous, agentName)
		}
	}
	for agentName := range agents {
		if !g.agentContinuousInCurrentModeLocked(agentName) {
			continue
		}
		g.armContinuousIfIdleLocked(agentName, now)
	}
}

// ModeChangeObserver is notified after a mode change has been committed to the
// governor's state. It is the emission point for the RFC #4001
// governor_mode_change transition.
//
// It is invoked AFTER Evaluate releases g.mu, never inside it. Calling an
// observer under the lock would re-enter the governor from any implementation
// that reads governor state, and hive has already been bitten by exactly that
// class of startup deadlock; it would also put third-party work on a critical
// path holding a hot mutex.
type ModeChangeObserver func(change ModeChange)

// SetModeChangeObserver installs the post-commit mode-change observer. Safe to
// leave unset: a nil observer makes the notification a no-op, which is what
// tests and any non-hook embedding get.
func (g *Governor) SetModeChangeObserver(obs ModeChangeObserver) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.modeChangeObserver = obs
}

// AddModeChangeObserver preserves the existing local observer while attaching
// an optional participant. Both callbacks still run outside the governor lock.
func (g *Governor) AddModeChangeObserver(obs ModeChangeObserver) {
	if obs == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	previous := g.modeChangeObserver
	g.modeChangeObserver = func(change ModeChange) {
		if previous != nil {
			previous(change)
		}
		obs(change)
	}
}

func (g *Governor) Evaluate(queueIssues, queuePRs, queueHold, slaViolations int) []string {
	return g.EvaluateWithRepoDepths(queueIssues, queuePRs, queueHold, slaViolations, nil)
}

// EvaluateWithRepoDepths is the Evaluate variant used by the hive runtime once
// it has per-repo actionable depths from GitHub enumeration. In per_repo
// cadence scope, RepoModes is populated from those depths with threshold
// scaling neutralized (effective repo count 1).
//
// Cadence scheduling remains keyed by agent for this first per_repo slice,
// because agents do not yet declare repo scope and the kick pipeline carries no
// repo identity (#6921). State.Mode therefore remains the aggregate hive mode
// and hive-wide agents continue to use aggregate cadences; RepoModes exposes
// the per-repo pressure for consumers that can act on it.
func (g *Governor) EvaluateWithRepoDepths(queueIssues, queuePRs, queueHold, slaViolations int, repoDepths map[string]RepoSnapshot) []string {
	// pendingModeChange is captured under the lock and dispatched after it is
	// released, so the observer never runs with g.mu held.
	var pendingModeChange *ModeChange
	var observer ModeChangeObserver
	var boostEnded *BoostEvent
	var boostObserver func(BoostEvent)
	defer func() {
		if pendingModeChange != nil && observer != nil {
			observer(*pendingModeChange)
		}
		if boostEnded != nil && boostObserver != nil {
			boostObserver(*boostEnded)
		}
	}()

	g.mu.Lock()
	defer g.mu.Unlock()

	boostEnded = g.expireBoostLocked()
	firstEval := g.state.LastEval.IsZero()
	if boostEnded == nil {
		boostEnded = g.stopBoostIfDoneLocked(queueIssues, queuePRs, !firstEval)
	}
	if boostEnded != nil {
		boostObserver = g.boostObserver
	}
	g.state.QueueIssues = queueIssues
	g.state.QueuePRs = queuePRs
	g.state.QueueHold = queueHold
	g.state.SLAViolations = slaViolations
	g.state.LastEval = time.Now()

	// Queue pressure is actionable issues PLUS open PRs. Issues alone let the
	// governor idle while a large PR backlog sat unmerged (observed 2026-08-03:
	// 23 open PRs, 1 actionable issue → idle cadence → merge sweeps too rare
	// to drain the queue). Held items stay excluded — they are waiting on a
	// human by definition and faster kicks cannot move them.
	newMode := g.computeAggregateMode(queueIssues + queuePRs)
	g.state.RepoModes = nil
	if g.cfg.CadenceScopeMode() == config.CadenceScopePerRepo {
		g.state.RepoModes = g.computeRepoModes(repoDepths)
	}
	modeChanged := newMode != g.state.Mode
	if modeChanged {
		g.logger.Info("governor mode change",
			"from", g.state.Mode,
			"to", newMode,
			"issues", queueIssues,
			"prs", queuePRs,
			"hold", queueHold,
			"sla_violations", slaViolations,
		)
		change := ModeChange{
			Timestamp: time.Now(),
			From:      g.state.Mode,
			To:        newMode,
			Reason:    fmt.Sprintf("queue_depth=%d", queueIssues),
		}
		g.appendModeHistory(change)
		g.state.Mode = newMode
		// Hand the committed change to the deferred dispatcher above, which
		// runs it only after g.mu is released.
		committed := change
		pendingModeChange = &committed
		observer = g.modeChangeObserver
	}

	g.updateCadences()
	if modeChanged || boostEnded != nil {
		g.syncContinuousModeStateLocked(g.now())
	}

	if modeChanged {
		for _, cadence := range g.state.Cadences {
			agentName := cadence.Agent
			if cadence.Paused {
				g.logger.Info("agent cadence: paused by mode",
					"agent", agentName,
					"mode", g.state.Mode,
				)
			} else if cadence.Schedule.Mode() == config.CadenceModeContinuous {
				g.logger.Info("agent cadence: active continuous",
					"agent", agentName,
					"mode", g.state.Mode,
				)
			} else if cadence.Schedule.Mode() != config.CadenceModeInterval {
				g.logger.Info("agent cadence: active time-of-day schedule",
					"agent", agentName,
					"mode", g.state.Mode,
					"schedule", cadence.Schedule.HumanSummary(),
				)
			} else if cadence.Interval > 0 {
				g.logger.Info("agent cadence: active",
					"agent", agentName,
					"mode", g.state.Mode,
					"interval", cadence.Interval.String(),
				)
			}
		}
	}

	g.state.BudgetExhaustedUnit = g.budgetExhaustedUnitLocked()
	g.state.BudgetExhausted = g.state.BudgetExhaustedUnit != ""

	g.continuousAllowInitialCadence = firstEval
	kickReport := g.agentsDueForKickReport()
	g.continuousAllowInitialCadence = false
	due := kickReport.due
	g.state.PendingKicks = agentNamesFromKickKeys(due)
	g.state.SuppressedLanes = kickReport.suppressedLanes
	g.state.LanePauseReasons = kickReport.pauseReasons
	g.state.CoveredLanes = kickReport.coveredLanes

	snap := EvalSnapshot{
		Timestamp:        time.Now().UnixMilli(),
		Mode:             g.state.Mode,
		QueueIssues:      queueIssues,
		QueuePRs:         queuePRs,
		QueueTotal:       queueIssues + queuePRs + queueHold,
		QueueHold:        queueHold,
		QueueActive:      queueIssues + queuePRs,
		SLAViolations:    slaViolations,
		AgentsKicked:     due,
		Actionable:       queueIssues,
		OpenPRs:          queuePRs,
		SuppressedLanes:  cloneStrings(kickReport.suppressedLanes),
		LanePauseReasons: cloneStringMap(kickReport.pauseReasons),
		CoveredLanes:     cloneLaneCoverage(kickReport.coveredLanes),
	}
	g.appendEvalHistory(snap)

	return due
}

func (g *Governor) computeMode(queueDepth int) Mode {
	return g.computeModeForRepoCount(queueDepth, g.thresholdRepoCount())
}

func (g *Governor) computeAggregateMode(queueDepth int) Mode {
	return g.computeModeForRepoCount(queueDepth, g.repoCount)
}

func (g *Governor) computeModeForRepoCount(queueDepth, repoCount int) Mode {
	type modeEntry struct {
		name      Mode
		threshold int
	}

	entries := []modeEntry{
		{ModeSurge, g.thresholdForRepoCount("surge", repoCount)},
		{ModeBusy, g.thresholdForRepoCount("busy", repoCount)},
		{ModeQuiet, g.thresholdForRepoCount("quiet", repoCount)},
	}

	for _, e := range entries {
		if queueDepth > e.threshold {
			return e.name
		}
	}
	return ModeIdle
}

func (g *Governor) computeRepoModes(repoDepths map[string]RepoSnapshot) map[string]Mode {
	if len(repoDepths) == 0 {
		return map[string]Mode{}
	}
	modes := make(map[string]Mode, len(repoDepths))
	for repo, depth := range repoDepths {
		modes[repo] = g.computeModeForRepoCount(depth.Issues+depth.PRs, 1)
	}
	return modes
}

// ladderSnapshot is the set of effective thresholds an inversion warning was
// last emitted for. Comparable by design (all scalars) so deduplication is a
// plain equality check. warned distinguishes "warned about a ladder that
// happens to be all zeros" from the zero value meaning "never warned".
type ladderSnapshot struct {
	surge     int
	busy      int
	quiet     int
	repoCount int
	scope     string
	warned    bool
}

// thresholdFor returns the queue depth at which modeName engages.
//
// The resolution — explicit config wins, otherwise a repo-count-scaled default
// — lives in config.EffectiveThreshold so the dashboard gauge resolves the
// identical number. A mode entry may exist only to carry cadences, with its
// threshold unset (zero); that still falls through to the defaults, because a
// zero threshold would put every non-empty queue in that mode.
func (g *Governor) thresholdFor(modeName string) int {
	return g.thresholdForRepoCount(modeName, g.thresholdRepoCount())
}

func (g *Governor) thresholdForRepoCount(modeName string, repoCount int) int {
	return g.cfg.EffectiveThreshold(modeName, repoCount)
}

func (g *Governor) thresholdRepoCount() int {
	if g.cfg.CadenceScopeMode() == config.CadenceScopePerRepo {
		return 1
	}
	return g.repoCount
}

// SetRepoCount tells the governor how many repos this hive watches, so the
// DEFAULT mode thresholds can scale with hive size (#3498).
//
// It is a separate setter rather than a New/UpdateConfig parameter because the
// count comes from config.Project, not GovernorConfig, and because it changes
// on a different schedule than the governor config does — a dashboard repo edit
// moves it without touching governor settings. It sits beside the existing
// ghClient.SetRepos call on the reload path for the same reason.
//
// A count below 1 is treated as 1: a hive with an empty repos: list still
// watches its primary repo, and a zero would collapse every scaled threshold to
// zero and pin the hive in SURGE.
func (g *Governor) SetRepoCount(n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if n < 1 {
		n = 1
	}
	if n == g.repoCount {
		return
	}
	g.repoCount = n
	g.warnIfLadderInvertedLocked()
}

// warnIfLadderInvertedLocked logs when the effective thresholds do not descend
// surge > busy > quiet.
//
// computeMode tests surge first and returns on the first threshold the queue
// exceeds, so a ladder out of order silently makes a mode unreachable. Mixing
// sources is what newly makes this reachable: before #3498 the three thresholds
// were either all defaults or all hand-set at comparable magnitudes, whereas an
// explicit surge=70 now sits alongside a scaled busy=390 on a 39-repo hive, and
// BUSY can never be entered.
//
// It warns rather than reorders. The inversion is produced by the operator's
// own explicit value, and silently overriding a number they set would be a
// worse surprise than telling them it is being ignored.
//
// The warning is DEDUPLICATED on the ladder it describes, because both callers
// re-check on paths that run constantly: UpdateConfig fires on the ~2-minute
// reload loop and on every dashboard config save, whether or not anything
// changed. Warning each time would put a WARN in the log every couple of
// minutes on a hive that is merely mis-tuned — and an explicit surge beside a
// scaled busy is precisely the configuration #3498 was reported from, so that
// would be the loudest on exactly the hives the change is meant to help. A
// changed inversion is new information and warns again; a repaired ladder
// clears the memo so a later re-inversion is not swallowed.
//
// Caller must hold g.mu.
func (g *Governor) warnIfLadderInvertedLocked() {
	scope := g.cfg.CadenceScopeMode()
	repoCount := g.thresholdRepoCount()
	surge := g.cfg.EffectiveThreshold("surge", repoCount)
	busy := g.cfg.EffectiveThreshold("busy", repoCount)
	quiet := g.cfg.EffectiveThreshold("quiet", repoCount)

	if surge > busy && busy > quiet {
		g.lastLadderWarn = ladderSnapshot{}
		return
	}
	cur := ladderSnapshot{surge: surge, busy: busy, quiet: quiet, repoCount: repoCount, scope: scope, warned: true}
	if cur == g.lastLadderWarn {
		return
	}
	g.lastLadderWarn = cur
	g.logger.Warn("governor mode thresholds are not in descending order — a mode is unreachable",
		"surge", surge,
		"busy", busy,
		"quiet", quiet,
		"repo_count", repoCount,
		"cadence_scope", scope,
		"threshold_scaling", g.cfg.ThresholdScalingMode(),
		"hint", "an explicit governor.modes.<mode>.threshold is never scaled; set the others explicitly too, or remove it to let all three scale",
	)
}

// updateCadences recomputes every agent's effective cadence for the current
// mode. Resolution chain per agent: current-mode entry → idle-mode entry →
// none (no timer kicks) — the same chain the dashboard uses to display the
// agent's interval, so kick timing and the "next run" card always agree.
//
// The result REPLACES the previous cadence state. Before #2573 an agent
// missing from the current mode's cadence map silently KEPT the interval
// from whichever mode last defined one, so a hive leaving a short-cadence
// mode kept kicking on the short interval while the dashboard displayed the
// configured (longer) one — burning backend tokens faster than any cadence
// the operator could see or set.
func (g *Governor) updateCadences() {
	aggregateModeName := modeToConfigKey(g.state.Mode)
	cadences := make(map[string]AgentCadence, len(g.agents))

	for agentName := range g.agents {
		repos := []string{""}
		if g.agentUsesRepoScope(agentName) {
			repos = sortedRepoModeKeys(g.state.RepoModes)
		}
		for _, repo := range repos {
			modeName := aggregateModeName
			if repo != "" {
				modeName = modeToConfigKey(g.state.RepoModes[repo])
			}
			g.addCadenceForTarget(cadences, modeName, agentName, repo)
		}
	}

	g.state.Cadences = cadences
	g.normalizeLastKickKeysLocked()
}

func (g *Governor) addCadenceForTarget(cadences map[string]AgentCadence, modeName, agentName, repo string) {
	cadence, ok := g.resolveCadence(modeName, agentName)
	if ok && strings.EqualFold(strings.TrimSpace(cadence.Interval()), cadenceValueOff) {
		return
	}
	if ok && cadence.IsPaused() {
		key := config.CadenceTargetKey(agentName, repo)
		cadences[key] = AgentCadence{Agent: agentName, Repo: repo, Paused: true}
		return
	}
	if g.boostSelectsLocked(agentName) {
		if ok && cadence.Validate() != nil {
			return
		}
		cadence, ok = config.NewIntervalCadence(config.CadenceModeContinuous), true
	}
	if !ok {
		return
	}

	key := config.CadenceTargetKey(agentName, repo)
	if err := cadence.Validate(); err != nil {
		g.logger.Warn("invalid cadence — agent will receive no timer kicks until fixed",
			"agent", agentName,
			"repo", repo,
			"mode", modeName,
			"value", cadence.String(),
			"error", err,
		)
		return
	}

	entry := AgentCadence{Agent: agentName, Repo: repo, Schedule: cadence}
	if cadence.Mode() == config.CadenceModeContinuous {
		cadences[key] = entry
		return
	}
	if cadence.Mode() == config.CadenceModeInterval {
		dur, err := time.ParseDuration(cadence.Interval())
		if err != nil {
			g.logger.Warn("invalid cadence duration — agent will receive no timer kicks until fixed",
				"agent", agentName,
				"repo", repo,
				"mode", modeName,
				"value", cadence.Interval(),
				"error", err,
			)
			return
		}
		entry.Interval = dur
		if ac, ok := g.agents[agentName]; ok && ac.ReplicaIndex > 1 && ac.ReplicaCount > 1 && g.state.LastKick[key].IsZero() && g.state.LastKick[agentName].IsZero() {
			offset := time.Duration(int64(dur) * int64(ac.ReplicaIndex-1) / int64(ac.ReplicaCount))
			g.state.LastKick[key] = g.now().Add(-dur + offset)
		}
	}
	cadences[key] = entry
}

func sortedRepoModeKeys(repoModes map[string]Mode) []string {
	if len(repoModes) == 0 {
		return nil
	}
	repos := make([]string, 0, len(repoModes))
	for repo := range repoModes {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	return repos
}

func (g *Governor) agentUsesRepoScope(agentName string) bool {
	if g.cfg.CadenceScopeMode() != config.CadenceScopePerRepo {
		return false
	}
	if ac, ok := g.agents[agentName]; ok {
		if ac.UsesRepoScopedCadence() {
			return true
		}
		if ac.ReplicaOf != "" {
			if base, ok := g.agents[ac.ReplicaOf]; ok {
				return base.UsesRepoScopedCadence()
			}
		}
	}
	return false
}

func (g *Governor) normalizeLastKickKeysLocked() {
	active := make(map[string]bool, len(g.state.Cadences))
	for key := range g.state.Cadences {
		active[key] = true
	}

	for agentName := range g.agents {
		if g.agentUsesRepoScope(agentName) {
			legacy := g.state.LastKick[agentName]
			migrated := false
			for key := range active {
				agent, repo := config.SplitCadenceTargetKey(key)
				if agent != agentName || repo == "" {
					continue
				}
				migrated = true
				if g.state.LastKick[key].IsZero() && !legacy.IsZero() {
					g.state.LastKick[key] = legacy
				}
			}
			if migrated {
				delete(g.state.LastKick, agentName)
			}
			continue
		}

		legacyKey := config.CadenceTargetKey(agentName, "")
		latest := g.state.LastKick[legacyKey]
		for key, ts := range g.state.LastKick {
			agent, repo := config.SplitCadenceTargetKey(key)
			if agent != agentName || repo == "" {
				continue
			}
			if latest.IsZero() || ts.After(latest) {
				latest = ts
			}
		}
		if !latest.IsZero() {
			g.state.LastKick[legacyKey] = latest
		}
		for key := range g.state.LastKick {
			agent, repo := config.SplitCadenceTargetKey(key)
			if agent == agentName && repo != "" {
				delete(g.state.LastKick, key)
			}
		}
	}
}

// resolveCadence returns the configured cadence string for one agent in one
// mode, falling back to the idle mode's entry when the mode defines none.
func (g *Governor) resolveCadence(modeName, agentName string) (config.Cadence, bool) {
	baseName := agentName
	if ac, ok := g.agents[agentName]; ok && ac.ReplicaOf != "" {
		baseName = ac.ReplicaOf
	}
	if mode, ok := g.cfg.Modes[modeName]; ok {
		if c, ok := mode.Cadences[agentName]; ok {
			return c, true
		}
		if baseName != agentName {
			if c, ok := mode.Cadences[baseName]; ok {
				return c, true
			}
		}
	}
	if modeName == idleModeKey {
		return "", false
	}
	if mode, ok := g.cfg.Modes[idleModeKey]; ok {
		if c, ok := mode.Cadences[agentName]; ok {
			return c, true
		}
		if baseName != agentName {
			if c, ok := mode.Cadences[baseName]; ok {
				return c, true
			}
		}
	}
	return "", false
}

// budgetExhausted reports whether the weekly budget gate is closed.
// WeeklyLimit == 0 means budgeting is entirely off; IgnoreAll keeps the
// limit and alerts but opens the kick gate. Caller must hold g.mu.
func (g *Governor) budgetExhausted() bool {
	return g.budgetExhaustedUnitLocked() != ""
}

func (g *Governor) budgetExhaustedUnitLocked() string {
	if g.budget.IgnoreAll {
		return ""
	}
	current := strings.TrimSpace(g.budget.ExhaustedUnit)
	if current != "" && g.budgetUnitExhaustedLocked(current) {
		return current
	}
	for _, unit := range []string{"tokens", "coins", "usd"} {
		if g.budgetUnitExhaustedLocked(unit) {
			return unit
		}
	}
	return ""
}

func (g *Governor) budgetUnitExhaustedLocked(unit string) bool {
	switch unit {
	case "tokens":
		return g.budget.WeeklyLimit > 0 && g.budget.CurrentSpend >= g.budget.WeeklyLimit
	case "coins":
		return g.budget.CoinLimit > 0 && g.budget.CoinSpend >= g.budget.CoinLimit
	case "usd":
		return g.budget.USDLimit > 0 && g.budget.USDSpend >= g.budget.USDLimit
	default:
		return false
	}
}

type kickReport struct {
	due             []string
	suppressedLanes []string
	pauseReasons    map[string]string
	coveredLanes    map[string]LaneCoverage
}

const budgetExhaustedPauseReason = "budget_exhausted"

func (g *Governor) agentsDueForKick() []string {
	return g.agentsDueForKickReport().due
}

func (g *Governor) agentsDueForKickReport() kickReport {
	now := g.now()
	exhausted := g.budgetExhausted()
	// IgnoredAgents are exempt from budget suppression: they keep getting
	// kicked even when the weekly budget is exhausted.
	exempt := make(map[string]bool, len(g.budget.IgnoredAgents))
	for _, name := range g.budget.IgnoredAgents {
		exempt[name] = true
	}
	suppressed := 0
	suppressedSet := map[string]struct{}{}

	keys := make([]string, 0, len(g.state.Cadences))
	for key := range g.state.Cadences {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	type candidate struct {
		key      string
		last     time.Time
		interval time.Duration
	}
	selected := make(map[string]candidate)
	agentOrder := []string{}
	for _, cadenceKey := range keys {
		cadence := g.state.Cadences[cadenceKey]
		agentName := cadence.Agent
		if cadence.Paused {
			continue
		}
		if ac, ok := g.agents[agentName]; ok && g.agentContinuousInCurrentModeLocked(agentName) {
			if g.continuousBudgetBlockedLocked(ac) {
				st := g.state.Continuous[agentName]
				st.Blocked = "budget"
				st.NextKick = time.Time{}
				g.state.Continuous[agentName] = st
			} else {
				st, ok := g.state.Continuous[agentName]
				allowCadenceDue := false
				if ok && st.Blocked == "budget" && st.NextKick.IsZero() {
					st.Blocked = ""
					g.state.Continuous[agentName] = st
				} else {
					if !ok || st.NextKick.IsZero() {
						_, noPriorKick := g.armContinuousIfIdleLocked(agentName, now)
						if !noPriorKick {
							continue
						}
						allowCadenceDue = true
						st = g.state.Continuous[agentName]
					}
					if !allowCadenceDue && g.continuousAllowInitialCadence && now.Before(st.NextKick) && g.state.LastKick[cadenceKey].IsZero() {
						allowCadenceDue = true
					}
					if !allowCadenceDue && now.Before(st.NextKick) {
						continue
					}
					if !st.BackoffUntil.IsZero() && now.Before(st.BackoffUntil) {
						continue
					}
					if _, _, blocked := g.continuousBlockerLocked(agentName); blocked != "" {
						st.Blocked = continuousBlockerStatus(blocked)
						st.NextKick = time.Time{}
						g.state.Continuous[agentName] = st
						continue
					}
					if _, ok := selected[agentName]; !ok {
						agentOrder = append(agentOrder, agentName)
					}
					selected[agentName] = candidate{key: cadenceKey, last: g.state.LastKick[cadenceKey], interval: cadence.Interval}
					continue
				}
			}
		}
		if cadence.Schedule.Mode() == config.CadenceModeContinuous {
			continue
		}
		if cadence.Interval == 0 && cadence.Schedule.Mode() == config.CadenceModeInterval {
			continue
		}
		if ac, ok := g.agents[agentName]; ok && ac.OnDemand {
			continue
		}
		if ac, ok := g.agents[agentName]; ok && !ac.UsesGovernorKick() {
			continue
		}
		if exhausted && !exempt[agentName] {
			suppressed++
			suppressedSet[agentName] = struct{}{}
			continue
		}
		// Contributor-first: a connected contributor relay is acting as this
		// role, so the resident agent's kick is withheld (contributor_first.go).
		// Checked AFTER the budget gate so a lane that is both out of budget
		// and covered still reads as paused for budget, which is what standby
		// dispatch keys on.
		if _, covered := g.contributorCoveredLocked(agentName); covered {
			continue
		}

		lastKick := g.state.LastKick[cadenceKey]
		due := false
		if cadence.Schedule.Mode() != config.CadenceModeInterval {
			if occurrence, ok := cadence.Schedule.DueOccurrence(lastKick, now, config.CadenceCatchUpWindow); ok {
				cadence.LastOccurrence = occurrence
				g.state.Cadences[cadenceKey] = cadence
				due = true
			}
		} else if lastKick.IsZero() || now.Sub(lastKick) >= cadence.Interval {
			due = true
		} else if g.questionRekickDueLocked(agentName, lastKick, now) {
			// #7421: the last kick ended on a clarifying question — nothing was
			// produced, so waiting out the full interval is waiting for nothing.
			due = true
		}
		if !due {
			continue
		}
		if _, ok := selected[agentName]; !ok {
			agentOrder = append(agentOrder, agentName)
			selected[agentName] = candidate{key: cadenceKey, last: lastKick, interval: cadence.Interval}
			continue
		}
		cur := selected[agentName]
		if cadence.Interval > 0 && (cur.interval == 0 || cadence.Interval < cur.interval) {
			selected[agentName] = candidate{key: cadenceKey, last: lastKick, interval: cadence.Interval}
			continue
		}
		if cur.interval > 0 && cadence.Interval > cur.interval {
			continue
		}
		if cur.last.IsZero() && !lastKick.IsZero() {
			continue
		}
		if lastKick.IsZero() || lastKick.Before(cur.last) {
			selected[agentName] = candidate{key: cadenceKey, last: lastKick, interval: cadence.Interval}
		}
	}

	due := make([]string, 0, len(agentOrder))
	for _, agentName := range agentOrder {
		due = append(due, selected[agentName].key)
	}

	if exhausted && g.logger != nil {
		g.logger.Info("budget exhausted — suppressing kicks",
			"spend", g.budget.CurrentSpend,
			"limit", g.budget.WeeklyLimit,
			"suppressed", suppressed,
		)
	}

	suppressedLanes := make([]string, 0, len(suppressedSet))
	pauseReasons := make(map[string]string, len(suppressedSet))
	for lane := range suppressedSet {
		suppressedLanes = append(suppressedLanes, lane)
		pauseReasons[lane] = budgetExhaustedPauseReason
	}
	sort.Strings(suppressedLanes)

	return kickReport{due: due, suppressedLanes: suppressedLanes, pauseReasons: pauseReasons, coveredLanes: g.coveredLanesLocked()}
}

// armContinuousIfIdleLocked seeds the first continuous re-kick when continuous
// mode becomes effective while the agent is idle. It refuses to arm while the
// most recent kick has no recorded outcome yet, which is the governor's signal
// that the kicked turn may still be running. Callers must hold g.mu.
func (g *Governor) armContinuousIfIdleLocked(agentName string, at time.Time) (bool, bool) {
	ac, ok := g.agents[agentName]
	if !ok || !g.agentContinuousInCurrentModeLocked(agentName) {
		return false, false
	}
	if at.IsZero() {
		at = g.now()
	}
	if g.state.Continuous == nil {
		g.state.Continuous = make(map[string]ContinuousState)
	}
	st := g.state.Continuous[agentName]
	if !st.NextKick.IsZero() {
		return false, false
	}
	cadenceKey, _, blocker := g.continuousBlockerLocked(agentName)
	if blocker != "" {
		st.NextKick = time.Time{}
		st.Blocked = continuousBlockerStatus(blocker)
		g.state.Continuous[agentName] = st
		return false, false
	}
	if g.presumeStaleTurnEndedLocked(agentName, cadenceKey, at) {
		st = g.state.Continuous[agentName]
	}
	idle, noPriorKick := g.continuousIdleForCadenceLocked(agentName, cadenceKey)
	if !idle {
		return false, false
	}
	cooldown := ac.EffectiveContinuousCooldown()
	st.NextKick = at.Add(cooldown)
	st.BackoffUntil = time.Time{}
	st.Backoff = 0
	st.Failures = 0
	st.LastError = ""
	st.Blocked = ""
	g.state.Continuous[agentName] = st
	if g.logger != nil {
		g.logger.Info("continuous armed on enable", "agent", agentName, "cadence_key", cadenceKey, "cooldown", cooldown.String(), "next_kick", st.NextKick.UTC().Format(time.RFC3339))
	}
	return true, noPriorKick
}

func (g *Governor) syncContinuousModeStateLocked(now time.Time) {
	if g.state.Continuous == nil {
		g.state.Continuous = make(map[string]ContinuousState)
	}
	for agentName := range g.state.Continuous {
		if !g.agentContinuousInCurrentModeLocked(agentName) {
			delete(g.state.Continuous, agentName)
		}
	}
	for agentName := range g.agents {
		if g.agentContinuousInCurrentModeLocked(agentName) {
			g.armContinuousIfIdleLocked(agentName, now)
		}
	}
}

func (g *Governor) agentContinuousInCurrentModeLocked(agentName string) bool {
	ac, ok := g.agents[agentName]
	if !ok {
		return false
	}
	if g.boostSelectsLocked(agentName) {
		return true
	}
	modeName := modeToConfigKey(g.state.Mode)
	cadence, _ := g.resolveCadence(modeName, agentName)
	return ac.ContinuousInMode(modeName, cadence)
}

func (g *Governor) continuousIdleForCadenceLocked(agentName, cadenceKey string) (bool, bool) {
	lastKick := g.state.LastKick[cadenceKey]
	if lastKick.IsZero() {
		return true, true
	}
	rec, ok := g.kickOutcomes[agentName]
	if !ok {
		return false, false
	}
	return !rec.At.Before(lastKick), false
}

func (g *Governor) continuousBlockerLocked(agentName string) (string, AgentCadence, string) {
	cadenceKey, cadence, ok := g.resumeCadenceForAgent(agentName)
	if !ok {
		return "", AgentCadence{}, "unscheduled"
	}
	if !g.agentContinuousInCurrentModeLocked(agentName) {
		return cadenceKey, cadence, "not_in_mode"
	}
	if cadence.Paused {
		return cadenceKey, cadence, "paused_in_mode"
	}
	ac, ok := g.agents[agentName]
	if !ok {
		return cadenceKey, cadence, "unknown_agent"
	}
	if !ac.Enabled {
		return cadenceKey, cadence, "disabled"
	}
	if ac.Paused {
		return cadenceKey, cadence, "paused"
	}
	if ac.OnDemand || !ac.UsesGovernorKick() {
		return cadenceKey, cadence, "on_demand"
	}
	if g.budgetExhausted() && !g.budgetExempt(agentName) {
		return cadenceKey, cadence, "budget_exhausted"
	}
	if g.continuousBudgetBlockedLocked(ac) {
		return cadenceKey, cadence, "budget"
	}
	if _, covered := g.contributorCoveredLocked(agentName); covered {
		return cadenceKey, cadence, contributorCoveringPauseReason
	}
	return cadenceKey, cadence, ""
}

func (g *Governor) continuousBudgetBlockedLocked(ac config.AgentConfig) bool {
	if g.budget.IgnoreAll {
		return false
	}
	if g.budget.CoinLimit > 0 && g.budget.CoinSpend >= g.budget.CoinLimit {
		return true
	}
	if g.budget.USDLimit > 0 && g.budget.USDSpend >= g.budget.USDLimit {
		return true
	}
	if g.budget.WeeklyLimit <= 0 {
		return false
	}
	pct := ac.EffectiveContinuousBudgetPct()
	threshold := g.budget.WeeklyLimit * int64(pct) / percentDenominator
	if threshold <= 0 {
		threshold = 1
	}
	return g.budget.CurrentSpend >= threshold
}

func continuousBlockerStatus(blocker string) string {
	if blocker == "budget_exhausted" {
		return "budget"
	}
	return blocker
}

// AgentEligibleForCELKick reports whether an agent selected by an ADDITIVE CEL
// trigger rule (see pkg/celtrigger) may be kicked this cycle. It applies the
// SAME hard gates as agentsDueForKick — cadence-pause, exhausted budget (unless
// the agent is budget-exempt), on-demand, and the kick channel — so a CEL match
// can never bypass a paused agent or an exhausted budget.
//
// It deliberately does NOT apply the cadence-DUE (interval-elapsed) check that
// agentsDueForKick uses: a CEL rule is event-driven — the matching event IS the
// trigger — so requiring the periodic interval to have elapsed would defeat the
// purpose of declarative event routing. The other gates (pause/budget/on-demand)
// are unconditional and are all still enforced here. This keeps CEL strictly
// additive: it can only ever add an agent the governor's own gates already allow.
func (g *Governor) AgentEligibleForCELKick(agentName string) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()

	// Cadence-pause: an agent paused by the current mode is never kicked.
	for key, cadence := range g.state.Cadences {
		cadenceAgent, _ := config.SplitCadenceTargetKey(key)
		if (cadence.Agent == agentName || cadenceAgent == agentName) && cadence.Paused {
			return false
		}
	}

	// On-demand and non-kick-channel agents are never governor/event-kicked.
	if ac, ok := g.agents[agentName]; ok {
		if ac.OnDemand {
			return false
		}
		if !ac.UsesGovernorKick() {
			return false
		}
	}

	// Budget gate: when the weekly budget is exhausted, only budget-exempt
	// agents may still be kicked — identical to agentsDueForKick.
	if g.budgetExhausted() && !g.budgetExempt(agentName) {
		return false
	}

	// Contributor-first gate: identical to agentsDueForKick, so an event
	// kick cannot bypass a lane a contributor relay is covering.
	if _, covered := g.contributorCoveredLocked(agentName); covered {
		return false
	}

	return true
}

// budgetExempt reports whether the named agent is on the budget exemption
// list (kicked even when the weekly budget is exhausted). Caller must hold g.mu.
func (g *Governor) budgetExempt(agentName string) bool {
	for _, name := range g.budget.IgnoredAgents {
		if name == agentName {
			return true
		}
	}
	return false
}

// BudgetGateClosedFor reports whether the weekly budget gate stops a kick
// to agentName: the budget is exhausted and the agent is not on the
// exemption list. Task workflows (hivecommons/hive#20642) ask before every
// step kick and pause the run instead of failing it.
func (g *Governor) BudgetGateClosedFor(agentName string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.budgetExhausted() && !g.budgetExempt(agentName)
}

// AllowResumeKick reports whether a crash-restarted agent may receive an
// immediate "resume" kick ahead of its scheduled cadence slot, and records
// the grant. The early kick exists so an agent whose CLI crashed mid-task
// resumes promptly instead of idling until the next scheduled kick.
//
// Before #2573 this was UNCONDITIONAL: every crash restart earned a kick, so
// a crash-looping CLI was restarted AND kicked on every governor eval cycle
// (default 5 minutes) — burning backend tokens ("Bob coins") continuously on
// agents the operator had set to multi-hour cadences, and bypassing the
// budget gate as well. The gates, in order:
//
//   - the agent must have an active cadence in the current mode: a mode
//     "pause"/"off" (or no cadence at all) means the operator wants no timer
//     work, and a crash must not override that;
//   - on-demand and non-kick-channel agents never get resume kicks (they are
//     never timer-kicked at all);
//   - the budget gate must be open for the agent, with the same exemption
//     list as scheduled kicks;
//   - at most ONE resume kick per cadence interval: a crash loop gets its
//     first resume, then waits for the next scheduled slot, bounding worst-
//     case kick frequency at two per interval (one scheduled + one resume)
//     instead of one per eval cycle.
//
// AllowResumeKickReason returns the same verdict with the refusal reason.
func (g *Governor) AllowResumeKick(agentName string) bool {
	allowed, _ := g.AllowResumeKickReason(agentName)
	return allowed
}

// ResumeRefusal names why the resume-kick gate refused a crash-restarted
// agent (#9612). Only ResumeRefusalIntervalThrottle means "a scheduled kick is
// coming"; every other reason means the agent is idle by configuration (or by
// budget), so no kick will arrive on its own.
type ResumeRefusal string

// Resume-kick gate verdicts, in the order the gate checks them.
const (
	// ResumeAllowed is the zero value: the gate would grant a resume kick.
	ResumeAllowed ResumeRefusal = ""
	// ResumeRefusalUnscheduled: no cadence entry in the current mode (cadence
	// "off", or no cadence at all), so the governor never timer-kicks it.
	ResumeRefusalUnscheduled ResumeRefusal = "unscheduled"
	// ResumeRefusalPausedInMode: the current mode's cadence is "pause".
	ResumeRefusalPausedInMode ResumeRefusal = "paused_in_mode"
	// ResumeRefusalNotInterval: the cadence is not a positive interval (a
	// time-of-day schedule, or a zero interval), so there is no per-interval
	// resume allowance.
	ResumeRefusalNotInterval ResumeRefusal = "not_interval"
	// ResumeRefusalOnDemand: on-demand or non-kick-channel agents are never
	// timer-kicked.
	ResumeRefusalOnDemand ResumeRefusal = "on_demand"
	// ResumeRefusalBudgetExhausted: the weekly budget is exhausted and the
	// agent is not budget-exempt.
	ResumeRefusalBudgetExhausted ResumeRefusal = "budget_exhausted"
	// ResumeRefusalIntervalThrottle: the agent already had its one resume kick
	// this cadence interval; its next scheduled kick will reach it.
	ResumeRefusalIntervalThrottle ResumeRefusal = "interval_throttle"
)

// AllowResumeKickReason is AllowResumeKick with the refusal reason (#9612).
// The grant is recorded (and so starts the one-per-interval throttle) ONLY
// when allowed is true.
func (g *Governor) AllowResumeKickReason(agentName string) (bool, ResumeRefusal) {
	g.mu.Lock()
	defer g.mu.Unlock()

	cadenceKey, _, refusal := g.resumeKickVerdictLocked(agentName)
	if refusal != ResumeAllowed {
		return false, refusal
	}
	g.resumeKicks[cadenceKey] = g.now()
	return true, ResumeAllowed
}

// ResumeKickVerdict reports what the resume-kick gate WOULD answer for
// agentName right now, and the agent's cadence interval in the current mode
// (0 when it has no interval cadence), WITHOUT recording a grant. It is the
// read-only view the resume-kick-held banner reconciles against (#9612).
func (g *Governor) ResumeKickVerdict(agentName string) (ResumeRefusal, time.Duration) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	_, interval, refusal := g.resumeKickVerdictLocked(agentName)
	return refusal, interval
}

// resumeKickVerdictLocked applies the AllowResumeKick gates in order and
// returns the cadence key, the cadence interval, and the first refusal (or
// ResumeAllowed). It never mutates state. Caller must hold g.mu.
func (g *Governor) resumeKickVerdictLocked(agentName string) (string, time.Duration, ResumeRefusal) {
	cadenceKey, cadence, ok := g.resumeCadenceForAgent(agentName)
	if !ok {
		return "", 0, ResumeRefusalUnscheduled
	}
	interval := cadence.Interval
	if cadence.Schedule.Mode() != config.CadenceModeInterval {
		interval = 0
	}
	if cadence.Paused {
		return cadenceKey, interval, ResumeRefusalPausedInMode
	}
	if cadence.Interval <= 0 && cadence.Schedule.Mode() == config.CadenceModeInterval {
		return cadenceKey, interval, ResumeRefusalNotInterval
	}
	if ac, ok := g.agents[agentName]; ok && (ac.OnDemand || !ac.UsesGovernorKick()) {
		return cadenceKey, interval, ResumeRefusalOnDemand
	}
	if g.budgetExhausted() && !g.budgetExempt(agentName) {
		return cadenceKey, interval, ResumeRefusalBudgetExhausted
	}
	if _, covered := g.contributorCoveredLocked(agentName); covered {
		return cadenceKey, interval, ResumeRefusalContributorCovering
	}
	if cadence.Schedule.Mode() != config.CadenceModeInterval {
		return cadenceKey, interval, ResumeRefusalNotInterval
	}
	if last, ok := g.resumeKicks[cadenceKey]; ok && g.now().Sub(last) < cadence.Interval {
		return cadenceKey, interval, ResumeRefusalIntervalThrottle
	}
	return cadenceKey, interval, ResumeAllowed
}

func (g *Governor) resumeCadenceForAgent(agentName string) (string, AgentCadence, bool) {
	if cadence, ok := g.state.Cadences[agentName]; ok {
		return agentName, cadence, true
	}
	for key, cadence := range g.state.Cadences {
		if cadence.Agent == agentName {
			return key, cadence, true
		}
	}
	return "", AgentCadence{}, false
}

func (g *Governor) RecordKick(agentName string) {
	g.RecordKickForRepo(agentName, "")
}

func (g *Governor) RecordKickForRepo(agentName, repo string) {
	g.RecordKickForRepoAt(agentName, repo, time.Time{})
}

// RecordKickForRepoAt records a delivered kick that went out at kickedAt (zero
// means now). The dispatch pass applies delivery effects in message order, so
// this can run minutes after the kick was typed while an earlier agent's lane
// waited out a prompt timeout. If the kicked turn has ALREADY ended by then
// (a kick outcome newer than kickedAt), the continuous scheduler has already
// armed the next re-kick from that turn end, and zeroing NextKick here would
// leave the agent idle with no re-arm path until the turn-ceiling presumption
// — the hosted scanner sat at its prompt for 45 minutes this way after a
// 3-minute turn. In that case the kick is counted but the schedule is kept.
func (g *Governor) RecordKickForRepoAt(agentName, repo string, kickedAt time.Time) {
	g.recordKick(agentName, repo, "", kickedAt)
}

// RecordKickWithReason records an event-driven kick of agentName and keeps
// reason on its kick-history entry, so the dashboard and persisted history
// say why the kick went out (the release-feed watcher, #18494).
func (g *Governor) RecordKickWithReason(agentName, reason string) {
	g.recordKick(agentName, "", reason, time.Time{})
}

func (g *Governor) recordKick(agentName, repo, reason string, kickedAt time.Time) {
	g.recordKickKeyed(agentName, repo, reason, kickedAt, kickKeyInfo{})
}

func (g *Governor) recordKickKeyed(agentName, repo, reason string, kickedAt time.Time, info kickKeyInfo) {
	report, hasReport := g.validateAgentReportIfPresent(agentName)

	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if kickedAt.IsZero() || kickedAt.After(now) {
		kickedAt = now
	}
	info.kickAt = kickedAt
	g.noteKeyedKickLocked(agentName, info)
	key := config.CadenceTargetKey(agentName, repo)
	g.state.LastKick[key] = kickedAt
	if g.boostSelectsLocked(agentName) {
		g.state.Boost.IssuesTaken++
	}
	if _, ok := g.agents[agentName]; ok && g.agentContinuousInCurrentModeLocked(agentName) {
		st := g.state.Continuous[agentName]
		if !st.NextKick.IsZero() && !kickedAt.Before(st.NextKick) {
			st.Kicks++
			st.TokenBaseline = g.budget.ByAgent[agentName]
			st.Blocked = ""
		}
		rec, ended := g.kickOutcomes[agentName]
		turnAlreadyEnded := ended && rec.At.After(kickedAt)
		if !turnAlreadyEnded {
			st.NextKick = time.Time{}
			st.BackoffUntil = time.Time{}
			st.Backoff = 0
			st.Failures = 0
			st.LastError = ""
		} else if g.logger != nil {
			g.logger.Info("kick recorded after its turn already ended; keeping the scheduled re-kick",
				"agent", agentName, "kicked_at", kickedAt.UTC().Format(time.RFC3339),
				"turn_ended", rec.At.UTC().Format(time.RFC3339),
				"next_kick", st.NextKick.UTC().Format(time.RFC3339))
		}
		g.state.Continuous[agentName] = st
	}
	g.appendKickHistory(KickRecord{Timestamp: kickedAt, Agent: agentName, Repo: repo, Reason: reason})
	if hasReport {
		g.agentReports[agentName] = report
	}
}

func (g *Governor) validateAgentReportIfPresent(agentName string) (AgentReportRecord, bool) {
	path := outputschema.AgentReportPath(agentName)
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return AgentReportRecord{}, false
	}

	record := AgentReportRecord{
		Timestamp: time.Now(),
		Agent:     agentName,
		Path:      path,
	}
	if err != nil {
		record.Error = err.Error()
		if g.logger != nil {
			g.logger.Warn("agent report could not be read", "agent", agentName, "path", path, "error", err)
		}
		return record, true
	}

	report, err := outputschema.Validate(raw)
	if err != nil {
		record.Error = err.Error()
		if g.logger != nil {
			g.logger.Warn("agent report validation failed",
				"agent", agentName,
				"path", path,
				"error", err,
				"corrective_prompt", outputschema.CorrectivePrompt(err),
				"max_retries", outputschema.MaxValidationRetries,
			)
		}
		return record, true
	}

	record.Valid = true
	record.Lane = report.Lane
	record.Kind = string(report.Kind)
	record.Summary = report.Summary
	if g.logger != nil {
		g.logger.Info("agent report validated",
			"agent", agentName,
			"path", path,
			"lane", report.Lane,
			"kind", report.Kind,
			"findings", len(report.Findings),
			"prs_opened", len(report.PRsOpened),
			"beads_filed", len(report.BeadsFiled),
			"artifacts", len(report.Artifacts),
		)
	}
	return record, true
}

func (g *Governor) SetPendingKicks(agents []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.state.PendingKicks = append([]string(nil), agents...)
}

func (g *Governor) GetState() State {
	g.mu.RLock()
	defer g.mu.RUnlock()
	// Return a copy
	cadences := make(map[string]AgentCadence, len(g.state.Cadences))
	for k, v := range g.state.Cadences {
		cadences[k] = v
	}
	repoModes := make(map[string]Mode, len(g.state.RepoModes))
	for k, v := range g.state.RepoModes {
		repoModes[k] = v
	}
	lastKick := make(map[string]time.Time, len(g.state.LastKick))
	for k, v := range g.state.LastKick {
		lastKick[k] = v
	}
	continuous := make(map[string]ContinuousState, len(g.state.Continuous))
	for k, v := range g.state.Continuous {
		continuous[k] = v
	}
	return State{
		Mode:                g.state.Mode,
		RepoModes:           repoModes,
		QueueIssues:         g.state.QueueIssues,
		QueuePRs:            g.state.QueuePRs,
		QueueHold:           g.state.QueueHold,
		Cadences:            cadences,
		LastKick:            lastKick,
		Continuous:          continuous,
		Boost:               g.activeBoostCopyLocked(),
		PendingKicks:        append([]string(nil), g.state.PendingKicks...),
		LastEval:            g.state.LastEval,
		SLAViolations:       g.state.SLAViolations,
		BudgetExhausted:     g.state.BudgetExhausted,
		BudgetExhaustedUnit: g.state.BudgetExhaustedUnit,
		SuppressedLanes:     cloneStrings(g.state.SuppressedLanes),
		LanePauseReasons:    cloneStringMap(g.state.LanePauseReasons),
		CoveredLanes:        cloneLaneCoverage(g.state.CoveredLanes),
	}
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func agentNamesFromKickKeys(keys []string) []string {
	seen := make(map[string]bool, len(keys))
	names := make([]string, 0, len(keys))
	for _, key := range keys {
		agentName, _ := config.SplitCadenceTargetKey(key)
		if agentName == "" || seen[agentName] {
			continue
		}
		seen[agentName] = true
		names = append(names, agentName)
	}
	return names
}

func modeToConfigKey(m Mode) string {
	switch m {
	case ModeSurge:
		return "surge"
	case ModeBusy:
		return "busy"
	case ModeQuiet:
		return "quiet"
	case ModeIdle:
		return "idle"
	default:
		return "idle"
	}
}

func (g *Governor) FormatStatus() string {
	s := g.GetState()
	return fmt.Sprintf("mode=%s issues=%d prs=%d hold=%d sla_violations=%d",
		s.Mode, s.QueueIssues, s.QueuePRs, s.QueueHold, s.SLAViolations)
}

func (g *Governor) appendModeHistory(change ModeChange) {
	if len(g.modeHistory) >= modeHistoryCapacity {
		g.modeHistory = g.modeHistory[1:]
	}
	g.modeHistory = append(g.modeHistory, change)
}

func (g *Governor) appendEvalHistory(snap EvalSnapshot) {
	if len(g.evalHistory) >= evalHistoryCapacity {
		g.evalHistory = g.evalHistory[1:]
	}
	g.evalHistory = append(g.evalHistory, snap)
}

func (g *Governor) appendKickHistory(record KickRecord) {
	if len(g.kickHistory) >= kickHistoryCapacity {
		g.kickHistory = g.kickHistory[1:]
	}
	g.kickHistory = append(g.kickHistory, record)
}

func (g *Governor) ModeHistory() []ModeChange {
	g.mu.RLock()
	defer g.mu.RUnlock()
	result := make([]ModeChange, len(g.modeHistory))
	copy(result, g.modeHistory)
	return result
}

func (g *Governor) EvalHistory() []EvalSnapshot {
	g.mu.RLock()
	defer g.mu.RUnlock()
	result := make([]EvalSnapshot, len(g.evalHistory))
	copy(result, g.evalHistory)
	return result
}

// AttachAgentStats attaches resolved stat values to the most recent eval snapshot.
func (g *Governor) AttachAgentStats(stats map[string]map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.evalHistory) == 0 {
		return
	}
	g.evalHistory[len(g.evalHistory)-1].AgentStats = stats
}

// AttachRepoSnapshots attaches per-repo issue/PR counts to the most recent eval snapshot.
func (g *Governor) AttachRepoSnapshots(repos map[string]RepoSnapshot) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.evalHistory) == 0 {
		return
	}
	g.evalHistory[len(g.evalHistory)-1].Repos = repos
}

// LatestRepoTotals sums the open issue and PR counts across repos in the most
// recent eval snapshot that carries per-repo counts.
func (g *Governor) LatestRepoTotals() (issues, prs int) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	for i := len(g.evalHistory) - 1; i >= 0; i-- {
		repos := g.evalHistory[i].Repos
		if len(repos) == 0 {
			continue
		}
		for _, r := range repos {
			issues += r.Issues
			prs += r.PRs
		}
		return issues, prs
	}
	return 0, 0
}

// SeedEvalHistory loads previously persisted eval snapshots so sparkline
// history survives container restarts.
func (g *Governor) SeedEvalHistory(snapshots []EvalSnapshot) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(snapshots) > evalHistoryCapacity {
		snapshots = snapshots[len(snapshots)-evalHistoryCapacity:]
	}
	g.evalHistory = make([]EvalSnapshot, len(snapshots), evalHistoryCapacity)
	copy(g.evalHistory, snapshots)
}

// SeedModeHistory loads previously persisted mode changes so the mode
// timeline survives container restarts.
func (g *Governor) SeedModeHistory(changes []ModeChange) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(changes) > modeHistoryCapacity {
		changes = changes[len(changes)-modeHistoryCapacity:]
	}
	g.modeHistory = make([]ModeChange, len(changes), modeHistoryCapacity)
	copy(g.modeHistory, changes)
}

func (g *Governor) SeedQueueState(issues, prs, hold, slaViolations int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.state.QueueIssues = issues
	g.state.QueuePRs = prs
	g.state.QueueHold = hold
	g.state.SLAViolations = slaViolations
}

// SeedLastKicks restores persisted last-kick timestamps from the state
// snapshot. Restored values gate the first eval after a pod boot exactly
// like live values gate any other eval — #2573: a pod boot must NOT bypass
// cadence (startup used to wipe these via a ClearLastKicks call so every
// eligible agent was kicked on the first eval; on hosted hives, where hub-
// managed auto-upgrades roll the Deployment into a NEW pod, that re-kicked
// 4h/6h-cadence agents at roll frequency and burned backend tokens far
// beyond any configured cadence).
//
// A timestamp in the future — node clock skew or a corrupt snapshot —
// is clamped to now, so a bad value can never hold an agent past one full
// cadence interval from the current wall clock.
func (g *Governor) SeedLastKicks(kicks map[string]time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	for k, v := range kicks {
		if v.After(now) {
			v = now
		}
		g.state.LastKick[k] = v
	}
}

func (g *Governor) SeedKickHistory(records []KickRecord) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(records) > kickHistoryCapacity {
		records = records[len(records)-kickHistoryCapacity:]
	}
	g.kickHistory = make([]KickRecord, len(records), kickHistoryCapacity)
	copy(g.kickHistory, records)
	g.seedKickOutcomesFromHistoryLocked()
}

func (g *Governor) SeedBudget(spend int64, byAgent map[string]int64, byModel map[string]int64, resetAt time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.budget.CurrentSpend = spend
	for k, v := range byAgent {
		g.budget.ByAgent[k] = v
	}
	for k, v := range byModel {
		g.budget.ByModel[k] = v
	}
	g.budget.ResetAt = resetAt
}

func (g *Governor) SetMode(m Mode) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.state.Mode = m
	g.updateCadences()
	g.syncContinuousModeStateLocked(g.now())
}

func (g *Governor) SeedLastEval(t time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.state.LastEval = t
}

func (g *Governor) KickHistory() []KickRecord {
	g.mu.RLock()
	defer g.mu.RUnlock()
	result := make([]KickRecord, len(g.kickHistory))
	copy(result, g.kickHistory)
	return result
}

func (g *Governor) AgentReportRecords() map[string]AgentReportRecord {
	g.mu.RLock()
	defer g.mu.RUnlock()
	result := make(map[string]AgentReportRecord, len(g.agentReports))
	for agent, record := range g.agentReports {
		result[agent] = record
	}
	return result
}

func (g *Governor) GetBudget() BudgetInfo {
	g.mu.RLock()
	defer g.mu.RUnlock()
	byAgent := make(map[string]int64, len(g.budget.ByAgent))
	for k, v := range g.budget.ByAgent {
		byAgent[k] = v
	}
	byModel := make(map[string]int64, len(g.budget.ByModel))
	for k, v := range g.budget.ByModel {
		byModel[k] = v
	}
	ignored := make([]string, len(g.budget.IgnoredAgents))
	copy(ignored, g.budget.IgnoredAgents)
	return BudgetInfo{
		WeeklyLimit:        g.budget.WeeklyLimit,
		CurrentSpend:       g.budget.CurrentSpend,
		CoinLimit:          g.budget.CoinLimit,
		CoinSpend:          g.budget.CoinSpend,
		CoinLabel:          g.budget.CoinLabel,
		USDLimit:           g.budget.USDLimit,
		USDSpend:           g.budget.USDSpend,
		ExhaustedUnit:      g.budgetExhaustedUnitLocked(),
		ByAgent:            byAgent,
		ByModel:            byModel,
		IgnoredAgents:      ignored,
		IgnoreAll:          g.budget.IgnoreAll,
		ResetAt:            g.budget.ResetAt,
		WindowBaseline:     g.budget.WindowBaseline,
		CoinWindowBaseline: g.budget.CoinWindowBaseline,
		USDWindowBaseline:  g.budget.USDWindowBaseline,
	}
}

// BudgetWindow returns the CURRENT budget window's bounds. GetBudget exposes
// ResetAt (the moment the window opened) but not its length, and the length is
// the configured governor.budget.period_days rather than a fixed 7 days — so a
// caller outside this package cannot derive the end without duplicating
// budgetWindowDuration's config fallback and getting it subtly wrong.
//
// ok is false when no window has opened yet (zero ResetAt), which callers must
// distinguish from a window that opened at some point in the past: the hub's
// quadrant scorer reads unbounded budget spend as uninterpretable, since zero
// equally means "the window just rolled" and "nothing was consumed".
func (g *Governor) BudgetWindow() (start, end time.Time, ok bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.budget.ResetAt.IsZero() {
		return time.Time{}, time.Time{}, false
	}
	return g.budget.ResetAt, g.budget.ResetAt.Add(g.budgetWindowDuration()), true
}

// BudgetLevel reports the current WarnActive/ExhaustedActive state from
// g.budget as it stands right now, with no dependency on a fresh
// UpdateBudgetFromTotals call. It never touches the one-shot
// budgetWarned/budgetExhaustedAlerted flags, so it is safe to call on every
// eval cycle (and once at boot, right after SeedBudget restores CurrentSpend)
// purely to re-derive whether the standing banner should be up: a restart
// mid-exhaustion has no fresh token summary yet, so UpdateBudgetFromTotals
// may not run for a cycle or more, but the persisted spend already says the
// budget is exhausted (#9612 follow-up).
func (g *Governor) BudgetLevel() BudgetTransitions {
	g.mu.RLock()
	defer g.mu.RUnlock()
	var trans BudgetTransitions
	if g.budget.WeeklyLimit > 0 {
		warnThreshold := g.budget.WeeklyLimit * int64(g.budgetWarnPct()) / percentDenominator
		trans.WarnActive = g.budget.CurrentSpend >= warnThreshold
		trans.ExhaustedActive = g.budget.CurrentSpend >= g.budget.WeeklyLimit
	}
	if g.budget.CoinLimit > 0 {
		warnThreshold := g.budget.CoinLimit * float64(g.budgetWarnPct()) / percentDenominator
		trans.WarnActive = trans.WarnActive || g.budget.CoinSpend >= warnThreshold
		trans.ExhaustedActive = trans.ExhaustedActive || g.budget.CoinSpend >= g.budget.CoinLimit
	}
	if g.budget.USDLimit > 0 {
		warnThreshold := g.budget.USDLimit * float64(g.budgetWarnPct()) / percentDenominator
		trans.WarnActive = trans.WarnActive || g.budget.USDSpend >= warnThreshold
		trans.ExhaustedActive = trans.ExhaustedActive || g.budget.USDSpend >= g.budget.USDLimit
	}
	return trans
}

// UpdateBudgetFromTotals refreshes budget spend from the token collector's
// lifetime totals. Session-file scans are cumulative, so window spend is
// derived by subtracting the baseline captured when the window opened.
// Rolls the window forward once BudgetWindowDuration has elapsed and
// reports threshold crossings so callers can alert exactly once per window.
func (g *Governor) UpdateBudgetFromTotals(totalTokens int64, byAgent map[string]int64, byModel map[string]int64) BudgetTransitions {
	return g.UpdateBudgetFromTotalsAndCoins(totalTokens, byAgent, byModel, 0)
}

func (g *Governor) UpdateBudgetFromTotalsAndCoins(totalTokens int64, byAgent map[string]int64, byModel map[string]int64, totalCoins float64) BudgetTransitions {
	return g.UpdateBudgetFromTotalsCoinsAndUSD(totalTokens, byAgent, byModel, totalCoins, 0)
}

func (g *Governor) UpdateBudgetFromTotalsCoinsAndUSD(totalTokens int64, byAgent map[string]int64, byModel map[string]int64, totalCoins, totalUSD float64) BudgetTransitions {
	g.mu.Lock()
	defer g.mu.Unlock()

	var trans BudgetTransitions
	now := time.Now()
	if g.budget.ResetAt.IsZero() {
		// First run or legacy snapshot without a window: open one now.
		g.budget.ResetAt = now
		g.budget.WindowBaseline = totalTokens
		g.budget.CoinWindowBaseline = totalCoins
		g.budget.USDWindowBaseline = totalUSD
	} else if now.Sub(g.budget.ResetAt) >= g.budgetWindowDuration() {
		g.budget.ResetAt = now
		g.budget.WindowBaseline = totalTokens
		g.budget.CoinWindowBaseline = totalCoins
		g.budget.USDWindowBaseline = totalUSD
		g.budget.ExhaustedUnit = ""
		g.budgetWarned = false
		g.budgetExhaustedAlerted = false
		trans.Rolled = true
		if g.logger != nil {
			g.logger.Info("budget window rolled",
				"reset_at", now,
				"baseline", totalTokens,
			)
		}
	}

	if totalTokens < g.budget.WindowBaseline {
		// Lifetime totals shrank (session files pruned); re-baseline so
		// spend never goes negative.
		g.budget.WindowBaseline = totalTokens
	}
	if totalCoins < g.budget.CoinWindowBaseline {
		g.budget.CoinWindowBaseline = totalCoins
	}
	if totalUSD < g.budget.USDWindowBaseline {
		g.budget.USDWindowBaseline = totalUSD
	}
	g.budget.CurrentSpend = totalTokens - g.budget.WindowBaseline
	g.budget.CoinSpend = totalCoins - g.budget.CoinWindowBaseline
	g.budget.USDSpend = totalUSD - g.budget.USDWindowBaseline

	// ByAgent/ByModel remain lifetime totals: window-relative breakdowns
	// would need per-key baselines and these maps are informational only.
	for k, v := range byAgent {
		g.budget.ByAgent[k] = v
	}
	g.updateContinuousTokenCountersLocked()
	for k, v := range byModel {
		g.budget.ByModel[k] = v
	}

	// WeeklyLimit == 0 disables budgeting entirely: no thresholds, no alerts.
	if g.budget.WeeklyLimit > 0 {
		warnThreshold := g.budget.WeeklyLimit * int64(g.budgetWarnPct()) / percentDenominator
		trans.WarnActive = g.budget.CurrentSpend >= warnThreshold
		trans.ExhaustedActive = g.budget.CurrentSpend >= g.budget.WeeklyLimit
	}
	if g.budget.CoinLimit > 0 {
		warnThreshold := g.budget.CoinLimit * float64(g.budgetWarnPct()) / percentDenominator
		trans.WarnActive = trans.WarnActive || g.budget.CoinSpend >= warnThreshold
		trans.ExhaustedActive = trans.ExhaustedActive || g.budget.CoinSpend >= g.budget.CoinLimit
	}
	if g.budget.USDLimit > 0 {
		warnThreshold := g.budget.USDLimit * float64(g.budgetWarnPct()) / percentDenominator
		trans.WarnActive = trans.WarnActive || g.budget.USDSpend >= warnThreshold
		trans.ExhaustedActive = trans.ExhaustedActive || g.budget.USDSpend >= g.budget.USDLimit
	}
	if trans.WarnActive && !g.budgetWarned {
		g.budgetWarned = true
		trans.WarnCrossed = true
	}
	if unit := g.budgetExhaustedUnitLocked(); unit != "" {
		g.budget.ExhaustedUnit = unit
	} else {
		g.budget.ExhaustedUnit = ""
	}
	if trans.ExhaustedActive && !g.budgetExhaustedAlerted {
		g.budgetExhaustedAlerted = true
		trans.ExhaustedCrossed = true
	}

	return trans
}

func (g *Governor) updateContinuousTokenCountersLocked() {
	for agentName, st := range g.state.Continuous {
		if st.Kicks == 0 {
			continue
		}
		current := g.budget.ByAgent[agentName]
		if current <= st.TokenBaseline {
			continue
		}
		st.TokensConsumed += current - st.TokenBaseline
		st.TokenBaseline = current
		g.state.Continuous[agentName] = st
	}
}

// SeedBudgetWindowBaseline restores the window baseline from a persisted
// snapshot so the current window's spend survives restarts.
func (g *Governor) SeedBudgetWindowBaseline(baseline int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.budget.WindowBaseline = baseline
}

func (g *Governor) SeedCoinBudget(spend, baseline float64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.budget.CoinSpend = spend
	g.budget.CoinWindowBaseline = baseline
}

func (g *Governor) SeedUSDBudget(spend, baseline float64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.budget.USDSpend = spend
	g.budget.USDWindowBaseline = baseline
}

func (g *Governor) SetBudgetLimit(limit int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.budget.WeeklyLimit = limit
}

func (g *Governor) SetCoinBudget(limit float64, label string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.budget.CoinLimit = limit
	g.budget.CoinLabel = label
}

func (g *Governor) SetUSDBudget(limit float64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.budget.USDLimit = limit
}

// ResetBudgetWindow opens a fresh budget window immediately, without waiting
// out the configured period. The baseline re-anchors at the current lifetime
// totals so window spend restarts at zero, the once-per-window warn/exhausted
// alert latches rearm, and the exhausted flag clears so suppressed kicks
// resume on the next eval. This is the operator's recovery path when an
// exhausted (or mis-sized) budget has closed the kick gate: raise the limit,
// reset the window, keep budgeting on — instead of the all-or-nothing
// "ignore budget" bypass.
func (g *Governor) ResetBudgetWindow() {
	g.mu.Lock()
	defer g.mu.Unlock()
	// CurrentSpend is (lifetime totals − WindowBaseline); folding it into the
	// baseline zeroes spend now AND keeps the next UpdateBudgetFromTotals
	// computing only tokens consumed after this reset.
	g.budget.WindowBaseline += g.budget.CurrentSpend
	g.budget.CurrentSpend = 0
	g.budget.CoinWindowBaseline += g.budget.CoinSpend
	g.budget.CoinSpend = 0
	g.budget.USDWindowBaseline += g.budget.USDSpend
	g.budget.USDSpend = 0
	g.budget.ExhaustedUnit = ""
	g.budget.ResetAt = g.now()
	g.budgetWarned = false
	g.budgetExhaustedAlerted = false
	g.state.BudgetExhausted = false
	g.state.BudgetExhaustedUnit = ""
}

// SetBudgetIgnoreAll toggles the global budget-suppression bypass.
func (g *Governor) SetBudgetIgnoreAll(ignore bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.budget.IgnoreAll = ignore
}

func (g *Governor) SetBudgetIgnored(agents []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.budget.IgnoredAgents = make([]string, len(agents))
	copy(g.budget.IgnoredAgents, agents)
}

func (g *Governor) SetBudgetResetAt(t time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.budget.ResetAt = t
}

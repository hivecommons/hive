package dashboard

import (
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
)

// The deterministic auto-balancer (hivecommons/hive#22459). The rules and the
// noise controls live in pkg/autobalance; this file wires them to dashboard
// state: it builds an autobalance.Input from the status payload and the
// governor config, surfaces at most one suggestion as the "flow-balance"
// system alert, and applies a suggestion only when a person clicks Apply.
//
// Last-suggestion memory is in-process only. A restart forgets the last
// fingerprint and interval, so the balancer may speak once on the next
// assembly; that is harmless (the suggestion is advisory and Apply is manual)
// and avoids a config write on every evaluation.

const flowBalanceAlertID = "flow-balance"

// flowBalanceState is the balancer's in-memory memory of what it last said.
type flowBalanceState struct {
	mu      sync.Mutex
	lastAt  time.Time
	lastFP  string
	current *autobalance.Suggestion
	// advice is the Flow panel's outstanding advice (AdviseFlow), remembered
	// with the id it was given so Apply can refuse a stale one. The alert's
	// suggestion above is the other, older adviser.
	advice *autobalance.FlowAdvice
	// autoDoneKey is the last plan (with the bounds it was judged against)
	// that Auto applied or clipped away, and autoBusy marks an apply in
	// flight; both keep Auto from applying one plan twice when board builds
	// overlap. The guards themselves (autoBegin/autoEnd) live with Auto, in
	// flow_auto.go.
	autoDoneKey string
	autoBusy    bool
}

func (st *flowBalanceState) gates() (time.Time, string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.lastAt, st.lastFP
}

func (st *flowBalanceState) remember(s *autobalance.Suggestion) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if s != nil {
		st.current = s
		st.lastAt = s.At
		st.lastFP = s.Fingerprint
	}
}

func (st *flowBalanceState) currentSuggestion() *autobalance.Suggestion {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.current
}

// settle drops an outstanding suggestion the state no longer warrants and
// remembers the quiet state's fingerprint, so a return to the old state is a
// change the balancer may speak about again. The interval clock is kept: it
// spaces suggestions, and clearing one is not a suggestion.
func (st *flowBalanceState) settle(fp string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.current = nil
	st.lastFP = fp
}

// clearCurrent drops the outstanding suggestion after it was applied.
func (st *flowBalanceState) clearCurrent(at time.Time, fp string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.current = nil
	st.lastAt = at
	st.lastFP = fp
}

// rememberAdvice and adviceByID, the advice half of this memory, are with the
// apply route that reads them (flow_apply.go).

func flowBalanceMessage(s *autobalance.Suggestion) string {
	if s == nil {
		return ""
	}
	// The balancer writes the short, user-facing sentence. It states the same
	// queue quantity the rules tested and names only lanes safe to pause.
	if s.Summary != "" {
		return s.Summary
	}
	var b strings.Builder
	b.WriteString("Flow balance suggests cadence changes")
	if len(s.Reasons) > 0 {
		b.WriteString(" (" + strings.Join(s.Reasons, "; ") + ")")
	}
	b.WriteString(": ")
	parts := make([]string, 0, len(s.Changes))
	for _, c := range s.Changes {
		if c.To == "pause" {
			parts = append(parts, "pause "+c.Agent+" in "+c.Mode)
		} else {
			parts = append(parts, "set "+c.Agent+" to "+c.To+" in "+c.Mode)
		}
	}
	b.WriteString(strings.Join(parts, ", "))
	b.WriteString(".")
	return b.String()
}

// reconcileFlowBalance evaluates the balancer for this snapshot and reasserts
// or clears the flow-balance alert. It is pure over already-collected state and
// never writes config.
func (s *Server) reconcileFlowBalance(status *StatusPayload) {
	if s.deps == nil || s.deps.Config == nil {
		s.ClearSystemAlert(flowBalanceAlertID)
		return
	}
	gov := s.deps.Config.Governor
	if !gov.FlowBalanceEnabled() || gov.FlowBalance.Targets.Any() {
		// An owner who set a target takes the Flow panel's advice. Two
		// advisers with different rules would contradict each other.
		s.flowBalance.settle("")
		s.ClearSystemAlert(flowBalanceAlertID)
		return
	}

	in := s.flowBalanceInput(status)
	in.LastSuggestedAt, in.LastFingerprint = s.flowBalance.gates()
	res := autobalance.EvaluateResult(in)
	switch res.Outcome {
	case autobalance.OutcomeSuggested:
		s.flowBalance.remember(res.Suggestion)
	case autobalance.OutcomeNothing:
		// The noise controls passed and the state warrants nothing, so an
		// outstanding suggestion is stale: without this the alert kept
		// stating old counts until a new suggestion replaced it
		// (hivecommons/hive#23478). The fingerprint and interval silences
		// still keep the current suggestion.
		s.flowBalance.settle(res.Fingerprint)
	}

	if cur := s.flowBalance.currentSuggestion(); cur != nil {
		s.AddSystemAlert(flowBalanceAlertID, "warning", flowBalanceMessage(cur))
		// A suggestion with no cadence changes (for example "drain lanes are
		// the bottleneck") is advisory prose only: no Apply button and no id. Clear
		// any id left by an earlier change suggestion.
		if len(cur.Changes) > 0 {
			s.SetSystemAlertFlowBalanceID(flowBalanceAlertID, cur.ID)
		} else {
			s.SetSystemAlertFlowBalanceID(flowBalanceAlertID, "")
		}
		return
	}
	s.ClearSystemAlert(flowBalanceAlertID)
}

// flowBalanceInput builds the balancer's view of the hive from the status
// payload and governor config.
func (s *Server) flowBalanceInput(status *StatusPayload) autobalance.Input {
	gov := s.deps.Config.Governor

	// The governor's thresholds apply to the ACTIONABLE queue
	// (Governor.Issues + Governor.PRs), so that is the depth flow balance
	// tests and the number every alert states. OpenItems.Total is broader
	// (held, blocked and outside items included) and would not compare like
	// with like.
	depth := status.Governor.Issues + status.Governor.PRs
	if depth == 0 {
		depth = status.OpenItems.Buckets.Actionable.Issues + status.OpenItems.Buckets.Actionable.PRs
	}
	if depth == 0 {
		depth = status.OpenItems.Total
	}
	// The decision count uses the same units on both sides: your-turn items
	// (issues + PRs) over all open items (issues + PRs). Pairing an
	// issues-and-PRs numerator with an issues-only denominator is what
	// produced impossible shares above 100 percent.
	openItems := status.OpenItems.Issues + status.OpenItems.PRs
	if openItems == 0 {
		openItems = status.OpenItems.Total
	}
	// The assembled status payload does not carry YourTurn: it is set only on
	// the per-response copy in statusWithOverviewBands. Compute it the same
	// way here, on a copy of the rows because computeCriticalPath writes
	// CriticalPath and YourTurn onto the rows it is given. Without this the
	// decision bottleneck could never fire (hivecommons/hive#23478).
	yt := status.YourTurn
	if yt == nil && len(status.Repos) > 0 {
		yt = computeCriticalPath(append([]FrontendRepo(nil), status.Repos...))
	}
	needsHuman := 0
	if yt != nil {
		needsHuman = yt.Issues + yt.PRs
	}
	// Drain work is counted in the same bucket family as BlockedPRs. The
	// governor's PR count is every open, non-held PR, including the ones
	// waiting on a person, so it overstated drain work and named the drain
	// lanes as the bottleneck while PRs waited on a decision. It is only a
	// fallback for a snapshot without bucket counts.
	actionablePRs := status.OpenItems.Buckets.Actionable.PRs
	if actionablePRs == 0 {
		actionablePRs = status.Governor.PRs
	}

	cadences := governorCadenceMap(gov)
	return autobalance.Input{
		Depth:          depth,
		OpenItems:      openItems,
		NeedsHuman:     needsHuman,
		ActionablePRs:  actionablePRs,
		BlockedPRs:     status.OpenItems.Buckets.Blocked.PRs,
		SurgeThreshold: effectiveModeThreshold(s.deps.Config, "surge", status.Governor.Thresholds.Surge),
		BusyThreshold:  effectiveModeThreshold(s.deps.Config, "busy", status.Governor.Thresholds.Busy),
		QuietThreshold: effectiveModeThreshold(s.deps.Config, "quiet", status.Governor.Thresholds.Quiet),
		SurgeMode:      "surge",
		BusyMode:       "busy",
		Cadences:       cadences,
		Effects:        queueEffectsFor(s.deps.Config, cadences),
		Now:            time.Now().UTC(),
		Interval:       gov.FlowBalanceInterval(),
	}
}

// effectiveModeThreshold returns the threshold the governor ladders on for a
// mode: the repo-count-scaled effective value, computed the same way
// /api/governor reports it (hivecommons/hive#22673). The status payload value
// is only a fallback for a mode the config cannot resolve.
func effectiveModeThreshold(cfg *config.Config, mode string, fallback int) int {
	repoCount := cfg.Project.RepoCount()
	if cfg.Governor.CadenceScopeMode() == config.CadenceScopePerRepo {
		repoCount = 1
	}
	if n := cfg.Governor.EffectiveThreshold(mode, repoCount); n > 0 {
		return n
	}
	return fallback
}

// queueEffectsFor resolves the queue effect of every agent in cads the way
// /api/status reports it, so a configured queue_effect (hivecommons/hive#22460)
// moves an agent between the balancer's classes.
func queueEffectsFor(cfg *config.Config, cads map[string]map[string]string) map[string]autobalance.Effect {
	out := make(map[string]autobalance.Effect, len(cads))
	for agent := range cads {
		out[agent] = agentQueueEffect(cfg, agent)
	}
	return out
}

// governorCadenceMap flattens the governor's per-mode cadences into the
// agent -> mode -> cadence shape the balancer reads.
func governorCadenceMap(gov config.GovernorConfig) map[string]map[string]string {
	out := map[string]map[string]string{}
	for modeName, mode := range gov.Modes {
		for agent, cad := range mode.Cadences {
			if out[agent] == nil {
				out[agent] = map[string]string{}
			}
			out[agent][modeName] = string(cad)
		}
	}
	return out
}

// handleFlowBalanceGet returns the outstanding suggestion, or {"none":true}.
func (s *Server) handleFlowBalanceGet(w http.ResponseWriter, r *http.Request) {
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	cur := s.flowBalance.currentSuggestion()
	if cur == nil {
		jsonResponse(w, map[string]bool{"none": true})
		return
	}
	jsonResponse(w, cur)
}

// The Flow panel (hivecommons/hive#28692): what the hive produces, works on
// and merges, against the targets the owner set. The rules are
// autobalance.AdviseFlow; this only reads the board for them.

// flowRecentWindow is the panel's "just now" merge count.
const flowRecentWindow = 20 * time.Minute

// flowChangesOnAnswer is how much of the change log rides the board's answer:
// a week is far past the cool-down an undo lives inside, and the answer is
// built several times a minute.
const flowChangesOnAnswer = 7 * 24 * time.Hour

// StageTrackerFlowControl is flow.control on /api/stage-tracker. The open
// issues and pull requests, and the lines for issues opened and for merges,
// are elsewhere on the payload and not repeated.
type StageTrackerFlowControl struct {
	// Enabled is false when the owner switched the advice off; Advice is then
	// absent.
	Enabled bool `json:"enabled"`
	// Mode is the switch as the owner set it: "off", "advise" or "auto"
	// (hivecommons/hive#28692, plan step 3). AutoHeld says why Auto reads as
	// Advise now, in one sentence; empty when Auto may act or is not set.
	Mode     string `json:"mode"`
	AutoHeld string `json:"auto_held,omitempty"`
	// AutoBounds are Auto's bounds in force, with the defaults filled in:
	// what Auto may change. The owner-set ones ride the settings answer.
	AutoBounds config.FlowAutoBoundsConfig `json:"auto_bounds"`
	// Say is the one sentence at the top of the panel, given either way.
	Say autobalance.FlowSentence `json:"say"`
	// Targets are the ones the owner set, InForce those with the defaults for
	// the rest.
	Targets config.FlowTargetsConfig `json:"targets"`
	InForce config.FlowTargetsConfig `json:"targets_in_force"`

	ByProducers int `json:"by_producers"` // issues opened in the last hour
	ByPeople    int `json:"by_people"`
	ByUnknown   int `json:"by_unknown"`

	Stages autobalance.FlowStages `json:"stages"`
	// NotMoving is the work that is finished or nearly finished and does not
	// move, by reason, counted from the same rows as Stages
	// (hivecommons/hive#28745). A reason with 0 is not shown.
	NotMoving autobalance.FlowNotMoving `json:"not_moving"`
	// InWork is the Working number: the health line's Moving count, which the
	// Throughput chip shows too. Its line is flow.moving_series. With no
	// health line (the one rule off) it is 0 as a placeholder, the card shows
	// no number, and the sentence and advice hold rather than read it.
	InWork int `json:"in_work"`
	// OpenSeries is the open items sampled over the last day, oldest first.
	// What is open is another fact: it holds what is on hold or blocked too.
	OpenSeries []float64 `json:"open_series,omitempty"`
	// Queue is whether the open work grows or shrinks (flow_queue.go).
	Queue FlowQueue `json:"queue"`

	MergedRecent  int `json:"merged_recent"`
	RecentMinutes int `json:"recent_minutes"`
	MergedHour    int `json:"merged_hour"`
	// MergedAverage is merges per hour since AverageSince, the start the owner
	// picked, or over the last 24 hours when that is absent. The default start
	// is not sent: it moves with the clock, and a payload that differs on
	// every build is never answered 304.
	MergedAverage float64    `json:"merged_average"`
	AverageSince  *time.Time `json:"average_since,omitempty"`

	// Budget is the forge request budget: what is left and when it resets, for
	// Details. Absent when the forge reports none, and then nothing about it
	// shows (hivecommons/hive#28747).
	Budget *autobalance.FlowBudget `json:"forge_budget,omitempty"`

	// BaseRed is what the panel knows about the primary repository's red
	// base branch beyond the sentence (hivecommons/hive#28743): which
	// checks fail on it, since when, the likely cause and the fix under
	// way. Absent when the base is green, and every part of it that the
	// hive does not know is left out.
	BaseRed *autobalance.FlowBaseRed `json:"base_red,omitempty"`

	Advice *autobalance.FlowAdvice `json:"advice,omitempty"`
	// Changes is what the panel's Apply moved, newest first, with who asked
	// for it and whether it was undone: the panel's change log, kept for undo
	// (plan step 2). Empty while nothing was applied.
	Changes []autobalance.FlowChangeEntry `json:"changes,omitempty"`
	// Hours are the hourly summaries of the last day, newest first, each
	// ending with the setting changes saved inside its hour
	// (hivecommons/hive#28750).
	Hours []autobalance.FlowHour `json:"hours,omitempty"`

	// Upgrade is the running build against its target, and whether the panel's
	// one Request upgrade button may show (hivecommons/hive#28744).
	Upgrade *StageTrackerFlowUpgrade `json:"upgrade,omitempty"`

	// YourTurn are the rows that ask a person, longest waiting first.
	YourTurn []autobalance.TurnRow `json:"your_turn"`
}

// flowControl reads the board and asks the rules.
func (s *Server) flowControl(resp *StageTrackerResponse, status *StatusPayload, samples []flowMovingSample, now time.Time) *StageTrackerFlowControl {
	cfg := s.deps.Config
	gov := cfg.Governor
	targets := gov.FlowTargets()
	since := gov.FlowAverageStart(now)
	merged := func(from time.Time) int { return len(s.mergedLedger().Since(from, now)) }
	out := &StageTrackerFlowControl{
		Enabled: gov.FlowBalanceEnabled(), Targets: gov.FlowBalance.Targets, InForce: targets,
		Stages:       flowStages(resp),
		NotMoving:    flowNotMoving(resp, now),
		Queue:        flowQueue(samples, flowBoardOpen(resp), now),
		YourTurn:     flowYourTurn(cfg, s.clankerLaneClaims(), resp),
		MergedRecent: merged(now.Add(-flowRecentWindow)), RecentMinutes: int(flowRecentWindow / time.Minute), MergedHour: merged(now.Add(-time.Hour)),
	}
	// The switch as the owner set it, and why Auto may not act if it may not.
	// Auto is on only with every watched repository at level 5 or 6; the
	// switch itself keeps showing the owner's choice either way.
	if out.Enabled {
		out.Mode = gov.FlowMode()
	} else {
		out.Mode = "off"
	}
	out.AutoBounds = gov.FlowAutoBounds()
	autoOn := flowAutoOn(cfg, status)
	if out.Mode == config.FlowModeAuto && !autoOn {
		out.AutoHeld = flowAutoHeld(cfg, status)
	}
	if resp.Health != nil {
		out.InWork = resp.Health.Moving
	}
	if at := gov.FlowBalance.AverageSince; at != nil && since.Equal(*at) {
		out.AverageSince = &since
	}
	// Less than an hour counts as an hour, so the first merge after a new
	// start does not read as a rate of dozens.
	out.MergedAverage = math.Round(float64(merged(since))/math.Max(now.Sub(since).Hours(), 1)*10) / 10
	out.ByProducers, out.ByPeople, out.ByUnknown = s.flowHistory().OpenedBy(now.Add(-time.Hour), now)
	cadences, singleMode := flowCadences(cfg, status.Governor.Mode, now)
	upgrade := s.flowUpgradeSnapshot(now)
	out.Budget = flowForgeBudget(s.deps)
	baseRed := readFlowBaseRedBoard(s.deps, cfg, status)
	if baseRed != nil {
		out.BaseRed = baseRed.detail
	}
	// Auto's wait after a change (bounds.wait_after_change_s) rules the same
	// cool-down every holder reads, the audit lookback that dates the last
	// change included: a wait above the hour must still see a change older
	// than the hour, or it would hold nothing and Auto would move the next
	// rung early. In Advise the default hour stands, so nothing changes for
	// an owner who never switches Auto on.
	cooldown := autobalance.FlowCooldown
	if autoOn {
		cooldown = time.Duration(gov.FlowAutoBounds().WaitAfterChangeS) * time.Second
	}
	r := autobalance.FlowReadings{
		Now: now, StartedAt: s.startedAt, Restoring: !resp.freshness.restoredAt.IsZero(), Stale: resp.OpenCountsStaleReason != "",
		Drain: gov.ProducerDrainActive(now), BaseRed: baseRed != nil, BaseRedDetail: out.BaseRed, Budget: out.Budget,
		// With the one rule off there is no health line, so InWork is not
		// counted: the readings hold instead of reading 0 as a measurement.
		NoHealth:       resp.Health == nil,
		MergedLastHour: out.MergedHour, InWork: out.InWork, ByProducers: out.ByProducers, ByPeople: out.ByPeople,
		Stages: out.Stages, NotMoving: out.NotMoving, LastChange: s.flowLastCadenceChange(now, cooldown), Cadences: cadences, NoSingleMode: !singleMode,
		Upgrading: upgrade != nil && upgrade.State == flowUpgradeStateUpgrading, Cooldown: cooldown,
	}
	r.Times, r.RunnerWait = flowLimitTimes(s, resp, now)
	r.CISplit = flowCISplit(s, now)
	if open := flowBoardOpen(resp); open != nil {
		r.Open = *open
	}
	for i, sample := range samples {
		if sample.Open != nil {
			out.OpenSeries = append(out.OpenSeries, float64(*sample.Open))
		}
		// The newest sample at least an hour old is the one to compare with.
		if !sample.At.After(now.Add(-time.Hour)) {
			r.InWorkHourAgo, r.PersonHourAgo = &samples[i].Moving, sample.Person
			r.OpenHourAgo = sample.Open
		}
	}
	want := autobalance.FlowTargets{
		MergesMin: targets.MergesPerHourMin, MergesMax: targets.MergesPerHourMax,
		InWorkMax: targets.InWorkMax, PersonMax: targets.WaitingForPersonMax,
	}
	out.Say = autobalance.SayFlow(r, want, out.Enabled)
	if out.Enabled {
		advice := autobalance.AdviseFlow(r, want)
		if len(advice.Changes) > 0 {
			// The id is what the advice would change, so the same plan keeps
			// one id across board builds and Apply can refuse a stale one.
			advice.ID = autobalance.FlowAdviceID(advice.Changes)
			s.flowBalance.rememberAdvice(&advice)
		} else {
			s.flowBalance.rememberAdvice(nil)
		}
		out.Advice = &advice
		// Auto applies what the owner's click did, once per plan: the guards
		// in flowAutoConsider keep a second board build from applying it
		// again, and the cool-down its change starts holds the advice.
		if autoOn {
			s.flowAutoConsider(out.Advice, now)
			// Reviewer capacity, with its own bound on
			// (governor.flow_balance.bounds.reviewers): one reviewer at a
			// time, on its own cool-down (flow_auto_reviewers.go).
			if gov.FlowAutoBounds().Reviewers {
				s.flowAutoReviewers(r, want, now)
			}
		}
	}
	// The change log rides the same answer: the panel's Details shows it, and
	// a nil log (a server whose flow state a test fixed up) answers nothing.
	out.Changes = s.flow.changes.Since(now.Add(-flowChangesOnAnswer))
	if upgrade != nil {
		// The button is the panel's one suggestion, so it waits for a sentence
		// that names no other problem. flowUpgradeSnapshot hands every board
		// build of one minute the same card, and the review autodecide and the
		// stall fallback build boards beside the request handlers, so the
		// verdict is written to a copy: two builds may classify the same
		// snapshot at once (the -race dashboard shards failed on the shared
		// write).
		card := *upgrade
		card.Request = card.requestUpgrade(out.Say.About, now)
		out.Upgrade = &card
	}
	out.Hours = flowRecordHour(s.flowHistory(), s.deps, r, want, out, flowBudgetUsedUp(status),
		func(from, to time.Time) int {
			n := 0
			for _, e := range s.mergedLedger().Since(from, to) {
				if e.MergedAt.Before(to) {
					n++
				}
			}
			return n
		})
	return out
}

// flowStages counts the board's rows by stage: the rows the health line
// counts, each once. A row that is somebody's turn or is stuck is counted there
// whatever its column, and a held row nowhere. Person is the "Your turn" count
// itself.
func flowStages(resp *StageTrackerResponse) autobalance.FlowStages {
	out := autobalance.FlowStages{Person: stageTrackerYourTurnCount(resp)}
	yourTurn := stageTrackerYourTurnRows(resp.Items)
	for _, i := range stageTrackerRowIndices(resp.Items) {
		row := resp.Items[i].Simple
		if row == nil {
			continue
		}
		state := askpolicy.StateMoving
		if row.Outcome != nil {
			state = askpolicy.State(row.Outcome.State)
		}
		switch {
		case yourTurn[i]: // counted above, from the "Your turn" list itself
		case row.Checking:
			out.Checking++
		case state == askpolicy.StateStuck:
			out.Stuck++
		case askpolicy.Row{Outcome: askpolicy.Outcome{State: state}}.Group() == askpolicy.GroupWaitingOutside:
			out.Outside++
		case state == askpolicy.StateHeld || state == askpolicy.StateDone:
		case row.Stage == simpleStageActionable:
			out.Ready++
		case row.Stage == simpleStageClaimed || row.Stage == simpleStagePR:
			out.Working++
		case row.Stage == simpleStageCI:
			out.CI++
		case row.Stage == simpleStageReview:
			out.Review++
		case row.Stage == simpleStageMerge:
			out.Merging++
		}
	}
	return out
}

// flowReadySince is how long a change the hive's own verdict calls ready has
// been open: since it entered the stage it stands in, or since it was opened
// when that is not known. 0 when neither is readable.
func flowReadySince(it StageTrackerItem, now time.Time) time.Duration {
	at := it.StageSince
	if at == nil {
		at = it.CreatedAt
	}
	if at == nil || at.After(now) {
		return 0
	}
	return now.Sub(*at)
}

// flowCadenceActions are the audit actions that move a producer's cadence.
// An undo moves them too, so it starts the cool-down like any other change,
// and so does Auto's own apply (plan step 3).
var flowCadenceActions = []string{"config_agent_cadences", "flow_balance_apply", "flow_balance_undo", "flow_auto_apply", "producer_hold", "producer_release"}

// flowCadenceReadEvery spaces the reads of the audit files: the board is built
// several times a minute.
const flowCadenceReadEvery = time.Minute

// flowLastCadenceChange is when a cadence last changed within the cool-down
// in force, by hand or by a suggestion; zero when none did. The cool-down is
// the one the caller passes — Auto's wait, which can outlast the default
// hour, must look back that far or a change older than the hour would read
// as none and the wait would hold nothing; 0 reads as the default hour. The
// audit files are the record: the log in memory keeps its last few hundred
// entries only, less than an hour's on a busy hive. It is read too, for a
// change made since the files were.
func (s *Server) flowLastCadenceChange(now time.Time, cooldown time.Duration) time.Time {
	if s.audit == nil {
		return time.Time{}
	}
	if cooldown <= 0 {
		cooldown = autobalance.FlowCooldown
	}
	since := now.Add(-cooldown)
	latest := func(last time.Time, read func(action string) []AuditEntry) time.Time {
		for _, action := range flowCadenceActions {
			for _, e := range read(action) {
				if at, err := time.Parse(time.RFC3339, e.Timestamp); err == nil && at.After(last) {
					last = at
				}
			}
		}
		return last
	}
	f := &s.flow
	f.cadenceMu.Lock()
	defer f.cadenceMu.Unlock()
	if age := now.Sub(f.cadenceReadAt); age < 0 || age >= flowCadenceReadEvery {
		f.cadenceReadAt = now
		f.cadenceChanged = latest(f.cadenceChanged, func(action string) []AuditEntry { return s.audit.ActionsWithPrefixSince(since, action, "") })
	}
	f.cadenceChanged = latest(f.cadenceChanged, func(action string) []AuditEntry { return s.audit.RecentWithPrefixSince(since, action) })
	if f.cadenceChanged.Before(since) {
		return time.Time{}
	}
	return f.cadenceChanged
}

// flowCadences lists the producers with the cadence each has in the governor
// mode in force, and whether one mode is in force at all. None when modes are
// resolved per repository: there is then no one mode to move.
func flowCadences(cfg *config.Config, mode string, now time.Time) ([]autobalance.FlowCadence, bool) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if _, ok := cfg.Governor.Modes[mode]; !ok || cfg.Governor.CadenceScopeMode() == config.CadenceScopePerRepo {
		return nil, false
	}
	var out []autobalance.FlowCadence
	for agent := range governorCadenceMap(cfg.Governor) {
		if ac, ok := cfg.Agents[agent]; ok && (!ac.Enabled || ac.OnDemand) || !drainHoldsAgent(cfg, agent) {
			continue
		}
		c, ok := config.ResolveModeCadence(cfg.Governor.Modes, mode, agent, cfg.BaseAgentName(agent))
		if !ok {
			continue
		}
		p := autobalance.FlowCadence{Agent: agent, Mode: mode, Cadence: c.String()}
		if c.Mode() == config.CadenceModeInterval {
			p.Every, _ = c.Period(now)
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Agent < out[j].Agent })
	return out, true
}

// handleFlowBalanceSettingsPut stores what the Flow panel's controls set:
// governor.flow_balance.enabled, governor.flow_balance.mode (the switch's
// off/advise/auto, hivecommons/hive#28692 plan step 3), the Auto bounds
// governor.flow_balance.bounds.producers[],
// governor.flow_balance.bounds.cadence_min_s,
// governor.flow_balance.bounds.cadence_max_s and
// governor.flow_balance.bounds.wait_after_change_s and
// governor.flow_balance.bounds.reviewers (what Auto may change; the last
// lets it move review.reviewers.autoscale.flow_added, flow_auto_reviewers.go),
// governor.flow_balance.average_since and
// governor.flow_balance.targets.merges_per_hour_min,
// governor.flow_balance.targets.merges_per_hour_max,
// governor.flow_balance.targets.in_work_max and
// governor.flow_balance.targets.waiting_for_person_max. A key that is absent
// is left alone; targets and bounds are replaced as a block; an empty
// average_since goes back to the default window. The mode carries the
// switch's whole position: off also clears enabled, and advise and auto also
// set it, because the radio sends the mode alone.
func (s *Server) handleFlowBalanceSettingsPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		Enabled      *bool                        `json:"enabled"`
		Mode         *string                      `json:"mode"`
		Bounds       *config.FlowAutoBoundsConfig `json:"bounds"`
		Targets      *config.FlowTargetsConfig    `json:"targets"`
		AverageSince *string                      `json:"average_since"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()
	fb := &s.deps.Config.Governor.FlowBalance
	next, detail := *fb, []string{"section", "flow_balance"}
	if body.Enabled != nil {
		next.Enabled = body.Enabled
		detail = append(detail, "enabled", fmt.Sprintf("%t", *body.Enabled))
	}
	if body.Mode != nil {
		// The switch's three positions: "off" is enabled=false, "advise" the
		// default and "auto" the hive applying the advice itself
		// (hivecommons/hive#28692, plan step 3). The radio sends the mode
		// alone, so every position sets Enabled itself: picking advise or auto
		// with the panel off switches it on, as picking off switches it off —
		// an owner whose pick left the panel off would see the radio hold it
		// while nothing runs.
		switch mode := strings.TrimSpace(*body.Mode); mode {
		case "off":
			off := false
			next.Enabled = &off
		case config.FlowModeAdvise:
			on := true
			next.Enabled = &on
			next.Mode = ""
		case config.FlowModeAuto:
			on := true
			next.Enabled = &on
			next.Mode = config.FlowModeAuto
		default:
			jsonError(w, "mode must be one of off, advise or auto", http.StatusBadRequest)
			return
		}
		detail = append(detail, "mode", strings.TrimSpace(*body.Mode))
	}
	if body.Bounds != nil {
		if err := body.Bounds.Validate(); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		detail = append(detail, "bounds", auditChange(flowAutoBoundsText(fb.Bounds), flowAutoBoundsText(*body.Bounds)))
		next.Bounds = *body.Bounds
	}
	if body.Targets != nil {
		if err := body.Targets.Validate(); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		detail = append(detail, "targets", auditChange(flowTargetsText(fb.Targets), flowTargetsText(*body.Targets)))
		next.Targets = *body.Targets
	}
	if body.AverageSince != nil {
		next.AverageSince = nil
		if raw := strings.TrimSpace(*body.AverageSince); raw != "" {
			at, err := time.Parse(time.RFC3339, raw)
			if err != nil || at.After(time.Now()) || time.Since(at) > config.FlowAverageMaxAge {
				jsonError(w, "average_since must be a time in the last 90 days, such as 2026-12-30T14:00:00Z", http.StatusBadRequest)
				return
			}
			at = at.UTC()
			next.AverageSince = &at
		}
		detail = append(detail, "average_since", strings.TrimSpace(*body.AverageSince))
	}
	prev := *fb
	*fb = next
	if status, err := s.saveConfigStrict(); err != nil {
		*fb = prev
		s.logger.Error("failed to persist config after flow targets update", "error", err)
		jsonError(w, "flow settings not saved: "+err.Error(), status)
		return
	}
	for _, c := range flowTargetChanges(prev.Targets, next.Targets) {
		s.flowHistory().NoteChange(c, time.Now().UTC())
	}
	s.auditFromRequest(r, "config_flow_balance", auditDetail(detail...), "")
	s.refreshAndPersist()
	jsonResponse(w, map[string]any{"ok": true, "enabled": s.deps.Config.Governor.FlowBalanceEnabled(), "mode": s.deps.Config.Governor.FlowMode(), "targets": fb.Targets, "average_since": fb.AverageSince, "bounds": fb.Bounds})
}

// flowTargetsText is the targets in one audit value, 0 for one not set.
func flowTargetsText(t config.FlowTargetsConfig) string {
	return fmt.Sprintf("merges %d to %d per hour; in work %d; waiting for a person %d", t.MergesPerHourMin, t.MergesPerHourMax, t.InWorkMax, t.WaitingForPersonMax)
}

// flowTargetChanges lists what one targets save changed, in a fixed order, as
// the hourly record of what changed keeps it (hivecommons/hive#28750).
func flowTargetChanges(prev, next config.FlowTargetsConfig) []autobalance.FlowChange {
	rows := []struct {
		what     string
		from, to int
	}{
		{"minimum merges per hour", prev.MergesPerHourMin, next.MergesPerHourMin},
		{"maximum merges per hour", prev.MergesPerHourMax, next.MergesPerHourMax},
		{"maximum in work", prev.InWorkMax, next.InWorkMax},
		{"maximum waiting for a person", prev.WaitingForPersonMax, next.WaitingForPersonMax},
	}
	var out []autobalance.FlowChange
	for _, r := range rows {
		if r.from == r.to {
			continue
		}
		out = append(out, autobalance.FlowChange{What: r.what, From: flowTargetValue(r.from), To: flowTargetValue(r.to), By: autobalance.FlowChangeByOwner})
	}
	return out
}

// flowTargetValue is one target's value as the change log says it, "none" for
// one not set.
func flowTargetValue(n int) string {
	if n == 0 {
		return "none"
	}
	return strconv.Itoa(n)
}

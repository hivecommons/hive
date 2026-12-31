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
	ghpkg "github.com/hivecommons/hive/pkg/github"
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

// handleFlowBalanceApply applies one suggestion. A stale id is refused with 409
// and the current suggestion so the caller can re-render instead of applying an
// out-of-date plan.
func (s *Server) handleFlowBalanceApply(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	id := strings.TrimSpace(body.ID)
	if id == "" {
		jsonError(w, "id is required", http.StatusBadRequest)
		return
	}

	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	cur := s.flowBalance.currentSuggestion()
	if cur == nil {
		jsonStatusResponse(w, http.StatusConflict, map[string]any{"ok": false, "error": "no current suggestion", "none": true})
		return
	}
	if cur.ID != id {
		jsonStatusResponse(w, http.StatusConflict, map[string]any{
			"ok":         false,
			"error":      "suggestion is stale",
			"suggestion": cur,
		})
		return
	}
	if len(cur.Changes) == 0 {
		jsonStatusResponse(w, http.StatusConflict, map[string]any{
			"ok":         false,
			"error":      "suggestion has no cadence changes",
			"suggestion": cur,
		})
		return
	}

	gov := &s.deps.Config.Governor
	prevCadences := deepCopyCadences(gov)
	applied := 0
	for _, c := range cur.Changes {
		mode, ok := gov.Modes[c.Mode]
		if !ok {
			continue
		}
		if mode.Cadences == nil {
			mode.Cadences = map[string]config.Cadence{}
		}
		mode.Cadences[c.Agent] = config.Cadence(c.To)
		gov.ClaimCadenceOwnership(c.Mode, c.Agent)
		gov.Modes[c.Mode] = mode
		applied++
	}

	if _, err := s.saveConfigStrict(); err != nil {
		restoreCadences(gov, prevCadences)
		s.logger.Error("failed to persist config after flow-balance apply", "error", err)
		jsonError(w, "flow-balance changes not applied: "+err.Error(), http.StatusInternalServerError)
		return
	}

	s.flowBalance.clearCurrent(time.Now().UTC(), cur.Fingerprint)
	s.ClearSystemAlert(flowBalanceAlertID)
	s.auditFromRequest(r, "flow_balance_apply", auditDetail(
		"suggestion", cur.ID,
		"changes", fmt.Sprintf("%d", applied),
		"actors", suggestionActors(cur),
	), "")
	s.refreshAndPersist()
	jsonResponse(w, map[string]any{"ok": true, "applied": applied})
}

// suggestionActors names the agents a suggestion touches, for the audit line.
func suggestionActors(s *autobalance.Suggestion) string {
	names := make([]string, 0, len(s.Changes))
	for _, c := range s.Changes {
		names = append(names, c.Agent)
	}
	return strings.Join(names, ",")
}

// The Flow panel (hivecommons/hive#28692): what the hive produces, works on
// and merges, against the targets the owner set. The rules are
// autobalance.AdviseFlow; this only reads the board for them.

// flowRecentWindow is the panel's "just now" merge count.
const flowRecentWindow = 20 * time.Minute

// StageTrackerFlowControl is flow.control on /api/stage-tracker. The open
// issues and pull requests, and the lines for issues opened and for merges,
// are elsewhere on the payload and not repeated.
type StageTrackerFlowControl struct {
	// Enabled is false when the owner switched the advice off; Advice is then
	// absent.
	Enabled bool `json:"enabled"`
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

	Advice *autobalance.FlowAdvice `json:"advice,omitempty"`
	// Hours are the hourly summaries of the last day, newest first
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
	r := autobalance.FlowReadings{
		Now: now, StartedAt: s.startedAt, Restoring: !resp.freshness.restoredAt.IsZero(), Stale: resp.OpenCountsStaleReason != "",
		Drain: gov.ProducerDrainActive(now), BaseRed: flowBaseRed(cfg, status), Budget: out.Budget,
		// With the one rule off there is no health line, so InWork is not
		// counted: the readings hold instead of reading 0 as a measurement.
		NoHealth:       resp.Health == nil,
		MergedLastHour: out.MergedHour, InWork: out.InWork, ByProducers: out.ByProducers, ByPeople: out.ByPeople,
		Stages: out.Stages, NotMoving: out.NotMoving, LastChange: s.flowLastCadenceChange(now), Cadences: cadences, NoSingleMode: !singleMode,
		Upgrading: upgrade != nil && upgrade.State == flowUpgradeStateUpgrading,
	}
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
		out.Advice = &advice
	}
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

// flowHourTitle is the title of the hourly summary when it is sent.
const flowHourTitle = "Hive: the last hour"

// flowHourOpen is the open count the hour's entry records. The rest of the
// flow holds its readings while the board is stale or still restoring what
// it had before a restart (flowHeld, flowLimit), and flowBoardOpen answers
// nil for the same states; the entry is written once, so an unread board
// must not write a permanent 0 open into it.
func flowHourOpen(r autobalance.FlowReadings) *int {
	if r.Restoring || r.Stale {
		return nil
	}
	return &r.Open
}

// flowRecordHour writes the entry of the hour that just ended, sends it when
// notifications.flow_summary asks for that, notes what this build saw for the
// hour now running, and lists the entries of the last day. The entry is
// written from the same readings as the panel, at the first build after the
// hour ends; merges are counted inside the hour itself.
func flowRecordHour(h *flowHistory, deps *Dependencies, r autobalance.FlowReadings, want autobalance.FlowTargets,
	c *StageTrackerFlowControl, budgetOut bool, merged func(from, to time.Time) int) []autobalance.FlowHour {
	entry, added := h.CloseHour(r.Now, func(start time.Time) autobalance.FlowHour {
		end := start.Add(time.Hour)
		return autobalance.FlowHour{
			Merged: merged(start, end), TargetMin: want.MergesMin, TargetMax: want.MergesMax, Average: c.MergedAverage,
			Open: flowHourOpen(r), OpenHourAgo: r.OpenHourAgo, Limit: autobalance.AdviseFlow(r, want).Limit,
			// A process that started after the hour began did not see all of it.
			Restarted: !r.StartedAt.IsZero() && r.StartedAt.After(start),
			BaseRed:   r.BaseRed, BudgetOut: budgetOut,
		}
	})
	if added {
		flowSendHour(deps, entry)
	}
	h.SeeHour(r.Now, r.BaseRed, budgetOut)
	return h.Hours(r.Now)
}

// flowSendHour sends one new entry through the notification channels when the
// owner asked for it: every hour, or only an hour under the target. Nothing
// is sent by default.
func flowSendHour(deps *Dependencies, entry autobalance.FlowHour) bool {
	if deps == nil || deps.Config == nil || deps.FlowSummaryNotify == nil {
		return false
	}
	switch deps.Config.Notifications.FlowSummaryMode() {
	case config.FlowSummaryEveryHour:
	case config.FlowSummaryUnderTarget:
		if !entry.Under() {
			return false
		}
	default:
		return false
	}
	deps.FlowSummaryNotify(flowHourTitle, entry.Line)
	return true
}

// flowBudgetUsedUp reports whether the forge request budget is used up: the
// API budget is in critical mode, so the hive skips all but the steps that
// keep work moving.
func flowBudgetUsedUp(status *StatusPayload) bool {
	mode, _ := status.APIBudget["mode"].(string)
	return mode == ghpkg.APIBudgetCritical.String()
}

// flowForgeBudget reads the forge request budget the hive's own GitHub
// transport recorded (hivecommons/hive#28747). The panel never calls the
// forge, so this reads the same accounting /api/gh-rate-limits reports, not
// the endpoint itself. nil without a GitHub client or before anything was
// recorded: a forge that reports no budget shows nothing. An adapter on
// another forge that reports one feeds the same line.
func flowForgeBudget(deps *Dependencies) *autobalance.FlowBudget {
	if deps == nil || deps.GHClient == nil {
		return nil
	}
	mode, snapshot := deps.GHClient.APIBudgetMode()
	return flowBudgetFromSnapshot(mode, snapshot)
}

// flowBudgetFromSnapshot shapes the GitHub reader's answer as the panel's
// forge-neutral budget. A reader with nothing recorded yet has no budget to
// report.
func flowBudgetFromSnapshot(mode ghpkg.APIBudgetMode, snapshot ghpkg.APIBudgetSnapshot) *autobalance.FlowBudget {
	if snapshot.Limit <= 0 && snapshot.Remaining <= 0 && snapshot.Reset.IsZero() {
		return nil
	}
	b := &autobalance.FlowBudget{
		Remaining: snapshot.Remaining, Limit: snapshot.Limit,
		Critical: mode == ghpkg.APIBudgetCritical,
	}
	if !snapshot.Reset.IsZero() {
		b.ResetAt = &snapshot.Reset
	}
	return b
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

// flowNotMovingRefs caps the rows one reason names, so a payload stays small
// and the activity monitor's search stays within what one line reads.
const flowNotMovingRefs = 50

// flowNotMoving counts, from the rows of the stage tracker's own answer, the
// work that is finished or nearly finished and does not move, by reason
// (hivecommons/hive#28745). No second rule: a row counts once, under the
// first reason that fits, in the order of the issue's table, and the refs it
// names are the rows the number is made of. Rows on hold are paused on
// purpose and rows still being checked state nothing the panel may rely on,
// so neither counts.
func flowNotMoving(resp *StageTrackerResponse, now time.Time) autobalance.FlowNotMoving {
	var out autobalance.FlowNotMoving
	count := func(reason string, it StageTrackerItem) {
		switch reason {
		case autobalance.FlowNotMovingReadyNotMerging:
			out.ReadyNotMerging++
			if age := flowReadySince(it, now); age > out.OldestReady {
				out.OldestReady = age
			}
		case autobalance.FlowNotMovingAICreditLine:
			out.AICreditLine++
		case autobalance.FlowNotMovingFailedChecks:
			out.FailedChecks++
		case autobalance.FlowNotMovingConflicts:
			out.Conflicts++
		case autobalance.FlowNotMovingDuplicates:
			out.Duplicates++
		case autobalance.FlowNotMovingDisconnected:
			out.Disconnected++
		default:
			return
		}
		if out.Refs == nil {
			out.Refs = map[string][]string{}
		}
		if len(out.Refs[reason]) < flowNotMovingRefs {
			out.Refs[reason] = append(out.Refs[reason], it.Repo+"#"+strconv.Itoa(it.Number))
		}
	}
	for _, i := range stageTrackerRowIndices(resp.Items) {
		it, row := &resp.Items[i], resp.Items[i].Simple
		if row == nil || row.Checking {
			continue
		}
		state := askpolicy.StateMoving
		if row.Outcome != nil {
			state = askpolicy.State(row.Outcome.State)
		}
		if state == askpolicy.StateHeld || state == askpolicy.StateDone {
			continue
		}
		// The hive's own verdict is ready: the one rule's next step is the
		// merge itself, and the change has been open past the wait. Not read
		// from labels: lgtm and approved are one setup's way to merge.
		if row.Outcome != nil && row.Outcome.Step == string(askpolicy.StepMerge) && flowReadySince(*it, now) >= autobalance.FlowReadyWait {
			count(autobalance.FlowNotMovingReadyNotMerging, *it)
			continue
		}
		// A commit credits an AI tool: a check only a message rewrite clears
		// fails (MessageRewriteCheck — the squash sign-off check, or the
		// sibling repositories' shared check name), and the fix lane rewrites
		// the messages.
		if it.Kind == "pr" && it.CIActivity != nil && ghpkg.MessageRewriteCheck(it.CIActivity.ChecksFailing) != "" {
			count(autobalance.FlowNotMovingAICreditLine, *it)
			continue
		}
		// A check fails on the head: the hive re-runs a flaky one, up to its
		// limit, and the fix lane takes the rest.
		if it.Kind == "pr" && it.CIActivity != nil && len(it.CIActivity.ChecksFailing) > 0 {
			count(autobalance.FlowNotMovingFailedChecks, *it)
			continue
		}
		// The head conflicts with, or is behind, its base: the update path
		// rebases it, up to its limit.
		if it.ConflictsWithBase {
			count(autobalance.FlowNotMovingConflicts, *it)
			continue
		}
		// Two changes for one issue: the merge queue kept both, and a person
		// closes one.
		if it.MergeGate != nil && it.MergeGate.DuplicateOf > 0 {
			count(autobalance.FlowNotMovingDuplicates, *it)
			continue
		}
		// Parked after workers left it without a pull request: the loop guard
		// spent the issue's turns and asked the owner (simpleKeepUnmoved). A
		// disconnect must not count as a failed attempt
		// (hivecommons/hive#28632), so a number here says that rule or the
		// park beneath it needs a look.
		if it.Kind == "issue" && it.workerUnmoved {
			count(autobalance.FlowNotMovingDisconnected, *it)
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

// flowBaseRed reports whether the primary repository's base branch is red: an
// open pull request there fails only on checks the base fails too. Another
// repository's red base stops its own merges, not the hive's flow. With no
// primary repository named, only a hive that watches one has an answer.
func flowBaseRed(cfg *config.Config, status *StatusPayload) bool {
	if cfg.Project.PrimaryRepo == "" && len(status.Repos) != 1 {
		return false
	}
	for _, repo := range status.Repos {
		if cfg.Project.PrimaryRepo != "" && !sameRepoSpelling(overviewRepoName(repo), cfg.Project.PrimaryRepo) {
			continue
		}
		for _, fp := range frontendRepoPRs(repo, false) {
			if fp.pr.AllFailuresBaseRed() {
				return true
			}
		}
	}
	return false
}

// flowCadenceActions are the audit actions that move a producer's cadence.
var flowCadenceActions = []string{"config_agent_cadences", "flow_balance_apply", "producer_hold", "producer_release"}

// flowCadenceReadEvery spaces the reads of the audit files: the board is built
// several times a minute.
const flowCadenceReadEvery = time.Minute

// flowLastCadenceChange is when a cadence last changed within the cool-down,
// by hand or by a suggestion; zero when none did. The audit files are the
// record: the log in memory keeps its last few hundred entries only, less than
// an hour's on a busy hive. It is read too, for a change made since the files
// were.
func (s *Server) flowLastCadenceChange(now time.Time) time.Time {
	if s.audit == nil {
		return time.Time{}
	}
	since := now.Add(-autobalance.FlowCooldown)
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
// governor.flow_balance.enabled, governor.flow_balance.average_since and
// governor.flow_balance.targets.merges_per_hour_min,
// governor.flow_balance.targets.merges_per_hour_max,
// governor.flow_balance.targets.in_work_max and
// governor.flow_balance.targets.waiting_for_person_max. A key that is absent
// is left alone; targets are replaced as a block; an empty average_since goes
// back to the default window.
func (s *Server) handleFlowBalanceSettingsPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		Enabled      *bool                     `json:"enabled"`
		Targets      *config.FlowTargetsConfig `json:"targets"`
		AverageSince *string                   `json:"average_since"`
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
	s.auditFromRequest(r, "config_flow_balance", auditDetail(detail...), "")
	s.refreshAndPersist()
	jsonResponse(w, map[string]any{"ok": true, "enabled": s.deps.Config.Governor.FlowBalanceEnabled(), "targets": fb.Targets, "average_since": fb.AverageSince})
}

// flowTargetsText is the targets in one audit value, 0 for one not set.
func flowTargetsText(t config.FlowTargetsConfig) string {
	return fmt.Sprintf("merges %d to %d per hour; in work %d; waiting for a person %d", t.MergesPerHourMin, t.MergesPerHourMax, t.InWorkMax, t.WaitingForPersonMax)
}

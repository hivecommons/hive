package dashboard

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// The governor's cadence for Clanker-run roles (hivecommons/hive#26195).
//
// The governor paces the hive's own agents: each mode sets a cadence per
// agent, or per class through its policies line, including pause. A role run
// outside the pod (a scheduled one-shot turn, a relay) was paced by nothing
// but its own scheduler. This file makes the governor's answer the one such a
// role follows:
//
//   - roleCadenceDecision resolves the role's cadence in the current mode
//     with config.RoleCadenceForMode, the same chain the governor's timer
//     uses, and decides whether a turn is due since the role's last one;
//   - roleTurnStore is the durable record of those turns (started, finished,
//     issues filed), so the decision is right after a restart;
//   - GET /api/contribute/producer-allowed carries the decision, and an
//     allowed answer starts the role's turn; POST /api/contribute/role-turn
//     reports the turn's start and finish;
//   - roleCadenceGate withholds a task from a relay whose role is not due;
//   - the status payload carries the same decision per role.
//
// A dashboard kick of the role's hive agent also reaches the ClankeR runs of
// the role (hivecommons/hive#28317): the kick writes a credit on the role's
// turn record, the credit makes the next turn due at once on every surface
// above (waiving the cadence interval and the mode's pause of it — Drain
// mode and an operator's pause of the agent still refuse), one turn that
// starts spends it (a relay task hand-out does not), and it lapses after
// kickCreditTTL so a kick nobody picks up cannot start a turn hours later.
//
// Everything is keyed by ROLE and nothing is specific to producers. Which
// classes the cadence is enforced on is governor.clanker_cadence_classes
// (produces by default): a role of any other class is resolved, recorded and
// shown, and never refused. The one exception is a role whose work lane is the
// cadence lane (dedupe): that lane holds it to its own cadence whatever its
// class (cadenceLaneRoleCadence), and the status payload says so.
const (
	// refusalGovernorCadence is the producer-allowed refusal and the
	// task_unavailable reason for a role whose cadence has not elapsed since
	// its last turn.
	refusalGovernorCadence = "governor_cadence"
	// refusalGovernorPaused is the refusal for a role the governor pauses in
	// the current mode, or whose hive agent an operator paused by hand.
	refusalGovernorPaused = "governor_paused"
	// refusalGovernorCadenceInvalid is the refusal for a cadence the governor
	// itself would not run (it gives the in-pod agent no timer kicks either).
	refusalGovernorCadenceInvalid = "governor_cadence_invalid"

	// roleCadenceSourceAgentPaused is the cadence source when the hive agent
	// of the role is paused by an operator: the pause wins over any cadence.
	roleCadenceSourceAgentPaused = "agent_paused"
	// roleCadenceSourceOnDemand is the cadence source for a role whose hive
	// agent is on demand: the governor does not timer-kick it, so there is no
	// cadence to hold a Clanker run of it to.
	roleCadenceSourceOnDemand = "on_demand"

	// roleCadencePauseDisplay is how a paused cadence is reported.
	roleCadencePauseDisplay = "pause"

	// Turn transports: how the hive learned of a turn.
	roleTurnTransportOneShot = "one_shot"
	roleTurnTransportRelay   = "relay"
	// roleTurnTransportLane is a turn a cadence-lane claim started
	// (clanker_cadence_lane.go): the claim is the turn, and its release
	// ends it.
	roleTurnTransportLane = "lane"

	// Turn phases a worker reports on POST /api/contribute/role-turn.
	roleTurnPhaseStarted  = "started"
	roleTurnPhaseFinished = "finished"

	// roleTurnStatusRunning is a turn that started and has not reported its
	// end.
	roleTurnStatusRunning = "running"

	roleTurnsFileName = "role-turns.json"
	// roleTurnIDBytes is the random half of a turn id.
	roleTurnIDBytes = 6
	// roleTurnReportMaxBodyBytes bounds a role-turn report.
	roleTurnReportMaxBodyBytes = 4096
	// roleTurnMaxStatusLen bounds the free-text status a worker reports.
	roleTurnMaxStatusLen = 64
	// roleTurnMaxIssues bounds the issue counts a worker reports, so a
	// malformed report cannot put an absurd figure on the dashboard.
	roleTurnMaxIssues = 1000
	// roleCadenceAskFresh is how long a role that only ASKED (and was told to
	// wait) stays listed in the status payload. It covers several scheduler
	// ticks, so a waiting scheduled role does not flicker out of the roster.
	roleCadenceAskFresh = time.Hour
	// kickCreditTTL is how long a dashboard kick keeps the role's next turn
	// due (hivecommons/hive#28317): several ticks of every entry point that
	// can take the turn (the producer entrypoint polls every 5–10 minutes, a
	// cadence-lane worker every POLL_SEC), and short enough that a kick
	// nobody picks up cannot start a turn hours later.
	kickCreditTTL = 30 * time.Minute
)

// roleTurnsPath overrides the turn ledger file in tests; "" means the
// contributors data directory.
var roleTurnsPath = ""

// roleTurnRecord is the last turn of one role for this hive, and the last
// time the role asked whether it may run.
type roleTurnRecord struct {
	Role           string    `json:"role"`
	TurnID         string    `json:"turn_id,omitempty"`
	Transport      string    `json:"transport,omitempty"`
	By             string    `json:"by,omitempty"`
	StartedAt      time.Time `json:"started_at,omitzero"`
	FinishedAt     time.Time `json:"finished_at,omitzero"`
	Status         string    `json:"status,omitempty"`
	IssuesFiled    int       `json:"issues_filed"`
	IssuesVerified int       `json:"issues_verified"`
	// Reported is true once the worker itself confirmed the turn (a start or
	// finish report). False means the hive only knows it allowed the turn.
	Reported bool `json:"reported,omitempty"`
	// LastAskedAt / LastRefusal are the role's most recent ask and the
	// refusal it was given ("" when it was allowed).
	LastAskedAt time.Time `json:"last_asked_at,omitzero"`
	LastAskedBy string    `json:"last_asked_by,omitempty"`
	LastRefusal string    `json:"last_refusal,omitempty"`
	// KickCreditAt is when a dashboard kick of the role's hive agent made
	// the role's next ClankeR turn due at once (hivecommons/hive#28317).
	// The kick reaches the in-pod session directly; this credit is what
	// reaches a ClankeR running the same role outside the pod. A turn that
	// starts while it is live spends it (an ordinary fix task handed to the
	// role's relay does not), and a kick nobody picks up lapses after
	// kickCreditTTL. It is durable, so a restart does not lose it.
	KickCreditAt time.Time `json:"kick_credit_at,omitzero"`
}

// kickCreditLive reports whether a dashboard kick still makes the role's
// next turn due at now.
func (rec roleTurnRecord) kickCreditLive(now time.Time) bool {
	return !rec.KickCreditAt.IsZero() && now.Sub(rec.KickCreditAt) <= kickCreditTTL
}

// roleTurnStore is the durable per-role turn record. It is small (one record
// per role) and written whole, atomically, on every turn change. An ask is
// kept in memory only: it changes nothing a restart must remember.
type roleTurnStore struct {
	mu      sync.Mutex
	path    string
	records map[string]roleTurnRecord
}

// newRoleTurnStore loads the ledger at path. path "" keeps the store in
// memory. An unreadable ledger starts empty and says so in the log: the cost
// is one early turn per role, never a refused one.
func newRoleTurnStore(path string) *roleTurnStore {
	st := &roleTurnStore{path: path, records: map[string]roleTurnRecord{}}
	if path == "" {
		return st
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			slog.Warn("role turn ledger unreadable, starting empty", "path", path, "error", err)
		}
		return st
	}
	var records []roleTurnRecord
	if err := json.Unmarshal(data, &records); err != nil {
		slog.Warn("role turn ledger corrupt, starting empty", "path", path, "error", err)
		return st
	}
	for _, rec := range records {
		if rec.Role != "" {
			st.records[rec.Role] = rec
		}
	}
	return st
}

// persistLocked writes the ledger. Caller holds st.mu.
func (st *roleTurnStore) persistLocked() {
	if st.path == "" {
		return
	}
	records := make([]roleTurnRecord, 0, len(st.records))
	for _, rec := range st.records {
		records = append(records, rec)
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Role < records[j].Role })
	data, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		slog.Error("role turn ledger encode failed", "error", err)
		return
	}
	if err := writeFileAtomicUnique(st.path, data); err != nil {
		slog.Error("role turn ledger write failed", "path", st.path, "error", err)
	}
}

// get returns the record of role.
func (st *roleTurnStore) get(role string) (roleTurnRecord, bool) {
	if st == nil {
		return roleTurnRecord{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	rec, ok := st.records[role]
	return rec, ok
}

// list returns every record, by role.
func (st *roleTurnStore) list() []roleTurnRecord {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]roleTurnRecord, 0, len(st.records))
	for _, rec := range st.records {
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Role < out[j].Role })
	return out
}

// noteAsk records that role asked at now and what it was told.
func (st *roleTurnStore) noteAsk(role, by, refusal string, now time.Time) {
	if st == nil || role == "" {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	rec := st.records[role]
	rec.Role = role
	rec.LastAskedAt, rec.LastAskedBy, rec.LastRefusal = now, by, refusal
	st.records[role] = rec
}

// noteKick credits role with a dashboard kick at now, making its next turn
// due at once (hivecommons/hive#28317). A kick while one is already live
// refreshes it: one kick is worth one turn, and the kick endpoint already
// deduplicates the delivery itself, so a retry cannot buy a second turn.
func (st *roleTurnStore) noteKick(role string, now time.Time) {
	if st == nil || role == "" {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	rec := st.records[role]
	rec.Role = role
	rec.KickCreditAt = now
	st.records[role] = rec
	st.persistLocked()
}

// newRoleTurnID is "<role>-<unix>-<random>": readable in a log, unique enough
// to tell a turn from the one after it.
func newRoleTurnID(role string, now time.Time) string {
	buf := make([]byte, roleTurnIDBytes)
	if _, err := rand.Read(buf); err != nil {
		return role + "-" + now.UTC().Format("20060102T150405.000000000")
	}
	return role + "-" + now.UTC().Format("20060102T150405") + "-" + hex.EncodeToString(buf)
}

// start records a new turn of role beginning at now and returns it. It is
// what an allowed answer and a relay hand-out call: the cadence clock of the
// role restarts here, as the governor's does at a kick.
//
// A turn that starts spends the role's kick credit — one kick is worth one
// turn (hivecommons/hive#28317) — with the one exception the issue names: an
// ordinary fix task handed to the role's relay is not the turn a kick buys,
// so a relay start keeps the credit for the cadence entry points.
func (st *roleTurnStore) start(role, transport, by string, now time.Time) roleTurnRecord {
	if st == nil || role == "" {
		return roleTurnRecord{}
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	prev := st.records[role]
	rec := roleTurnRecord{
		Role: role, TurnID: newRoleTurnID(role, now), Transport: transport, By: by,
		StartedAt: now, Status: roleTurnStatusRunning,
		LastAskedAt: prev.LastAskedAt, LastAskedBy: prev.LastAskedBy, LastRefusal: prev.LastRefusal,
	}
	if transport == roleTurnTransportRelay {
		rec.KickCreditAt = prev.KickCreditAt
	}
	st.records[role] = rec
	st.persistLocked()
	return rec
}

// reportStarted confirms a turn the worker says it began. A turn id the hive
// already holds is confirmed in place (its start stays the moment it was
// allowed, and a relay turn's kick credit with it). Any other id is a turn
// the hive did not record (it restarted without its ledger, or the worker
// never asked): it is recorded as starting now, so the cadence still counts
// it — and it spends the role's kick credit, because it is a real turn of
// the role the kick may have been what set running
// (hivecommons/hive#28317).
func (st *roleTurnStore) reportStarted(role, turnID, transport, by string, now time.Time) roleTurnRecord {
	if st == nil || role == "" {
		return roleTurnRecord{}
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	rec := st.records[role]
	if turnID != "" && rec.TurnID == turnID {
		rec.Reported = true
		st.records[role] = rec
		st.persistLocked()
		return rec
	}
	if turnID == "" {
		turnID = newRoleTurnID(role, now)
	}
	rec = roleTurnRecord{
		Role: role, TurnID: turnID, Transport: transport, By: by,
		StartedAt: now, Status: roleTurnStatusRunning, Reported: true,
		LastAskedAt: rec.LastAskedAt, LastAskedBy: rec.LastAskedBy, LastRefusal: rec.LastRefusal,
	}
	st.records[role] = rec
	st.persistLocked()
	return rec
}

// reportFinished closes the role's current turn. It answers false, and
// changes nothing, when turnID names a turn other than the current one: a
// late report from an earlier turn must not close the turn that replaced it.
// An empty turnID closes the current turn (a relay has no id to quote).
func (st *roleTurnStore) reportFinished(role, turnID, status string, filed, verified int, now time.Time) (roleTurnRecord, bool) {
	if st == nil || role == "" {
		return roleTurnRecord{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	rec, ok := st.records[role]
	if !ok || rec.TurnID == "" || (turnID != "" && rec.TurnID != turnID) {
		return rec, false
	}
	rec.FinishedAt, rec.Status, rec.Reported = now, status, true
	rec.IssuesFiled, rec.IssuesVerified = filed, verified
	st.records[role] = rec
	st.persistLocked()
	return rec, true
}

// roleTurnsLedgerPath resolves the turn ledger's file: the test override when
// set, else the contributors data directory when it exists (the PVC-backed
// directory the hub's other Clanker ledgers live in), else "": the store
// stays in memory.
func roleTurnsLedgerPath() string {
	if roleTurnsPath != "" {
		return roleTurnsPath
	}
	dir := getContributorsDir()
	if dir == "" {
		return ""
	}
	if _, err := os.Stat(dir); err != nil {
		return ""
	}
	return filepath.Join(dir, roleTurnsFileName)
}

// roleTurns is the server's turn ledger, loaded on first use.
func (s *Server) roleTurns() *roleTurnStore {
	if s == nil {
		return nil
	}
	s.roleTurnOnce.Do(func() { s.roleTurnStore = newRoleTurnStore(roleTurnsLedgerPath()) })
	return s.roleTurnStore
}

// roleCadenceMode is the governor mode the cadence is resolved in, as its
// config key (surge, busy, quiet, idle). A hive with no governor reads idle,
// the mode the governor itself falls back to.
func (s *Server) roleCadenceMode() string {
	mode := strings.ToLower(strings.TrimSpace(s.healthGovernorMode()))
	if mode == "" {
		return config.IdleModeKey
	}
	return mode
}

// roleTurnView is a turn as the API and the status payload report it.
type roleTurnView struct {
	TurnID         string `json:"turn_id,omitempty"`
	Transport      string `json:"transport,omitempty"`
	By             string `json:"by,omitempty"`
	StartedAt      string `json:"started_at,omitempty"`
	FinishedAt     string `json:"finished_at,omitempty"`
	Status         string `json:"status,omitempty"`
	IssuesFiled    int    `json:"issues_filed"`
	IssuesVerified int    `json:"issues_verified"`
	// Reported is false when the hive only knows it allowed the turn: the
	// worker never confirmed it (an entry point older than turn reports).
	Reported bool `json:"reported"`
}

func roleTurnViewOf(rec roleTurnRecord) *roleTurnView {
	if rec.TurnID == "" || rec.StartedAt.IsZero() {
		return nil
	}
	v := &roleTurnView{
		TurnID: rec.TurnID, Transport: rec.Transport, By: rec.By,
		StartedAt: rec.StartedAt.UTC().Format(time.RFC3339), Status: rec.Status,
		IssuesFiled: rec.IssuesFiled, IssuesVerified: rec.IssuesVerified, Reported: rec.Reported,
	}
	if !rec.FinishedAt.IsZero() {
		v.FinishedAt = rec.FinishedAt.UTC().Format(time.RFC3339)
	}
	return v
}

// roleCadenceInfo is the governor's decision for one role: what cadence it
// has in the current mode, whether a turn is due, and when the next one is.
// It is the `cadence` block of producer-allowed and an entry of the status
// payload's clankerRoleCadences.
type roleCadenceInfo struct {
	Role string `json:"role"`
	// Mode is the governor mode the cadence was resolved in.
	Mode string `json:"mode"`
	// QueueEffect is the role's class (produces, resolves, gates or "").
	QueueEffect string `json:"queue_effect,omitempty"`
	// Enforced reports whether the hive holds this role to the cadence: its
	// class is on governor.clanker_cadence_classes. When false the rest is
	// information only and Due is always true.
	Enforced bool `json:"enforced"`
	// Cadence is the effective value: an interval ("30m"), "pause",
	// "continuous", a times or cron summary, or "" when no mode names one.
	Cadence string `json:"cadence"`
	// Source says where it came from: mode_cadence, mode_policy,
	// idle_cadence, idle_policy, agent_paused, on_demand or unset.
	Source string `json:"source"`
	// IntervalSeconds is the interval of an interval cadence, else 0.
	IntervalSeconds int64 `json:"interval_seconds,omitempty"`
	// Paused reports a cadence that holds the role (pause, off, or a manual
	// pause of the hive agent).
	Paused bool `json:"paused"`
	// Due reports whether a turn may start now as far as the cadence goes.
	// Drain mode is decided separately and wins.
	Due bool `json:"due"`
	// Refusal is why Due is false: governor_cadence, governor_paused or
	// governor_cadence_invalid, or cadence_lane_min_interval on the cadence
	// lane.
	Refusal string `json:"refusal,omitempty"`
	// Reason is the sentence for Refusal, or for an unenforced cadence.
	Reason string `json:"reason,omitempty"`
	// NextAllowedAt is when the next turn is due (RFC3339). Empty when a
	// turn is due now, and when the role is paused (no time is known).
	NextAllowedAt string `json:"next_allowed_at,omitempty"`
	// KickDue reports that a dashboard kick made this turn due at once
	// (hivecommons/hive#28317): the kick waived the cadence interval (or
	// the mode's pause of it, or the cadence lane's own minimum) for this
	// one turn. Drain mode and an operator's pause of the agent still
	// refuse, and are not marked here.
	KickDue bool `json:"kick_due,omitempty"`
	// LastTurn is the role's most recent turn for this hive, if any.
	LastTurn *roleTurnView `json:"last_turn,omitempty"`
	// LastAskedAt is when the role last asked whether it may run.
	LastAskedAt string `json:"last_asked_at,omitempty"`
}

// roleCadenceDecision is the ONE rule for "may this role start a turn now as
// far as the governor's cadence goes". It is a pure function of the config,
// the governor mode, the role's last turn and the clock, so every surface
// (the producer check, relay selection, the status payload) gives the same
// answer, and a mode change takes effect on the very next ask.
//
// Precedence, first match wins:
//  1. the role's class is not on governor.clanker_cadence_classes: due,
//     Enforced false;
//  2. the hive agent of the role is paused by an operator: governor_paused;
//  3. the hive agent of the role is on demand: due (nothing to pace);
//  4. no mode names a cadence for the role: due (source unset);
//  5. the cadence is pause or off: governor_paused;
//  6. the cadence is continuous: due;
//  7. the cadence is invalid: governor_cadence_invalid;
//  8. otherwise due exactly when the governor's own timer would kick an
//     in-pod agent whose last kick was the role's last turn start
//     (config.Cadence.DueOccurrence).
//
// A live dashboard-kick credit (hivecommons/hive#28317) waives 5 and 8 for
// one turn: the operator's kick reaches the in-pod agent directly whatever
// its cadence, and the credit gives the ClankeR runs of the same role the
// same authority. It never waives 2 (an operator's pause of the agent), and
// Drain mode is decided before the cadence everywhere and wins too.
func roleCadenceDecision(cfg *config.Config, role, mode string, last roleTurnRecord, now time.Time) roleCadenceInfo {
	return roleCadenceDecisionEnforced(cfg, role, mode, last, now, cfg != nil && cfg.ClankerCadenceApplies(normalizeAgentRole(role)))
}

// roleCadenceDecisionEnforced is roleCadenceDecision with the class rule
// (precedence 1) already decided by the caller. The cadence lane holds a
// non-producer role to its cadence whatever the class list says
// (cadenceLaneRoleCadence); every other caller uses roleCadenceDecision.
func roleCadenceDecisionEnforced(cfg *config.Config, role, mode string, last roleTurnRecord, now time.Time, enforced bool) roleCadenceInfo {
	role = normalizeAgentRole(role)
	if mode = strings.ToLower(strings.TrimSpace(mode)); mode == "" {
		mode = config.IdleModeKey
	}
	info := roleCadenceInfo{Role: role, Mode: mode, Source: config.RoleCadenceSourceUnset, Due: true}
	info.LastTurn = roleTurnViewOf(last)
	if !last.LastAskedAt.IsZero() {
		info.LastAskedAt = last.LastAskedAt.UTC().Format(time.RFC3339)
	}
	if cfg == nil || role == "" {
		return info
	}
	info.QueueEffect = cfg.AgentQueueEffect(role)
	info.Enforced = enforced
	rc := cfg.RoleCadenceForMode(role, mode)
	info.Source = rc.Source
	if rc.Set() {
		info.Cadence = cadenceDisplay(rc.Cadence)
		if rc.Paused() {
			info.Cadence, info.Paused = roleCadencePauseDisplay, true
		}
	}
	agent, configured := cfg.Agents[role]
	if configured && agent.Paused {
		info.Source, info.Cadence, info.Paused = roleCadenceSourceAgentPaused, roleCadencePauseDisplay, true
	}
	if !info.Enforced {
		info.Reason = "the governor does not hold " + roleClassText(info.QueueEffect) + " to a cadence (governor.clanker_cadence_classes)"
		return info
	}
	if configured && agent.Paused {
		return info.refuse(refusalGovernorPaused, "hive agent "+role+" is paused by an operator, so its Clanker turns are paused too. They resume when the agent is resumed.")
	}
	if configured && agent.OnDemand {
		info.Source = roleCadenceSourceOnDemand
		info.Reason = "hive agent " + role + " is on demand: the governor sets it no cadence to follow"
		return info
	}
	if !rc.Set() {
		info.Reason = "no governor mode sets a cadence for role " + role + ", so the governor does not pace it"
		return info
	}
	if rc.Paused() {
		// A dashboard kick waives the MODE's pause for one turn, exactly as
		// it reaches the in-pod agent whatever its cadence says: the
		// operator asked for the role to run now. An operator's pause of
		// the agent itself was already refused above and is never waived.
		if last.kickCreditLive(now) {
			return info.kickWaived(last.KickCreditAt)
		}
		return info.refuse(refusalGovernorPaused, "the governor pauses role "+role+" in "+mode+" mode ("+roleCadenceSourceText(rc.Source, mode)+"). It resumes when the mode or the cadence changes.")
	}
	if rc.Cadence.IsContinuous() {
		return info
	}
	if err := rc.Cadence.Validate(); err != nil {
		return info.refuse(refusalGovernorCadenceInvalid, "the governor cadence for role "+role+" in "+mode+" mode is invalid ("+err.Error()+"), so no turn runs until it is fixed")
	}
	if rc.Cadence.Mode() == config.CadenceModeInterval {
		period, ok := rc.Cadence.Period(now)
		if !ok {
			return info.refuse(refusalGovernorCadenceInvalid, "the governor cadence for role "+role+" in "+mode+" mode ("+rc.Cadence.Interval()+") is not an interval the governor can run, so no turn runs until it is fixed")
		}
		info.IntervalSeconds = int64(period / time.Second)
	}
	if _, due := rc.Cadence.DueOccurrence(last.StartedAt, now, 0); due {
		return info
	}
	// A dashboard kick makes this turn due before the interval has elapsed
	// (hivecommons/hive#28317): the operator asked for the role to run now,
	// and the ClankeR entry points (the scheduled one-shot run, a cadence
	// lane worker) take the turn on their next poll. The turn that starts
	// spends the credit, so one kick is worth one turn.
	if last.kickCreditLive(now) {
		return info.kickWaived(last.KickCreditAt)
	}
	next, hasNext := time.Time{}, false
	if rc.Cadence.Mode() == config.CadenceModeInterval {
		next, hasNext = rc.Cadence.NextAfter(last.StartedAt)
	} else {
		next, hasNext = rc.Cadence.NextAfter(now)
	}
	reason := "the governor cadence for role " + role + " in " + mode + " mode is " + info.Cadence + " (" + roleCadenceSourceText(rc.Source, mode) + ")"
	if !last.StartedAt.IsZero() {
		reason += "; its last turn started " + last.StartedAt.UTC().Format(time.RFC3339)
	}
	if hasNext {
		info.NextAllowedAt = next.UTC().Format(time.RFC3339)
		reason += "; the next turn is due " + info.NextAllowedAt
	}
	return info.refuse(refusalGovernorCadence, reason)
}

// refuse marks the decision not due.
func (info roleCadenceInfo) refuse(refusal, reason string) roleCadenceInfo {
	info.Due, info.Refusal, info.Reason = false, refusal, reason
	return info
}

// kickWaived is the decision a live dashboard-kick credit turns a refusal
// into: due at once, flagged as the kick's doing, so every answer says why
// it did not wait for the cadence (hivecommons/hive#28317). Pause and Drain
// mode are decided elsewhere and never reach here.
func (info roleCadenceInfo) kickWaived(at time.Time) roleCadenceInfo {
	info.Due, info.KickDue = true, true
	info.Refusal, info.NextAllowedAt = "", ""
	info.Reason = "a dashboard kick at " + at.UTC().Format(time.RFC3339) + " made this turn due at once"
	return info
}

// roleClassText names a class in a sentence.
func roleClassText(effect string) string {
	if effect == "" {
		return "a role with no queue-effect class"
	}
	return "`" + effect + "` roles"
}

// roleCadenceSourceText names the config key a cadence came from.
func roleCadenceSourceText(source, mode string) string {
	switch source {
	case config.RoleCadenceSourceMode:
		return "governor.modes." + mode + " cadence"
	case config.RoleCadenceSourcePolicy:
		return "governor.modes." + mode + ".policies"
	case config.RoleCadenceSourceIdle:
		return "governor.modes." + config.IdleModeKey + " cadence, the fallback"
	case config.RoleCadenceSourceIdlePolicy:
		return "governor.modes." + config.IdleModeKey + ".policies, the fallback"
	}
	return source
}

// roleCadenceFor is the decision for role right now.
func (s *Server) roleCadenceFor(role string, now time.Time) roleCadenceInfo {
	role = normalizeAgentRole(role)
	last, _ := s.roleTurns().get(role)
	return roleCadenceDecision(s.laneConfig(), role, s.roleCadenceMode(), last, now)
}

// noteKickCredit records a dashboard kick of agent name in the role's turn
// ledger (hivecommons/hive#28317). The kick prompt reaches the hive's own
// in-pod session directly; a ClankeR running the same role outside the pod
// hears about it only through the cadence, and the credit is what tells it:
// the role's next turn becomes due at once for whoever asks first — the
// scheduled one-shot run or a cadence-lane worker. Callers are the two
// points where a dashboard kick is proven delivered (next to
// Governor.RecordKick), so a refused or deduplicated kick buys nothing.
func (s *Server) noteKickCredit(name string) {
	s.roleTurns().noteKick(normalizeAgentRole(name), time.Now().UTC())
}

// roleCadenceServer is the hub's server, or nil.
func (h *ContributeWSHub) roleCadenceServer() *Server {
	if h == nil || h.server == nil || h.server.deps == nil {
		return nil
	}
	return h.server
}

// roleCadenceHoldsConnection reports whether the governor's cadence is
// holding c's role right now, with the decision.
func (h *ContributeWSHub) roleCadenceHoldsConnection(c *ContributorConnection, now time.Time) (roleCadenceInfo, bool) {
	s := h.roleCadenceServer()
	if s == nil || c == nil {
		return roleCadenceInfo{}, false
	}
	role := normalizeAgentRole(c.role)
	if role == "" {
		return roleCadenceInfo{}, false
	}
	info := s.roleCadenceFor(role, now)
	return info, info.Enforced && !info.Due
}

// roleCadenceGate is the task_unavailable answer for a relay whose role the
// governor's cadence is holding, or nil when c may be handed work. It sits
// after producerDrainGate on the same selection paths, so Drain mode's answer
// wins, and a pushed fix skips a held relay the same way. One handed task is
// one turn: noteRoleTurnHandedOut starts the role's cadence clock when a task
// actually goes out, so an empty queue never spends a turn. A task the relay
// already holds is not revoked.
func (h *ContributeWSHub) roleCadenceGate(c *ContributorConnection) *WSMessage {
	now := time.Now().UTC()
	info, held := h.roleCadenceHoldsConnection(c, now)
	if !held {
		return nil
	}
	h.roleCadenceServer().roleTurns().noteAsk(info.Role, connectionLogin(c), info.Refusal, now)
	msg := h.taskUnavailable(info.Refusal)
	msg.Message = info.Reason
	return msg
}

// connectionLogin is the GitHub login behind a relay connection, or "".
func connectionLogin(c *ContributorConnection) string {
	if c == nil || c.profile == nil {
		return ""
	}
	return c.profile.GitHubUsername
}

// roleTurnTracked reports whether a relay hand-out to role is recorded as a
// turn: the role has a queue-effect class. A plain contributor relay (no
// role) and an unclassified role are not paced and leave no record.
func roleTurnTracked(cfg *config.Config, role string) bool {
	return role != "" && cfg != nil && cfg.AgentQueueEffect(role) != ""
}

// noteRoleTurnHandedOut records a relay turn when msg hands c a task. It is
// the relay's equivalent of an allowed producer check.
func (h *ContributeWSHub) noteRoleTurnHandedOut(c *ContributorConnection, msg *WSMessage) {
	if msg == nil || (msg.Type != "task_assign" && msg.Type != "task_assign_external") {
		return
	}
	s := h.roleCadenceServer()
	if s == nil || c == nil {
		return
	}
	role := normalizeAgentRole(c.role)
	if !roleTurnTracked(s.laneConfig(), role) {
		return
	}
	s.roleTurns().start(role, roleTurnTransportRelay, connectionLogin(c), time.Now().UTC())
}

// noteRoleTurnFinished closes the relay turn of c's role with status. Only a
// turn this transport started is closed, so a relay finishing rework never
// closes a scheduled turn of the same role.
func (h *ContributeWSHub) noteRoleTurnFinished(c *ContributorConnection, status string) {
	s := h.roleCadenceServer()
	if s == nil || c == nil {
		return
	}
	role := normalizeAgentRole(c.role)
	rec, ok := s.roleTurns().get(role)
	if !ok || rec.Transport != roleTurnTransportRelay || !rec.FinishedAt.IsZero() {
		return
	}
	s.roleTurns().reportFinished(role, rec.TurnID, status, 0, 0, time.Now().UTC())
}

// stampClankerRoleCadence writes the governor's decision onto each Clanker
// row, so a row shows its cadence the way a hive agent row does. rows is the
// freshly built serve-time slice, so it is stamped in place.
func (s *Server) stampClankerRoleCadence(rows []FrontendClankerAgent, now time.Time) {
	if s == nil || s.deps == nil || len(rows) == 0 {
		return
	}
	byRole := map[string]roleCadenceInfo{}
	for i := range rows {
		role := normalizeAgentRole(rows[i].Role)
		if role == "" {
			continue
		}
		info, ok := byRole[role]
		if !ok {
			info = s.statusRoleCadence(role, now)
			byRole[role] = info
		}
		rows[i].CadenceMode = info.Mode
		rows[i].Cadence = info.Cadence
		rows[i].CadenceSource = info.Source
		rows[i].CadenceEnforced = info.Enforced
		rows[i].CadenceWait = info.Refusal
		rows[i].NextAllowedAt = info.NextAllowedAt
		if info.LastTurn != nil {
			rows[i].LastTurnAt = info.LastTurn.StartedAt
		}
	}
}

// clankerRoleCadences is the status payload's per-role list: every role with
// a recorded turn or a recent ask, plus every role a live Clanker row names.
// A scheduled one-shot role has no connection and no row of its own, so this
// list is where the roster learns its cadence, last turn and why it waits.
func (s *Server) clankerRoleCadences(rows []FrontendClankerAgent, now time.Time) []roleCadenceInfo {
	if s == nil || s.deps == nil {
		return nil
	}
	roles := map[string]bool{}
	for _, row := range rows {
		if role := normalizeAgentRole(row.Role); role != "" {
			roles[role] = true
		}
	}
	for _, rec := range s.roleTurns().list() {
		if !rec.StartedAt.IsZero() || now.Sub(rec.LastAskedAt) <= roleCadenceAskFresh {
			roles[rec.Role] = true
		}
	}
	if len(roles) == 0 {
		return nil
	}
	names := make([]string, 0, len(roles))
	for role := range roles {
		names = append(names, role)
	}
	sort.Strings(names)
	out := make([]roleCadenceInfo, 0, len(names))
	for _, role := range names {
		out = append(out, s.statusRoleCadence(role, now))
	}
	return out
}

// roleCadenceSignature identifies what the roster DRAWS of the per-role
// cadence list, for the agent-status frame's change detection. It leaves out
// the last-asked time, which moves on every scheduler tick and changes
// nothing a row shows.
func roleCadenceSignature(list []roleCadenceInfo) string {
	var b strings.Builder
	for _, c := range list {
		turn := ""
		if c.LastTurn != nil {
			turn = c.LastTurn.TurnID + "/" + c.LastTurn.Status + "/" + c.LastTurn.FinishedAt
		}
		b.WriteString(strings.Join([]string{c.Role, c.Mode, c.Cadence, c.Source, c.Refusal, c.NextAllowedAt, turn}, ",") + ";")
		if c.Enforced {
			b.WriteString("e;")
		}
	}
	return b.String()
}

// roleTurnReportRequest is POST /api/contribute/role-turn.
type roleTurnReportRequest struct {
	Role           string `json:"role"`
	TurnID         string `json:"turn_id"`
	Phase          string `json:"phase"`
	Status         string `json:"status"`
	IssuesFiled    int    `json:"issues_filed"`
	IssuesVerified int    `json:"issues_verified"`
}

// roleTurnReportResponse is the answer to a turn report.
type roleTurnReportResponse struct {
	OK bool `json:"ok"`
	// Recorded is false when the report named a turn that is no longer the
	// role's current one; nothing was changed.
	Recorded bool          `json:"recorded"`
	Role     string        `json:"role"`
	Phase    string        `json:"phase"`
	Refusal  string        `json:"refusal,omitempty"`
	Reason   string        `json:"reason,omitempty"`
	Turn     *roleTurnView `json:"turn,omitempty"`
}

// clampRoleTurnIssues bounds a reported issue count.
func clampRoleTurnIssues(n int) int {
	if n < 0 {
		return 0
	}
	if n > roleTurnMaxIssues {
		return roleTurnMaxIssues
	}
	return n
}

// handleContributeRoleTurn serves POST /api/contribute/role-turn: a worker
// reporting that a turn of its role started or finished, and how many issues
// it filed. It applies the same identity and grant gate as producer-allowed.
// The report is accounting: it never grants a turn, and a hive that never
// receives one still paces the role from the moment it allowed the turn.
func (s *Server) handleContributeRoleTurn(w http.ResponseWriter, r *http.Request) {
	var req roleTurnReportRequest
	r.Body = http.MaxBytesReader(w, r.Body, roleTurnReportMaxBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid role-turn JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	rawRole := normalizeAgentRole(req.Role)
	role := rawRole
	if role != "" {
		role = s.sanitizeClankerRole(rawRole)
	}
	phase := strings.ToLower(strings.TrimSpace(req.Phase))
	resp := roleTurnReportResponse{Role: role, Phase: phase}
	username := s.resolveVerifiedContributorIdentity(r)
	if username == "" {
		resp.Refusal = "identity_unknown"
		resp.Reason = "caller identity unknown: sign in or present a GitHub token; refusing"
		writeJSONStatus(w, http.StatusUnauthorized, resp)
		return
	}
	if role == "" || role != rawRole {
		resp.Refusal = taskUnavailableRoleNotPermitted
		resp.Reason = "unknown agent role: refusing"
		writeJSONStatus(w, http.StatusForbidden, resp)
		return
	}
	if allowed, reason, _ := s.localClankerGate(username, role); !allowed {
		resp.Refusal = taskUnavailableRoleNotPermitted
		resp.Reason = reason
		writeJSONStatus(w, http.StatusForbidden, resp)
		return
	}
	now := time.Now().UTC()
	turnID := strings.TrimSpace(req.TurnID)
	switch phase {
	case roleTurnPhaseStarted:
		rec := s.roleTurns().reportStarted(role, turnID, roleTurnTransportOneShot, username, now)
		resp.OK, resp.Recorded, resp.Turn = true, true, roleTurnViewOf(rec)
	case roleTurnPhaseFinished:
		status := strings.TrimSpace(req.Status)
		if len(status) > roleTurnMaxStatusLen {
			status = status[:roleTurnMaxStatusLen]
		}
		rec, recorded := s.roleTurns().reportFinished(role, turnID, status, clampRoleTurnIssues(req.IssuesFiled), clampRoleTurnIssues(req.IssuesVerified), now)
		resp.OK, resp.Recorded = true, recorded
		if recorded {
			resp.Turn = roleTurnViewOf(rec)
		} else {
			resp.Reason = "turn " + turnID + " is not the current turn of role " + role + ": nothing was changed"
		}
	default:
		resp.Reason = "phase must be \"" + roleTurnPhaseStarted + "\" or \"" + roleTurnPhaseFinished + "\""
		writeJSONStatus(w, http.StatusBadRequest, resp)
		return
	}
	jsonResponse(w, resp)
}

package planning

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/config"
)

// This file implements Phase 3 bounded replanning and the eval-loop lane that
// drives it. The pure stall detector lives in stall.go; here we turn a detected
// stall into a bounded, reversible action:
//
//   - under the cap: re-kick the architect to revise the stalled plan, record
//     the replan (replan_count++, last_replan_at=now, replan_fingerprint=<plan>),
//     and audit/alert/notify;
//   - when the previous replan recorded a fingerprint and the plan still hashes
//     the same: escalate at once, because another identical kick cannot produce
//     a different outcome (no new plan, no child state moved);
//   - at the cap: stop replanning and raise a "needs human" escalation. This is
//     the backstop for a plan that keeps changing without converging.
//
// SAFETY (launch-path mutex): this lane runs on the governor eval tick, exactly
// like the existing kick machinery. It NEVER touches agent.Manager's internal
// mutex — it drives the architect only through the Kicker interface (backed by
// the manager's already-lock-safe SendKick, the same call runEvalCycle uses).
// Run takes a context.Context; the caller gates it with Due() so it is a plain
// synchronous call on the tick, adding NO new goroutine.

// architectAgent is the agent name the planner/replanner drives. It matches the
// architect lane used by Phase 1 decomposition.
const architectAgent = "architect"

// Kicker drives an agent out-of-band. The agent manager satisfies it via
// SendKick, which takes the manager lock ITSELF and is called from the governor
// tick — never from the agent-launch path — so no re-entrant lock is possible.
// Keeping this an interface also keeps pkg/planning free of an import cycle and
// unit-testable with a fake.
type Kicker interface {
	// Kick delivers message to the named agent. It must be safe to call from
	// the governor goroutine.
	Kick(agent, message string) error
}

// KickRecorder records that an agent was kicked (for governor kick history /
// cadence accounting). The governor satisfies it via RecordKick.
type KickRecorder interface {
	RecordKick(agent string)
}

// Sink records the replan lane's decisions through the same channels the
// trajectory/budget alerts use (audit log, system alert, notification). The
// dashboard implements it. All methods must be safe to call from the governor
// goroutine, and any may be a no-op if the underlying sink is absent.
type Sink interface {
	Audit(actor, action, detail, agent string)
	Alert(id, severity, message string)
	ClearAlertsExcept(prefix string, keep map[string]struct{})
	Notify(title, message string)
}

// ReplanLaneConfig configures the replan lane.
type ReplanLaneConfig struct {
	// IntervalS is the minimum seconds between lane runs. The governor tick
	// gates on Due(), so this floors the cadence at (but never below) the tick.
	// Zero means DefaultReplanIntervalS.
	IntervalS int
	// Stall tunes the stall detector (threshold + replan cap).
	Stall StallConfig
}

// DefaultReplanIntervalS is the default replan-lane cadence: 30 minutes. Stall
// detection is expensive-ish (it re-kicks agents) and stalls evolve slowly, so
// it runs far less often than the governor tick.
const DefaultReplanIntervalS = 30 * 60

// ReplanAlertPrefix namespaces the lane's dashboard system alerts by epic.
const ReplanAlertPrefix = "plan-stall-"

const replanAlertPrefix = ReplanAlertPrefix

// The lane's decision actions. They are the audit action, the alert key for
// notification de-duplication, and the suffix of the "Plan <action>"
// notification title, so they are stable operator-facing names.
const (
	// replanActionReplan: under the cap, the architect was re-kicked.
	replanActionReplan = "replan"
	// replanActionCap: the replan budget is exhausted.
	replanActionCap = "replan-cap"
	// replanActionNoProgress: the previous replan reproduced the same plan, so
	// the loop escalated without spending the rest of the budget.
	replanActionNoProgress = "replan-no-progress"
)

// ReplanLane runs periodic stall detection + bounded replanning over every bead
// store. It mirrors trajectory.Lane's shape: a Due()-gated, synchronous Run the
// governor tick calls; no goroutine of its own.
type ReplanLane struct {
	stores   map[string]*beads.Store
	kicker   Kicker
	recorder KickRecorder
	sink     Sink
	logger   *slog.Logger
	interval time.Duration
	stallCfg StallConfig
	lastRun  time.Time
	// activeIssueRefs, when known, contains issue-sourced plan refs that were
	// still present in the current work snapshot (for example
	// "gh-owner/repo#123"). Closed/superseded/untracked issues are absent, so
	// their plan-stall banners are not reasserted. Both sets are keyed on the
	// normalised "owner/repo" spelling (issueRefKey/issueRepoKey), because a
	// plan's ref and the enumeration may spell the same repo differently.
	activeIssueRefs      map[string]struct{}
	activeIssueRepos     map[string]struct{}
	activeIssueRefsKnown bool
	// activeIssueOrg qualifies bare repo names ("hive") to "owner/repo".
	activeIssueOrg string
	// notified records, per alert ID, the action whose notification was last
	// sent. The lane reasserts an alert every cycle and its message carries a
	// growing stall duration, so notifying per cycle would page the operator
	// every interval for as long as a plan stays stuck. An entry is dropped as
	// soon as the plan stops being stalled, so a later stall notifies again.
	notified map[string]string
	// alertStalledAt records, per alert ID, the stall duration at the time the
	// current action was first emitted. This freezes the displayed duration so
	// the alert message does not grow on every re-assertion, while still
	// keeping the alert alive via ClearAlertsExcept.
	alertStalledAt map[string]time.Duration
}

// NewReplanLane builds the lane. stores is the same per-agent store map the
// dashboard/governor use. kicker and recorder drive/record the architect
// re-kick; either may be nil (the lane then only detects + accounts + alerts,
// without kicking — useful in tests and safe by construction). sink may be nil
// (decisions are then only logged).
func NewReplanLane(stores map[string]*beads.Store, kicker Kicker, recorder KickRecorder, sink Sink, cfg ReplanLaneConfig, logger *slog.Logger) *ReplanLane {
	intervalS := cfg.IntervalS
	if intervalS <= 0 {
		intervalS = DefaultReplanIntervalS
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &ReplanLane{
		stores:   stores,
		kicker:   kicker,
		recorder: recorder,
		sink:     sink,
		logger:   logger,
		interval: time.Duration(intervalS) * time.Second,
		stallCfg: cfg.Stall,
	}
}

// SetActiveIssueRefs gives the lane the current source-issue snapshot. The
// governor calls this immediately before Run from the same eval tick that
// enumerated GitHub/work-source issues, so stale issue-sourced plans can stop
// reasserting "needs human" banners without adding per-plan GitHub calls.
//
// org is the hive's project org. The enumeration keys repos by the configured
// name, which is bare ("hive") in a single-org hive, while a plan minted from
// the dashboard or a design carries "gh-owner/repo#N"; every repo is
// normalised to "owner/repo" with org so the two spellings match (#24629).
func (l *ReplanLane) SetActiveIssueRefs(refs, coveredRepos map[string]struct{}, org string) {
	if l == nil {
		return
	}
	l.activeIssueRefsKnown = refs != nil && coveredRepos != nil
	if !l.activeIssueRefsKnown {
		l.activeIssueRefs, l.activeIssueRepos, l.activeIssueOrg = nil, nil, ""
		return
	}
	l.activeIssueOrg = org
	l.activeIssueRefs = make(map[string]struct{}, len(refs))
	for ref := range refs {
		if key := issueRefKey(org, ref); key != "" {
			l.activeIssueRefs[key] = struct{}{}
		}
	}
	l.activeIssueRepos = make(map[string]struct{}, len(coveredRepos))
	for repo := range coveredRepos {
		if key := issueRepoKey(org, repo); key != "" {
			l.activeIssueRepos[key] = struct{}{}
		}
	}
}

// Due reports whether enough time has elapsed since the last run for the lane to
// run again at time now. The governor tick gates on this so the lane's cadence
// is independent of, but floored by, the governor interval — exactly like
// trajectory.Lane.Due.
func (l *ReplanLane) Due(now time.Time) bool {
	return l.lastRun.IsZero() || now.Sub(l.lastRun) >= l.interval
}

// Run detects stalled plans across every store once and acts on each, bounded by
// the replan cap. It is synchronous and adds no goroutine; the caller runs it
// from the governor tick after Due() returns true. Returns the number of replans
// performed (for logging/tests).
func (l *ReplanLane) Run(ctx context.Context) int {
	l.lastRun = time.Now()
	now := l.lastRun
	replans := 0
	activeAlerts := make(map[string]struct{})
	for storeName, store := range l.stores {
		snap := SnapshotFromStore(store)
		stalled := DetectStalledPlans(snap, now, l.stallCfg)
		for _, sp := range stalled {
			if ctx.Err() != nil {
				return replans // shutting down; stop cleanly
			}
			if l.issueSourceInactive(sp) {
				l.logger.Info("replan: suppressing stale plan-stall alert for inactive source issue",
					"store", storeName, "epic", sp.EpicID, "ref", sp.EpicExternalRef)
				continue
			}
			activeAlerts[replanAlertPrefix+sp.EpicID] = struct{}{}
			if l.handleStall(store, storeName, sp, now) {
				replans++
			}
		}
	}
	if l.sink != nil {
		l.sink.ClearAlertsExcept(replanAlertPrefix, activeAlerts)
	}
	// Forget notification state for plans that are no longer stalled, so a plan
	// that recovers and stalls again notifies on its next transition.
	for alertID := range l.notified {
		if _, active := activeAlerts[alertID]; !active {
			delete(l.notified, alertID)
		}
	}
	// alertStalledAt is keyed "<alertID>|<action>"; drop entries whose alert is
	// no longer active so frozen durations do not accumulate.
	for key := range l.alertStalledAt {
		alertID := key
		if i := strings.LastIndex(key, "|"); i >= 0 {
			alertID = key[:i]
		}
		if _, active := activeAlerts[alertID]; !active {
			delete(l.alertStalledAt, key)
		}
	}
	return replans
}

func (l *ReplanLane) issueSourceInactive(sp StalledPlan) bool {
	if !l.activeIssueRefsKnown {
		return false
	}
	repo, number := splitIssueRef(sp.EpicExternalRef)
	if repo == "" {
		return false
	}
	repo = issueRepoKey(l.activeIssueOrg, repo)
	if _, covered := l.activeIssueRepos[repo]; !covered {
		return false
	}
	_, ok := l.activeIssueRefs[repo+"#"+number]
	return !ok
}

// splitIssueRef splits an issue ref "gh-<repo>#<num>" into its repo and
// number. Anything else (a work-source or URL ref) yields "", "".
func splitIssueRef(ref string) (repo, number string) {
	trimmed, ok := strings.CutPrefix(ref, externalRefPrefix)
	if !ok {
		return "", ""
	}
	idx := strings.LastIndex(trimmed, "#")
	if idx <= 0 || idx == len(trimmed)-1 {
		return "", ""
	}
	return trimmed[:idx], trimmed[idx+1:]
}

// issueRepoKey is repo as a lower-cased "owner/repo": a bare name is qualified
// with org, and GitHub owner/repo names are case-insensitive.
func issueRepoKey(org, repo string) string {
	return strings.ToLower(config.QualifyRepo(org, repo))
}

// issueRefKey is the normalised "owner/repo#num" key of an issue ref, or ""
// when ref is not an issue ref.
func issueRefKey(org, ref string) string {
	repo, number := splitIssueRef(ref)
	if repo == "" {
		return ""
	}
	return issueRepoKey(org, repo) + "#" + number
}

// handleStall applies the bounded-replan decision to one stalled plan. Returns
// true when a replan was performed (as opposed to a cap escalation or a
// bookkeeping failure).
func (l *ReplanLane) handleStall(store *beads.Store, storeName string, sp StalledPlan, now time.Time) bool {
	alertID := replanAlertPrefix + sp.EpicID

	if sp.CapReached {
		// Cap exhausted - stop replanning, escalate to a human. Reversible: a
		// human can edit the plan and RejectPlan/ApprovePlan to reset the loop;
		// the cap does not touch bead state.
		msg := fmt.Sprintf("plan %q stalled for %s and hit the replan cap (%d) - needs human review",
			sp.EpicTitle, roundDur(sp.StalledFor), l.stallCfg.maxReplans())
		l.emit(alertID, "error", replanActionCap, msg, sp.EpicID)
		l.logger.Warn("audit: plan replan cap reached",
			"store", storeName, "epic", sp.EpicID, "replan_count", sp.ReplanCount, "stalled_for", sp.StalledFor.String())
		return false
	}

	if sp.NoNewState {
		// The previous replan recorded this exact plan fingerprint and nothing
		// has changed since: the architect produced no new plan and no child
		// moved. Burning the rest of the cap on identical kicks cannot change
		// that, so escalate now with the concrete reason instead of hours later.
		// Bead state is untouched, so any real progress (a child moving, a new
		// child, a human re-plan) changes the fingerprint and the loop resumes.
		msg := fmt.Sprintf("plan %q stalled for %s and the last replan produced no new plan or child state (%d unfinished task(s), unchanged) - needs human review",
			sp.EpicTitle, roundDur(sp.StalledFor), len(sp.Remaining))
		l.emit(alertID, "error", replanActionNoProgress, msg, sp.EpicID)
		l.logger.Warn("audit: plan replan produced no new state; escalating",
			"store", storeName, "epic", sp.EpicID, "replan_count", sp.ReplanCount,
			"remaining", len(sp.Remaining), "fingerprint", sp.Fingerprint)
		return false
	}

	// Under the cap - record the replan first (increment count + stamp time) so
	// the accounting is durable even if the kick fails. This is the minimal,
	// reversible mutation: three metadata writes on the epic.
	next := sp.ReplanCount + 1
	if err := store.SetMetadata(sp.EpicID, MetaReplanCount, strconv.Itoa(next)); err != nil {
		l.logger.Warn("replan: bumping replan_count failed", "epic", sp.EpicID, "err", err.Error())
		return false
	}
	if err := store.SetMetadata(sp.EpicID, MetaLastReplanAt, now.UTC().Format(time.RFC3339)); err != nil {
		l.logger.Warn("replan: stamping last_replan_at failed", "epic", sp.EpicID, "err", err.Error())
		// Non-fatal: the count is already bumped; continue to kick + audit.
	}
	// Record what the plan looked like at this replan, so the next detection can
	// tell a replan that produced a new plan from one that reproduced this one.
	// Non-fatal: without it the lane falls back to the count cap.
	if err := store.SetMetadata(sp.EpicID, MetaReplanFingerprint, sp.Fingerprint); err != nil {
		l.logger.Warn("replan: recording plan fingerprint failed", "epic", sp.EpicID, "err", err.Error())
	}

	// Re-kick the architect to revise the stalled plan. This is the safe,
	// minimal first cut: a stateless kick with a "this plan stalled, revise the
	// approach" prompt naming the unfinished children, reusing the existing kick
	// machinery. It does NOT synchronously drive tmux and never touches the
	// manager lock from the launch path — SendKick (behind Kicker) takes its own
	// lock from this governor-tick call, exactly like every other kick.
	if l.kicker != nil {
		if err := l.kicker.Kick(architectAgent, buildReplanPrompt(sp)); err != nil {
			l.logger.Warn("replan: architect kick failed", "epic", sp.EpicID, "err", err.Error())
			// Count is already bumped (avoids thrashing a failing kick); surface
			// the failure but still treat this cycle as a replan attempt.
		} else if l.recorder != nil {
			l.recorder.RecordKick(architectAgent)
		}
	}

	msg := fmt.Sprintf("plan %q stalled for %s with %d unfinished task(s) - re-kicked architect to revise (replan %d/%d)",
		sp.EpicTitle, roundDur(sp.StalledFor), len(sp.Remaining), next, l.stallCfg.maxReplans())
	l.emit(alertID, "warning", replanActionReplan, msg, sp.EpicID)
	l.logger.Info("audit: plan replanned",
		"store", storeName, "epic", sp.EpicID, "replan_count", next, "remaining", len(sp.Remaining))
	return true
}

// emit fans a decision out to audit log, system alert, and notification through
// the sink (if configured). The audit log and the dashboard alert see the
// message with a frozen stall duration (captured at the first emission of the
// action), so the alert message does not grow on every re-assertion. The
// out-of-band notification is sent only when the plan's action changes, so a
// plan that stays stuck does not page the operator once per interval until a
// human looks.
func (l *ReplanLane) emit(alertID, severity, action, message, epicID string) {
	if l.sink == nil {
		return
	}

	// Freeze the stall duration at the first emission of this action.
	// Parse the current message to extract the stall duration, then on
	// subsequent re-assertions of the same action, reuse the frozen duration.
	if l.notified == nil {
		l.notified = make(map[string]string)
		l.alertStalledAt = make(map[string]time.Duration)
	}
	// Key includes action so that changing action (e.g., replan -> replan-cap)
	// starts a new frozen duration.
	freezeKey := alertID + "|" + action
	if l.notified[alertID] == action {
		// Re-asserting the same action: use the frozen stall duration.
		if frozen, ok := l.alertStalledAt[freezeKey]; ok {
			// Replace the growing duration in the message with the frozen one.
			message = freezeStallDuration(message, frozen)
		}
	} else {
		// First emission of this action: record the current stall duration.
		frozen := extractStallDuration(message)
		if frozen > 0 {
			l.alertStalledAt[freezeKey] = frozen
		}
	}

	l.sink.Audit("planning", action, message, architectAgent)
	l.sink.Alert(alertID, severity, message)

	if l.notified[alertID] == action {
		return
	}
	l.notified[alertID] = action
	l.sink.Notify("Plan "+action, message)
	_ = epicID
}

// stallDurationSpan locates the duration token that follows "stalled for " in a
// replan alert message. Durations rendered by roundDur contain no spaces, so
// the token is the first whitespace-delimited field, whatever text follows it
// ("and ...", "with N unfinished task(s)", "- ..."). ok is false when the
// marker or token is missing.
func stallDurationSpan(message string) (start, end int, ok bool) {
	const marker = "stalled for "
	idx := strings.Index(message, marker)
	if idx < 0 {
		return 0, 0, false
	}
	start = idx + len(marker)
	n := strings.IndexAny(message[start:], " \t\n")
	if n < 0 {
		n = len(message) - start
	}
	if n == 0 {
		return 0, 0, false
	}
	return start, start + n, true
}

// extractStallDuration parses the human-readable duration from a replan alert
// message ("stalled for X ..." where X is a duration like "1h30m" or "45s").
// Returns 0 if not found or unparseable.
func extractStallDuration(message string) time.Duration {
	start, end, ok := stallDurationSpan(message)
	if !ok {
		return 0
	}
	dur, err := time.ParseDuration(message[start:end])
	if err != nil {
		return 0
	}
	return dur
}

// freezeStallDuration replaces the growing stall duration in a message with
// a fixed duration. It preserves the rest of the message structure.
func freezeStallDuration(message string, frozen time.Duration) string {
	start, end, ok := stallDurationSpan(message)
	if !ok {
		return message
	}
	return message[:start] + roundDur(frozen).String() + message[end:]
}

// buildReplanPrompt renders the "revise the stalled approach" prompt for the
// architect, naming the unfinished children so it can re-plan the remaining
// work rather than starting over.
func buildReplanPrompt(sp StalledPlan) string {
	msg := "[agent:architect]\n" +
		"A plan you decomposed has STALLED — its sub-tasks have not progressed for " +
		roundDur(sp.StalledFor).String() + ".\n\n" +
		"EPIC: " + sp.EpicTitle + " (" + sp.EpicID + ")\n" +
		"UNFINISHED SUB-TASKS:\n"
	for _, c := range sp.Remaining {
		msg += "  - [" + string(c.Status) + "] " + c.Title + "\n"
	}
	msg += "\nRevise the approach for the UNFINISHED work only: identify the blocker, " +
		"and either break the stuck task(s) down further or propose an alternative path. " +
		"Do NOT re-plan the completed sub-tasks. Output only the revised plan.\n"
	return msg
}

// roundDur rounds a duration to the minute for human-readable messages.
func roundDur(d time.Duration) time.Duration {
	if d < time.Minute {
		return d.Round(time.Second)
	}
	return d.Round(time.Minute)
}

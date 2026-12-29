package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// taskRunLogPath is where terminal task reports are appended when no hub/server
// override is available. A var (not const) so tests point it at a scratch file.
var taskRunLogPath = filepath.Join(defaultContributorsDir, taskRunLogFileName)

// taskRunLogMaxBytes bounds the live file. On overflow the file is rotated to
// a single ".1" predecessor (replacing any previous one), so disk use is
// capped at ~2× this regardless of fleet size or uptime.
const taskRunLogMaxBytes = 10 << 20

var taskRunMu sync.Mutex

// The predefined scenario vocabulary. Closed and stable by design: these
// strings are the ratchet axis, so week-over-week comparison depends on their
// spelling never changing. Extend by adding values; never rename.
const (
	// scenarioVerdictComplete: the agent ended the task with its own
	// HIVE_VERDICT sentinel — the completion contract working as designed.
	scenarioVerdictComplete = "verdict_complete"
	// scenarioIdleComplete: the task completed only because the chrome-idle
	// fallback fired — the sentinel contract is NOT being honored for this
	// backend. This is the primary ratchet metric.
	scenarioIdleComplete = "idle_complete"
	// scenarioHeadlessComplete: completed with no completion_signal on the
	// wire — the headless one-shot path (whose completion IS the exit code),
	// or a relay predating #5376.
	scenarioHeadlessComplete = "headless_complete"
	// scenarioEnvFailure: the client's runtime could not run the work — the
	// broken-backend-integration class the backend smoke exists to catch.
	scenarioEnvFailure = "env_failure"
	// scenarioTaskFailure: the work was attempted and failed on its merits.
	scenarioTaskFailure = "task_failure"
	// scenarioUnspecifiedFailure: a failure with no usable kind (older relay,
	// or an unrecognized value).
	scenarioUnspecifiedFailure = "unspecified_failure"
	// scenarioAbandonedHandback: the relay asked for new work while still
	// holding a task (contribute_ws.go's `ready` path). No terminal report ever
	// arrived, so before #7317 this produced no record at all — which is why a
	// session that handed eleven tasks back in a row showed one row here.
	scenarioAbandonedHandback = "abandoned_handback"
	// scenarioAbandonedDisconnect: the socket dropped while a task was held and
	// no live connection re-adopted it. Same invisibility as above.
	scenarioAbandonedDisconnect = "abandoned_disconnect"
	// scenarioAbandonedRelease: the relay handed the task back explicitly
	// (task_release), or its pause outlived the hive's maximum hold
	// (hivecommons/hive#24537). A release, not a failure of the work.
	scenarioAbandonedRelease = "abandoned_release"
	// scenarioAbandonedOther: defensive backstop for an abandonment cause this
	// file does not know. Unreachable from the two call sites today; here so an
	// unrecognized cause is visible as itself rather than silently filed as one
	// of the two above.
	scenarioAbandonedOther = "abandoned_other"
)

// Terminal outcomes. "completed" and "failed" are the two terminal REPORTS a
// relay can send; "abandoned" is the hub's own observation that a held task
// ended without either (#7317). Kept distinct rather than folded into "failed"
// because #4260 established that a dropped socket is not a failure of the work
// — booking it as one is what turned three dropped sockets into a quarantine of
// an issue nobody had failed. The run log inherits that distinction so
// run-stats can count abandonments without inflating the failure rate the
// backend ratchet reads.
const (
	outcomeCompleted = "completed"
	outcomeFailed    = "failed"
	outcomeAbandoned = "abandoned"
	outcomeBlocked   = "blocked" // fix-pr: GitHub refused the relay's push
)

// Why a held task ended without a terminal report. Hub-OBSERVED, never client
// reported — which is what separates these from FailureKind, whose values are
// self-reported and advisory.
const (
	// abandonCauseHandback: a `ready` arrived while the task was still held.
	abandonCauseHandback = "handback"
	// abandonCauseDisconnect: the read loop ended with the task still held.
	abandonCauseDisconnect = "disconnect"
	// abandonCauseRelease: a task_release arrived, or a pause passed
	// contribute.pause_max_hold_s (hivecommons/hive#24537).
	abandonCauseRelease = "release"
)

// RunTokenUsage is the per-role token usage a relay reported for one run
// (hivecommons/hive#22331, storage side): total tokens the executor, the
// prewalk planner and the advisor each consumed. A nil RunTokenUsage means
// the relay reported nothing, which is unknown, never a measured zero; a
// non-nil zero value is a real report of zero tokens.
type RunTokenUsage struct {
	Executor int64 `json:"executor,omitempty"`
	Prewalk  int64 `json:"prewalk,omitempty"`
	Advisor  int64 `json:"advisor,omitempty"`
}

// Total is the run's token total across every role.
func (u RunTokenUsage) Total() int64 { return u.Executor + u.Prewalk + u.Advisor }

// RunModelUsage is one model a relay's own session records show a run used
// (hivecommons/hive#25038): the model name, how many assistant turns ran on
// it, the output tokens those turns recorded, and how many of the turns were
// a subagent's. The run's Model stays the main-thread model; these rows only
// say what else worked on the task.
type RunModelUsage struct {
	Model string `json:"model"`
	Turns int    `json:"turns"`
	// Tokens is the output tokens the model's turns recorded, omitted when
	// the transcript carried none.
	Tokens int64 `json:"tokens,omitempty"`
	// SubagentTurns is how many of Turns ran in a subagent transcript,
	// omitted when none did (the main thread's own turns).
	SubagentTurns int `json:"subagent_turns,omitempty"`
}

// TaskRunRecord is one terminal task report, flattened to the fields an
// operator aggregates on. All enum-ish fields hold hub-NORMALIZED values
// (normalizeCompletionSignal, NormalizeTaskFailureKind,
// normalizeCompletionVerdict) — client free text never lands here except the
// bounded failure reason, which the fleet view already displays as-is.
type TaskRunRecord struct {
	TS      string `json:"ts"`
	TaskID  string `json:"task_id"`
	TaskGen uint64 `json:"task_gen,omitempty"`
	// Kind is "fix-pr" on a rework record (hivecommons/hive#24302), written
	// to the separate rework log (fix_task_run_log.go), never to this one;
	// empty on a primary issue run. FixPush says whether that rework run
	// pushed a fix ("pushed", "not_pushed", empty when unknown) and FixPRs
	// names the PRs it was sent to fix (owner/repo#N). FixPushChecked marks
	// that the hub confirmed the push state against GitHub when the run ended
	// (#25017); only checked records enter the rework factor, so the relay's
	// self-report alone is never charged. False on records written before the
	// field existed.
	Kind           string `json:"kind,omitempty"`
	FixPush        string `json:"fix_push,omitempty"`
	FixPushChecked bool   `json:"fix_push_checked,omitempty"`
	// reworkExcused is set by the rankings on their own copy of a rework run
	// that pushed nothing where no fix was missed
	// (excuseReworkWithNothingToFix). It is never stored.
	reworkExcused bool
	FixPRs        []string `json:"fix_prs,omitempty"`
	// FixLentPush marks a rework run the hive lent a push key
	// (hivecommons/hive#25022).
	FixLentPush bool `json:"fix_lent_push,omitempty"`
	// FixPRAuthors is the author login of each PR in FixPRs, parallel by
	// index (hivecommons/hive#24967): since the fix queue became a shared
	// pool (#24702), a relay reworks other people's PRs as well as its own,
	// and the contributor run history says whose PR each rework run was for.
	// An empty entry means that PR's author is unknown; the whole field is
	// omitted on records written before it existed or where no PR had a
	// known author, and those render as before. FixPRRerouteFrom is the
	// reroute source per PR (contribute_reroute.go), set when an operator
	// rerouted another author's PR to this contributor.
	FixPRAuthors     []string `json:"pr_authors,omitempty"`
	FixPRRerouteFrom []string `json:"pr_rerouted_from,omitempty"`
	Repo             string   `json:"repo,omitempty"`
	Number           int      `json:"number,omitempty"`
	// RepeatOfferCount is the number of earlier logged runs for the same issue.
	// Zero means this log has not seen the issue offered before.
	RepeatOfferCount int    `json:"repeat_offer_count,omitempty"`
	Username         string `json:"username"`
	Backend          string `json:"backend"`
	Provider         string `json:"provider,omitempty"`
	Model            string `json:"model,omitempty"`
	Effort           string `json:"effort,omitempty"`
	// EffortSource is the provenance of Effort (hivecommons/hive#22390,
	// hub child #22397): explicit_override, observed, inferred_default or
	// unknown. Empty on records written before the field existed; readers
	// treat that (and any unrecognized value) as unknown, and a "default"
	// effort with no source as legacy - never an observed value (#22398).
	EffortSource string `json:"effort_source,omitempty"`
	// ModelSource / ResolvedModel are the provenance of Model and, for a
	// router_alias, the upstream model the CLI recorded (hivecommons/hive#23359).
	// Empty on records written before the fields existed; resolved_model is
	// kept only for router_alias. ResolvedModelStatus is why the relay's
	// LiteLLM lookup did not resolve the alias (hivecommons/hive#25034);
	// empty on records written before the field existed.
	ModelSource         string `json:"model_source,omitempty"`
	ResolvedModel       string `json:"resolved_model,omitempty"`
	ResolvedModelSource string `json:"resolved_model_source,omitempty"`
	ResolvedModelStatus string `json:"resolved_model_status,omitempty"`
	// ModelsUsed is every model the relay's own session records show the run
	// used, subagent turns included (hivecommons/hive#25038): main thread and
	// subagents, each with its turn count. Model stays the main model; nil on
	// records written before the field existed or by relays that report no
	// breakdown, which reads as unknown, never as "one model only".
	ModelsUsed []RunModelUsage `json:"models_used,omitempty"`
	// AdvisorModel / AdvisorEffort: the second model that reviewed the work
	// and its effort (hivecommons/hive#7760), when the relay reported one.
	AdvisorModel  string `json:"advisor_model,omitempty"`
	AdvisorEffort string `json:"advisor_effort,omitempty"`
	// ModelVersion is the provider-reported model version the CLI's own
	// transcript exposed (hivecommons/hive#22346), e.g. the 20250929 in
	// claude-sonnet-4-5-20250929. Informational only: rows are never split
	// by version. Empty when the relay reported none; never guessed.
	ModelVersion string `json:"model_version,omitempty"`
	// DifficultyLevel / DifficultyModel are the difficulty the relay rated
	// the task at and the model its map chose for that level
	// (hivecommons/hive#27901). Informational only: they say why a run used
	// its model. Empty on records written before the field existed or by
	// relays that do not route by difficulty; never guessed.
	DifficultyLevel string `json:"difficulty_level,omitempty"`
	DifficultyModel string `json:"difficulty_model,omitempty"`
	// HarnessName, HarnessVersion, HiveVersion, and IssueQuality record the
	// contributor CLI harness name/version, hub hive version, and the
	// coarse issue-specification grade ("code_given", "specified", "partial",
	// "bare") at claim time (#24046).
	HarnessName    string `json:"harness_name,omitempty"`
	HarnessVersion string `json:"harness_version,omitempty"`
	HiveVersion    string `json:"hive_version,omitempty"`
	IssueQuality   string `json:"issue_quality,omitempty"`
	// RunConfig is the versioned configuration the task ran under
	// (hivecommons/hive#21931): executor, prewalk and advisor, each with its
	// own state and effort, plus which roles were observed doing work. Nil on
	// records written before it existed; read those through
	// EffectiveRunConfig, which reports them as legacy/unknown.
	RunConfig *RunConfig `json:"run_config,omitempty"`
	// Usage is the per-role token usage the relay reported on its terminal
	// frame (hivecommons/hive#22331, #22349): executor, prewalk and advisor
	// token counts, bounded and normalized at parse time. Nil on records
	// written before the field existed or by relays that report none, which
	// reads as unknown - never as zeros.
	Usage *RunUsage `json:"usage,omitempty"`
	Role  string    `json:"role,omitempty"`
	// Outcome is "completed", "failed" (which terminal message arrived) or
	// "abandoned" (none did — see the outcome constants).
	Outcome string `json:"outcome"`
	// AbandonCause is set only when Outcome is "abandoned": "handback" or
	// "disconnect". Hub-observed; it is what deriveScenario keys on, so the
	// scenario never has to be parsed back out of Reason's free text.
	AbandonCause     string `json:"abandon_cause,omitempty"`
	CompletionSignal string `json:"completion_signal,omitempty"`
	// HeadSHA is the head the relay reported pushing (normalized to lower-case
	// hex), on a head_pushed completion. Empty when the relay reported none.
	HeadSHA string `json:"head_sha,omitempty"`
	// ReleaseReason is the relay's closed reason for releasing the claim:
	// head_pushed (CI/review take over) or no_head (nothing was pushed, the
	// item is released back to the queue). Empty on older records.
	ReleaseReason       string `json:"release_reason,omitempty"`
	Verdict             string `json:"verdict,omitempty"`
	VerdictReason       string `json:"verdict_reason,omitempty"`
	NeedsDecisionLabel  string `json:"needs_decision_label,omitempty"`
	VerdictReasonKind   string `json:"verdict_reason_kind,omitempty"`
	VerdictTargetBranch string `json:"verdict_target_branch,omitempty"`
	VerdictDisposition  string `json:"verdict_disposition,omitempty"`
	FailureKind         string `json:"failure_kind,omitempty"`
	// FailureReason is the closed reason code refining an "environment"
	// FailureKind (#22321, part of #22313): which environment failed. Stored
	// already-normalized (NormalizeTaskFailureReason); empty on records
	// written before the field existed or by relays that send none.
	FailureReason string  `json:"failure_reason,omitempty"`
	Reason        string  `json:"reason,omitempty"`
	Permanent     bool    `json:"permanent,omitempty"`
	DurationS     float64 `json:"duration_s,omitempty"`
	// ReportedPRURL is the relay-reported PR before server-side verification.
	// PRURL remains the verified URL used by older consumers.
	ReportedPRURL string `json:"reported_pr_url,omitempty"`
	PRURL         string `json:"pr_url,omitempty"`
	PRVerified    bool   `json:"pr_verified,omitempty"`
	// PRVerifyReason explains why ReportedPRURL did or did not verify.
	PRVerifyReason string `json:"pr_verify_reason,omitempty"`
	// TokenUsage is the per-role token usage the relay reported for the run
	// (hivecommons/hive#22331, storage side): total tokens for the executor,
	// prewalk planner and advisor. Nil when the relay reported none, which
	// is unknown, never a measured zero.
	TokenUsage *RunTokenUsage `json:"token_usage,omitempty"`
	Scenario   string         `json:"scenario"`
	// NoResult marks a completed run that produced nothing: no verified PR,
	// no no_work_needed-family verdict, from a relay that said how it
	// decided (hivecommons/hive#24003). It is set by appendTaskRun when
	// isEvidenceLessCompletion holds for a "completed" outcome — the same
	// test the scheduler and the done count already apply — so the
	// Contributor History card can show "no result" instead of a green
	// COMPLETED. Outcome itself stays "completed": consumers key on it.
	NoResult bool `json:"no_result,omitempty"`
	// Session mirrors TaskID for now: the correlation key reserved by
	// github.InvocationMeta.Session, so a PR trailer can one day join back to
	// this record without a format change.
	Session string `json:"session,omitempty"`
	// PaneTail is the last few lines of the agent's terminal pane as the relay
	// last reported them, captured at the moment this record was written
	// (#7317 item 3). It is set only for "failed" and "abandoned" outcomes and
	// for completed runs with NoResult (#24003) — the runs an operator has to
	// diagnose — so a clean completion (whose evidence is its PR or verdict)
	// costs the log nothing extra.
	//
	// Bounded and token-redacted at write time by boundPaneTail: pane text is
	// whatever the agent printed, so it can carry a credential it happened to
	// echo, and the relay is under no obligation about its length. It is the
	// only field on this record that is withheld from an anonymous reader —
	// handleContributeRuns strips it unless the viewer is owner/read-write
	// (paneTailViewer), which is the gate #7317 asked for.
	PaneTail []string `json:"pane_tail,omitempty"`
}

// Bounds on a stored pane tail. The relay sends TMUX_TAIL_LINES (15) lines per
// report; the line cap is above that so a future relay that sends more is not
// silently clipped to today's number, and the per-line cap keeps a runaway
// single line (a minified blob, a progress bar redrawn without newlines) from
// dominating the 10 MB log the file rotates on.
const (
	maxPaneTailLines    = 30
	maxPaneTailLineRune = 400
)

// boundPaneTail returns a stored copy of a relay-reported pane tail: the LAST
// maxPaneTailLines lines (the end of the pane is where the failure is), each
// token-redacted and truncated to maxPaneTailLineRune runes. Nil in, nil out,
// so the JSON field is omitted rather than written as an empty array.
func boundPaneTail(lines []string) []string {
	if len(lines) == 0 {
		return nil
	}
	if len(lines) > maxPaneTailLines {
		lines = lines[len(lines)-maxPaneTailLines:]
	}
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = redactTokens(line)
		if r := []rune(line); len(r) > maxPaneTailLineRune {
			line = string(r[:maxPaneTailLineRune]) + "… (truncated)"
		}
		out = append(out, line)
	}
	return out
}

// deriveScenario maps a run's normalized fields onto the closed scenario
// vocabulary above. Pure; table-tested.
func deriveScenario(outcome, completionSignal, failureKind, abandonCause string) string {
	if outcome == outcomeAbandoned {
		switch abandonCause {
		case abandonCauseHandback:
			return scenarioAbandonedHandback
		case abandonCauseDisconnect:
			return scenarioAbandonedDisconnect
		case abandonCauseRelease:
			return scenarioAbandonedRelease
		default:
			return scenarioAbandonedOther
		}
	}
	if outcome == outcomeBlocked {
		return ""
	}
	if outcome == outcomeCompleted {
		switch completionSignal {
		case completionSignalVerdict:
			return scenarioVerdictComplete
		case completionSignalChromeIdle:
			return scenarioIdleComplete
		default:
			return scenarioHeadlessComplete
		}
	}
	switch failureKind {
	case TaskFailureKindEnvironment:
		return scenarioEnvFailure
	case TaskFailureKindTask:
		return scenarioTaskFailure
	default:
		return scenarioUnspecifiedFailure
	}
}

// maxRecordedRunDuration is the longest duration_s the hub will write. No
// real run comes near it: a lease lapses after leaseTTL without progress and
// the relay's absolute task deadline defaults to four hours. A longer span can
// only come from a bad start stamp (a clock that jumped, or a restored lease
// written by a host whose clock was wrong), and an invented number is worse
// than none for the per-backend duration stats readTaskRunStats builds.
const maxRecordedRunDuration = 7 * 24 * time.Hour

// runDurationSeconds is a run's wall-clock duration from its original
// assignment to now, for TaskRunRecord.DurationS. ok is false when the start
// is unknown (zero), later than now, or further back than
// maxRecordedRunDuration: the caller then leaves duration_s off the record
// (omitempty) rather than write a negative or absurd figure.
func runDurationSeconds(start, now time.Time) (float64, bool) {
	if start.IsZero() {
		return 0, false
	}
	d := now.Sub(start)
	if d < 0 || d > maxRecordedRunDuration {
		return 0, false
	}
	return d.Seconds(), true
}

// runStartLocked is the run log's duration anchor for c's current task: the
// lease's original assignment time for a task adopted on the resume path
// (zero when that lease did not record it), otherwise the fresh assignment's
// taskAssignedAt. The caller holds c.mu.
func (c *ContributorConnection) runStartLocked() time.Time {
	if c.adoptedOnResume {
		return c.resumedAssignedAt
	}
	return c.taskAssignedAt
}

// clearResumeAnchorLocked forgets a resumed task's duration anchor. Called
// wherever taskAssignedAt is set for a fresh assignment or cleared with the
// task. The caller holds c.mu.
func (c *ContributorConnection) clearResumeAnchorLocked() {
	c.adoptedOnResume = false
	c.resumedAssignedAt = time.Time{}
}

// isNoResultRun reports whether a run is a completion with nothing behind it
// (hivecommons/hive#24003): outcome "completed" and isEvidenceLessCompletion.
// The task_complete handler uses it to decide whether to keep the pane, and
// appendTaskRun to set TaskRunRecord.NoResult, so the two never disagree.
func isNoResultRun(outcome, prURL, verdict, signal string) bool {
	return outcome == outcomeCompleted && isEvidenceLessCompletion(prURL, verdict, signal)
}

// appendTaskRun stamps, classifies, and appends one record. Best-effort by
// contract: every failure path logs and returns — a task must never fail (or
// block its read loop meaningfully) on telemetry.
func (h *ContributeWSHub) appendTaskRun(rec TaskRunRecord) {
	now := time.Now().UTC()
	rec.TS = now.Format(time.RFC3339)
	// #7838: a terminal row for a task lets a disconnect booking still inside
	// its grace window stand down.
	if rec.Outcome == outcomeCompleted || rec.Outcome == outcomeFailed {
		h.noteTaskFinished(rec.TaskID, now)
	}
	rec.Scenario = deriveScenario(rec.Outcome, rec.CompletionSignal, rec.FailureKind, rec.AbandonCause)
	rec.NoResult = isNoResultRun(rec.Outcome, rec.PRURL, rec.Verdict, rec.CompletionSignal)
	if rec.Session == "" {
		rec.Session = rec.TaskID
	}
	// Client-controlled free text gets the SAME boundary treatment the live
	// fleet snapshot applies (#7334). Both of these are strings the relay
	// chose: Reason is copied verbatim off task_failed, VerdictReason off
	// task_complete with nothing but a TrimSpace. contribute_ws.go redacts and
	// bounds Reason at its read boundary precisely because "it is an error
	// string the relay chose, so it can carry a token it happened to print" —
	// and CLIs printing credentials in auth errors is common enough that
	// redactTokens exists at all.
	//
	// This log bypassed that. It is served on a PUBLIC, unauthenticated path
	// (handleContributeRuns), it OUT-LIVES the connection the fleet view is
	// scoped to, and it is readable per-username over a window up to a year —
	// so an unredacted token here is strictly worse than one in the live view,
	// not equivalent.
	//
	// Applied at WRITE time rather than read time, deliberately: the on-disk
	// log is also read by operators, backups and the rotated .1 file, none of
	// which pass through a handler. Redacting on the way out would leave the
	// secret at rest. Truncation is part of the same boundary — a registered
	// relay must not be able to bloat records that every anonymous reader
	// then downloads.
	rec.Reason = truncateFailureReason(redactTokens(rec.Reason))
	rec.VerdictReason = truncateFailureReason(redactTokens(rec.VerdictReason))
	data, err := json.Marshal(rec)
	if err != nil {
		if h != nil && h.logger != nil {
			h.logger.Warn("[contribute-ws] task-run record marshal failed", "error", err)
		}
		return
	}

	h.writeTaskRunLine(h.taskRunLogPath(), data, "task-run log")
}

// taskRunBackendStats is the per-backend aggregate served by
// /api/contribute/run-stats. Aggregates only — no usernames, matching the
// public read-only posture of the other /api/contribute* GETs.
type taskRunBackendStats struct {
	Backend   string `json:"backend"`
	Total     int    `json:"total"`
	Completed int    `json:"completed"`
	Failed    int    `json:"failed"`
	// Abandoned counts runs that ended with no terminal report (#7317). Its own
	// bucket rather than part of Failed: these rows are NEW to the log, and
	// folding them into Failed would have moved every backend's failure rate on
	// the day they started being written, for no change in behaviour.
	Abandoned int `json:"abandoned"`
	// NoResult counts completed runs with TaskRunRecord.NoResult set
	// (hivecommons/hive#24003). They are still counted in Completed; this is
	// the subset of them that produced nothing.
	NoResult  int            `json:"no_result"`
	Scenarios map[string]int `json:"scenarios"`
	// ChromeIdleShare is idle_complete / completed — the sentinel
	// non-compliance rate, the number to ratchet toward zero.
	ChromeIdleShare float64 `json:"chrome_idle_share"`
	DurationP50S    float64 `json:"duration_p50_s,omitempty"`
	DurationP95S    float64 `json:"duration_p95_s,omitempty"`
}

// readTaskRunStats aggregates the live log (rotated history is deliberately
// excluded — the endpoint answers "recently", the files answer "ever") over
// the trailing window. window <= 0 means everything in the file.
func readTaskRunStats(path string, window time.Duration) ([]taskRunBackendStats, int, error) {
	taskRunMu.Lock()
	data, err := os.ReadFile(path)
	taskRunMu.Unlock()
	if err != nil {
		if os.IsNotExist(err) {
			return []taskRunBackendStats{}, 0, nil
		}
		return nil, 0, err
	}
	cutoff := ""
	if window > 0 {
		cutoff = time.Now().UTC().Add(-window).Format(time.RFC3339)
	}
	byBackend := map[string]*taskRunBackendStats{}
	durations := map[string][]float64{}
	total := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec TaskRunRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue // a torn tail line must not poison the aggregate
		}
		if rec.Outcome == outcomeBlocked {
			continue
		}
		if cutoff != "" && rec.TS < cutoff { // RFC3339 is lexically sortable
			continue
		}
		total++
		b := rec.Backend
		if b == "" {
			b = "unknown"
		}
		st := byBackend[b]
		if st == nil {
			st = &taskRunBackendStats{Backend: b, Scenarios: map[string]int{}}
			byBackend[b] = st
		}
		st.Total++
		st.Scenarios[rec.Scenario]++
		switch rec.Outcome {
		case outcomeCompleted:
			st.Completed++
			if rec.NoResult {
				st.NoResult++
			}
		case outcomeAbandoned:
			st.Abandoned++
		default:
			st.Failed++
		}
		// Abandonment durations are deliberately NOT in the percentile pool.
		// They measure how long the hub waited for a report that never came —
		// on the session that prompted #7317 that was 26 minutes of relay
		// pane-stall timeout, which would have dragged the backend's p50 up
		// without anything about its real run times having changed. The
		// per-run endpoint surfaces them individually, where the number means
		// what an operator reading it thinks it means.
		if rec.DurationS > 0 && rec.Outcome != outcomeAbandoned {
			durations[b] = append(durations[b], rec.DurationS)
		}
	}
	out := make([]taskRunBackendStats, 0, len(byBackend))
	for b, st := range byBackend {
		if st.Completed > 0 {
			st.ChromeIdleShare = float64(st.Scenarios[scenarioIdleComplete]) / float64(st.Completed)
		}
		if ds := durations[b]; len(ds) > 0 {
			sort.Float64s(ds)
			st.DurationP50S = ds[len(ds)/2]
			st.DurationP95S = ds[(len(ds)*95)/100]
		}
		out = append(out, *st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Backend < out[j].Backend })
	return out, total, nil
}

// handleContributeRunStats serves GET /api/contribute/run-stats: per-backend
// scenario counts, completion-signal compliance, and duration percentiles over
// a trailing window (?days=N, default 7, 0 = everything in the live log).
// Public read-only like the sibling /api/contribute* GETs — aggregates only,
// no usernames, no reasons, no tokens.
func (s *Server) handleContributeRunStats(w http.ResponseWriter, r *http.Request) {
	days := 7
	if v := r.URL.Query().Get("days"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 365 {
			days = n
		}
	}
	path := s.taskRunLogPathOrDefault()
	stats, total, err := readTaskRunStats(path, time.Duration(days)*24*time.Hour)
	if err != nil {
		http.Error(w, "task-run log unreadable", http.StatusInternalServerError)
		return
	}
	recs, err := readTaskRunRecordsSince(path, taskRunWindowCutoff(time.Duration(days)*24*time.Hour))
	if err != nil {
		http.Error(w, "task-run log unreadable", http.StatusInternalServerError)
		return
	}
	models := wallStatsList(aggregateWallStatsBy(recs, taskRunModelKey))
	if runStatsGroupCanonical(r) {
		models = groupWallModelStatsByCanonical(models)
	}
	jsonResponse(w, map[string]any{
		"window_days": days,
		"total":       total,
		"backends":    stats,
		"models":      models,
		// models is the model-only rollup; configurations splits the same
		// runs by run configuration, each run in exactly one row (#21933).
		"model_rollup":   runStatsModelRollup,
		"configurations": aggregateWallConfigStats(recs),
	})
}

// taskRunsMaxLimit bounds one /api/contribute/runs response. The live log is
// capped at taskRunLogMaxBytes, so an unbounded read is already bounded — this
// bounds the RESPONSE, which is what an operator's browser has to render.
const taskRunsMaxLimit = 500

// readTaskRunsForUser returns one user's issue runs from the live issue log.
func readTaskRunsForUser(path, username string, window time.Duration, limit int) ([]TaskRunRecord, error) {
	return readUserRunLogs(username, window, limit, path)
}

// readUserRunLogs returns one user's runs across the given live logs, newest
// first, at most limit of them.
//
// Same live-log-only scope as readTaskRunStats (the endpoint answers
// "recently", the files answer "ever") and the same torn-line tolerance: a
// half-written tail line is skipped, never fatal, because this endpoint is
// most useful exactly while a contributor is actively writing to the log.
//
// The username match is exact and case-insensitive: GitHub logins are
// case-preserving but case-insensitive, and an operator pasting a login from
// the activity rail should not get an empty answer over capitalization.
func readUserRunLogs(username string, window time.Duration, limit int, paths ...string) ([]TaskRunRecord, error) {
	cutoff := ""
	if window > 0 {
		cutoff = time.Now().UTC().Add(-window).Format(time.RFC3339)
	}
	want := strings.TrimSpace(username)
	out := []TaskRunRecord{}
	for _, path := range paths {
		taskRunMu.Lock()
		data, err := os.ReadFile(path)
		taskRunMu.Unlock()
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for line := range bytes.SplitSeq(data, []byte("\n")) {
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			var rec TaskRunRecord
			if err := json.Unmarshal(line, &rec); err != nil {
				continue
			}
			if cutoff != "" && rec.TS < cutoff { // RFC3339 is lexically sortable
				continue
			}
			if want != "" && !strings.EqualFold(rec.Username, want) {
				continue
			}
			out = append(out, rec)
		}
	}
	// Newest first: an operator opening this is asking "what just happened",
	// and the answer is at the end of an append-only file.
	sort.SliceStable(out, func(i, j int) bool { return out[i].TS > out[j].TS })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	for i := range out {
		rc := out[i].EffectiveRunConfig()
		// #21933: name every role and effort without decoding the identity.
		rc.Summary = rc.Label()
		out[i].RunConfig = &rc
	}
	return out, nil
}

// readRecentRunCredits counts one contributor's credited completions and
// verified-PR completions in the live run log at or after since (#22187). The
// predicates mirror the cumulative profile counters exactly: a completed run
// counts toward TasksCompleted unless isEvidenceLessCompletion, and toward
// TasksWithPR only when its PR was verified. That is what lets the "Your
// contribution" 24h figures be reconstructed from durable, timestamped records
// when the hourly rings lost buckets (restarts before baselines were persisted).
//
// covers reports whether the log actually reaches back to since: the file must
// exist, and either it was never rotated (it holds the whole history) or its
// oldest record is not newer than since. A log that does not cover the window
// can only under-count, so callers must not present its numbers as a full day.
func readRecentRunCredits(path, username string, since time.Time) (done, prs int, covers bool) {
	want := strings.ToLower(strings.TrimSpace(username))
	if want == "" {
		return 0, 0, false
	}
	taskRunMu.Lock()
	data, err := os.ReadFile(path)
	_, rotErr := os.Stat(path + ".1")
	taskRunMu.Unlock()
	if err != nil {
		return 0, 0, false
	}
	cutoff := since.UTC().Format(time.RFC3339)
	covers = os.IsNotExist(rotErr)
	first := true
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec TaskRunRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		if first {
			first = false
			if rec.TS != "" && rec.TS <= cutoff {
				covers = true
			}
		}
		if rec.TS < cutoff || rec.Outcome != outcomeCompleted || strings.ToLower(rec.Username) != want {
			continue
		}
		if !isEvidenceLessCompletion(rec.PRURL, rec.Verdict, rec.CompletionSignal) {
			done++
		}
		if rec.PRVerified && rec.PRURL != "" {
			prs++
		}
	}
	return done, prs, covers
}

func countPriorTaskRunsForIssue(path, repo string, number int) int {
	if strings.TrimSpace(repo) == "" || number <= 0 {
		return 0
	}
	taskRunMu.Lock()
	data, err := os.ReadFile(path)
	taskRunMu.Unlock()
	if err != nil {
		return 0
	}
	count := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec TaskRunRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		if rec.Number == number && strings.EqualFold(rec.Repo, repo) {
			count++
		}
	}
	return count
}

// handleContributeRuns serves GET /api/contribute/runs?username=<u>&days=N&limit=N:
// the combined per-contributor history of issue and rework runs.
//
// Public read-only like the sibling /api/contribute* GETs: contributor names
// and live failure reasons are already public, and #7317 keeps that context
// available after disconnect. Both log writers redact and bound reason and
// verdict_reason before storage so durable history does not weaken that
// boundary (#7334). The handler strips pane_tail unless the viewer can read
// terminal output.
func (s *Server) handleContributeRuns(w http.ResponseWriter, r *http.Request) {
	username := strings.TrimSpace(r.URL.Query().Get("username"))
	days := 7
	if v := r.URL.Query().Get("days"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 365 {
			days = n
		}
	}
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= taskRunsMaxLimit {
			limit = n
		}
	}
	path := s.contributeHub.taskRunLogPath()
	runs, err := readUserRunLogs(username, time.Duration(days)*24*time.Hour, limit, path, fixTaskRunLogPathBeside(path))
	if err != nil {
		http.Error(w, "task-run log unreadable", http.StatusInternalServerError)
		return
	}
	// #7317 item 3: pane output is the one field on a record that an anonymous
	// reader does not get. Stripped here, at the boundary, rather than never
	// written — the record is the durable copy, and the operator it exists for
	// is exactly the owner/read-write viewer paneTailViewer admits. The flag
	// lets the page say "sign in to see pane output" instead of showing nothing.
	paneVisible := s.paneTailViewer(r)
	if !paneVisible {
		for i := range runs {
			runs[i].PaneTail = nil
		}
	}
	jsonResponse(w, map[string]any{
		"username":          username,
		"window_days":       days,
		"limit":             limit,
		"returned":          len(runs),
		"runs":              runs,
		"pane_tail_visible": paneVisible,
	})
}

const taskRunLogFileName = "task_runs.jsonl"

func (h *ContributeWSHub) taskRunLogPath() string {
	if h != nil && h.taskRunLogFile != "" {
		return h.taskRunLogFile
	}
	return taskRunLogPath
}

// taskRunLogPathOrDefault resolves the run log this Server's hub writes to:
// the hub's own path when there is a hub, else the contributors dir.
func (s *Server) taskRunLogPathOrDefault() string {
	if s != nil && s.contributeHub != nil {
		return s.contributeHub.taskRunLogPath()
	}
	if s != nil {
		return filepath.Join(s.contributorsDirOrDefault(), taskRunLogFileName)
	}
	return taskRunLogPath
}

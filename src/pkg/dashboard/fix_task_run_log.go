package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Rework (fix-pr) run records (hivecommons/hive#24302).
//
// A fix-pr task is not a primary issue run: one dispatch can cover several
// PRs, a finished attempt proves neither CI nor merge, and a failed attempt is
// requeued (#23828). So its record never enters the task-run log used by the
// scheduler, the wall and the done counts. Contributor run history and model
// rankings read the separate rework log alongside the primary one. In the
// rankings, rework that pushed nothing counts against the model the way a
// primary run that gave up does.

const (
	// fixTaskRunLogFileName is the rework run log, beside the task-run log.
	fixTaskRunLogFileName = "fix-task-runs.jsonl"
	// fixPushPushed / fixPushNone are TaskRunRecord.FixPush on a fix-pr
	// record. Empty is unknown: the relay sent no evidence either way (the
	// parallel and preempt fix paths report only their exit), or the failure
	// was not the model's (unspecified kind).
	fixPushPushed  = "pushed"
	fixPushNone    = "not_pushed"
	fixPushRefused = "refused" // a permission denial, outside the model's push rate
	// fixPushUnknown is how an activity entry spells a record's empty
	// FixPush, so that it differs from an older hub's entry, which has no
	// push result at all (hivecommons/hive#28095).
	fixPushUnknown = "unknown"
)

// isFixTaskRun reports whether rec is a rework (fix-pr) record rather than a
// primary issue run.
func isFixTaskRun(rec TaskRunRecord) bool {
	return rec.Kind == taskKindFixPR
}

// fixTaskRunLogPathBeside is the rework log in the directory of the task-run
// log at taskRunPath, so a hub or test that moves one moves both.
func fixTaskRunLogPathBeside(taskRunPath string) string {
	return filepath.Join(filepath.Dir(taskRunPath), fixTaskRunLogFileName)
}

func (h *ContributeWSHub) fixTaskRunLogPath() string {
	return fixTaskRunLogPathBeside(h.taskRunLogPath())
}

// readEffectiveModelRunsWithRework is readEffectiveModelRuns plus the rework
// records in the same window, appended after the primary runs. rotated
// describes the primary log only: coverage is about primary history.
func readEffectiveModelRunsWithRework(path string, window time.Duration) ([]TaskRunRecord, bool, error) {
	runs, rotated, err := readEffectiveModelRuns(path, window)
	if err != nil {
		return runs, rotated, err
	}
	fixes, _, ferr := readEffectiveModelRuns(fixTaskRunLogPathBeside(path), window)
	if ferr != nil {
		return runs, rotated, nil
	}
	for _, rec := range fixes {
		// Only records this log writes; anything else in the file is not
		// a rework run and is never scored as one.
		if isFixTaskRun(rec) {
			runs = append(runs, rec)
		}
	}
	return runs, rotated, nil
}

// primaryTaskRuns returns runs without the rework records, for readers whose
// counts are about primary runs only. It returns runs itself when there are
// none to drop.
func primaryTaskRuns(runs []TaskRunRecord) []TaskRunRecord {
	n := 0
	for _, rec := range runs {
		if isFixTaskRun(rec) {
			n++
		}
	}
	if n == 0 {
		return runs
	}
	out := make([]TaskRunRecord, 0, len(runs)-n)
	for _, rec := range runs {
		if !isFixTaskRun(rec) {
			out = append(out, rec)
		}
	}
	return out
}

// fixRunPushState reads whether a completed fix-pr task pushed a fix from its
// terminal frame. A PR URL naming one of the task's PRs is a push: the relay
// keeps a fix task's target PR only when its head moved during the task
// (prAttributionEvidence). With no such URL, a relay that said how it decided
// the task was over (verdict or idle chrome) also looked for one and found
// none, so nothing was pushed. Otherwise the frame says nothing: unknown.
//
// This is the fallback, not the source: since #25017 the hub asks GitHub
// itself when the run ends (fixPushFromGitHub) and keeps this value only
// when GitHub gave no clear answer, so the run history still shows
// something. It only moves an advisory ranking factor (#24302); merge and
// review gates never read it.
func fixRunPushState(prs []WSFixPR, prURL, signal string) string {
	if repo, num := parsePRURL(prURL); repo != "" {
		for _, pr := range prs {
			if pr.Number == num && strings.EqualFold(strings.TrimSpace(pr.Repo), repo) {
				return fixPushPushed
			}
		}
	}
	switch normalizeCompletionSignal(signal) {
	case completionSignalChromeIdle, completionSignalVerdict:
		return fixPushNone
	}
	return ""
}

// fixFailedPushState is the push state of a failed fix-pr task: a failure on
// the task's merits pushed nothing; an environment failure is kept out of the
// model's numbers by the reader, and an unclassified one stays unknown, the
// same way primary runs leave unspecified failures uncharged (#22323).
func fixFailedPushState(failureKind string) string {
	if NormalizeTaskFailureKind(failureKind) == TaskFailureKindTask {
		return fixPushNone
	}
	return ""
}

// fixRunResult is what a fix-pr task's terminal frame says about the run.
// PushChecked marks that Push was confirmed against GitHub
// (fixPushFromGitHub, #25017), not only self-reported by the relay.
type fixRunResult struct {
	Outcome          string
	Push             string
	PushChecked      bool
	CompletionSignal string
	HeadSHA          string
	ReleaseReason    string
	FailureKind      string
	FailureReason    string
	Reason           string
	ModelVersion     string
	// DifficultyLevel / DifficultyModel: the difficulty the relay rated the
	// task at and the model its map chose (hivecommons/hive#27901).
	DifficultyLevel string
	DifficultyModel string
	// LentPush: the hive lent this run a push key (hivecommons/hive#25022).
	LentPush bool
	// Failed: the relay reported the task failed. Outcome cannot say so when
	// the push was refused, which records outcomeBlocked for a completed and
	// a failed task alike.
	Failed bool
}

// fixAttemptActivity snapshots what the Live activity row of an ended fix-pr
// task says about the connection, and returns the function that books the row
// from the task's settled rework record (hivecommons/hive#28095). Duration,
// push result and reason come from that record, so the row and the run history
// agree. A finished attempt that pushed carries no reason, like a shipped run.
func (h *ContributeWSHub) fixAttemptActivity(c *ContributorConnection, failed bool) func(TaskRunRecord) {
	c.mu.Lock()
	adv := c.advisor()
	c.mu.Unlock()
	return func(rec TaskRunRecord) {
		action, reason, push := activityFixAttemptFinished, rec.Reason, rec.FixPush
		if failed {
			action = activityFixAttemptFailed
		} else if push == fixPushPushed {
			reason = ""
		}
		if push == "" {
			push = fixPushUnknown
		}
		desc := fmt.Sprintf("%s %s (task %s)", taskKindFixPR, strings.Join(rec.FixPRs, ", "), rec.TaskID)
		h.addActivityEntryVerdict(reason, "", "", push, int(rec.DurationS), rec.Username, action, rec.Role, rec.Backend, rec.Model, rec.Effort, rec.EffortSource, desc, adv)
	}
}

// recordFixTaskRun appends one rework record for fix-pr task taskID, run by
// c over prs, and books its Live activity row. Best-effort, like
// appendTaskRun.
func (h *ContributeWSHub) recordFixTaskRun(c *ContributorConnection, taskID string, prs []WSFixPR, dispatchedAt time.Time, res fixRunResult) {
	if rec, ok := h.fixTaskRunRecord(c, taskID, prs, dispatchedAt, res); ok {
		h.appendFixTaskRun(rec)
		h.fixAttemptActivity(c, res.Failed)(rec)
	}
}

// recordFixTaskRunAfterPushCheck is recordFixTaskRun with the push state
// taken from GitHub (fixPushFromGitHub, #25017). The record is snapshotted
// now, while the connection still describes the run; the GitHub reads and
// the append run on their own goroutine so a slow GitHub never stalls the
// contributor's frame handling. The Live activity row waits with the record,
// so it is written once, with the push result. settle maps GitHub's answer to
// the push state to record. Close waits on fixPushChecks, as do tests.
func (h *ContributeWSHub) recordFixTaskRunAfterPushCheck(c *ContributorConnection, login, taskID string, prs []WSFixPR, dispatchedAt time.Time, res fixRunResult, settle func(push string, checked bool) (string, bool)) {
	rec, ok := h.fixTaskRunRecord(c, taskID, prs, dispatchedAt, res)
	if !ok {
		return
	}
	bookActivity := h.fixAttemptActivity(c, res.Failed)
	h.fixPushChecks.Add(1)
	go func() {
		defer h.fixPushChecks.Done()
		rec.FixPush, rec.FixPushChecked = settle(h.fixPushFromGitHub(context.Background(), login, prs, dispatchedAt))
		h.appendFixTaskRun(rec)
		bookActivity(rec)
	}()
}

// fixTaskRunRecord builds the rework record recordFixTaskRun appends.
func (h *ContributeWSHub) fixTaskRunRecord(c *ContributorConnection, taskID string, prs []WSFixPR, dispatchedAt time.Time, res fixRunResult) (TaskRunRecord, bool) {
	if h == nil || c == nil || c.profile == nil {
		return TaskRunRecord{}, false
	}
	harnessVersion := contributorHarnessVersion(c)
	c.mu.Lock()
	rec := TaskRunRecord{
		TaskID:              taskID,
		Kind:                taskKindFixPR,
		Username:            c.profile.GitHubUsername,
		Backend:             c.cliBackend,
		Model:               c.model,
		Effort:              c.reasoningEffort,
		EffortSource:        c.reasoningEffortSource,
		ModelSource:         c.modelSource,
		ResolvedModel:       c.resolvedModel,
		ResolvedModelSource: c.resolvedModelSource,
		ResolvedModelStatus: c.resolvedModelStatus,
		ModelsUsed:          c.modelsUsed,
		AdvisorModel:        c.advisorModel,
		AdvisorEffort:       c.advisorEffort,
		RunConfig:           h.runConfigLocked(c, taskID, res.Outcome == outcomeCompleted),
		Role:                c.role,
		HarnessName:         c.cliBackend,
		HarnessVersion:      harnessVersion,
	}
	c.mu.Unlock()
	if rec.Backend == "pi" {
		rec.Provider, _, _ = strings.Cut(rec.Model, "/")
	}
	rec.Outcome = res.Outcome
	rec.FixPush = res.Push
	rec.FixPushChecked = res.PushChecked
	rec.FixLentPush = res.LentPush
	rec.CompletionSignal = normalizeCompletionSignal(res.CompletionSignal)
	rec.HeadSHA = normalizeReportedHeadSHA(res.HeadSHA)
	rec.ReleaseReason = normalizeReleaseReason(res.ReleaseReason)
	if res.Outcome == outcomeFailed {
		rec.FailureKind = NormalizeTaskFailureKind(res.FailureKind)
		rec.FailureReason = NormalizeTaskFailureReason(res.FailureReason)
	}
	rec.Reason = res.Reason
	rec.ModelVersion = strings.TrimSpace(res.ModelVersion)
	rec.DifficultyLevel = strings.TrimSpace(res.DifficultyLevel)
	rec.DifficultyModel = strings.TrimSpace(res.DifficultyModel)
	rec.HiveVersion = taskRunHiveVersion()
	for _, pr := range prs {
		rec.FixPRs = append(rec.FixPRs, fixPRRef(pr.Repo, pr.Number))
	}
	// #24967: whose PR each rework was for, parallel to FixPRs. Omitted when
	// no PR has a known author, so older readers and older records see no
	// change.
	rec.FixPRAuthors = fixPRFieldPerPR(prs, func(pr WSFixPR) string { return pr.Author })
	rec.FixPRRerouteFrom = fixPRFieldPerPR(prs, func(pr WSFixPR) string { return pr.RerouteFrom })
	if len(prs) > 0 {
		rec.Repo, rec.Number = prs[0].Repo, prs[0].Number
	}
	if d, ok := runDurationSeconds(dispatchedAt, time.Now()); ok {
		rec.DurationS = d
	}
	return rec, true
}

func fixPRRef(repo string, number int) string {
	return strings.TrimSpace(repo) + "#" + strconv.Itoa(number)
}

// fixPRFieldPerPR reads one per-PR field of a fix-pr task's PRs as a slice
// parallel to the FixPRs refs: the value of PR i sits at index i, empty when
// that PR has none. Nil when no PR has a value, so a record where nothing is
// known omits the field entirely (hivecommons/hive#24967).
func fixPRFieldPerPR(prs []WSFixPR, get func(WSFixPR) string) []string {
	known := false
	for _, pr := range prs {
		if strings.TrimSpace(get(pr)) != "" {
			known = true
			break
		}
	}
	if !known {
		return nil
	}
	out := make([]string, len(prs))
	for i, pr := range prs {
		out[i] = strings.TrimSpace(get(pr))
	}
	return out
}

// appendFixTaskRun stamps and appends one rework record to the rework log,
// with the same redaction, bounds and rotation as appendTaskRun.
func (h *ContributeWSHub) appendFixTaskRun(rec TaskRunRecord) {
	rec.TS = time.Now().UTC().Format(time.RFC3339)
	rec.Kind = taskKindFixPR
	rec.Scenario = deriveScenario(rec.Outcome, rec.CompletionSignal, rec.FailureKind, rec.AbandonCause)
	if rec.Session == "" {
		rec.Session = rec.TaskID
	}
	rec.Reason = truncateFailureReason(redactTokens(rec.Reason))
	rec.VerdictReason = truncateFailureReason(redactTokens(rec.VerdictReason))
	data, err := json.Marshal(rec)
	if err != nil {
		if h.logger != nil {
			h.logger.Warn("[contribute-ws] fix-task run record marshal failed", "error", err)
		}
		return
	}
	h.writeTaskRunLine(h.fixTaskRunLogPath(), data, "fix-task run log")
	h.auditFixPushed(rec)
}

// writeTaskRunLine appends one JSON line to the run log at path, rotating it
// to a single ".1" predecessor first when it has reached taskRunLogMaxBytes.
// what names the log in warnings.
func (h *ContributeWSHub) writeTaskRunLine(path string, data []byte, what string) {
	taskRunMu.Lock()
	defer taskRunMu.Unlock()
	warn := func(msg string, err error) {
		if h != nil && h.logger != nil {
			h.logger.Warn("[contribute-ws] "+what+" "+msg, "error", err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		warn("directory creation failed", err)
		return
	}
	if st, err := os.Stat(path); err == nil && st.Size() >= taskRunLogMaxBytes {
		_ = os.Rename(path, path+".1") // replaces any previous .1: bounded at 2 files
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		warn("open failed", err)
		return
	}
	defer f.Close()
	if _, err := f.Write(append(data, '\n')); err != nil {
		warn("write failed", err)
	}
}

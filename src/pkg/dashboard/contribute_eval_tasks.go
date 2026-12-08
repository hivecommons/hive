package dashboard

// Receive side of the eval family (hivecommons/hive#22336, family #22316).
//
// Dispatch is v6's eval_assign protocol (#22369, contribute_select.go and
// contribute_eval.go): selectTaskOrEval offers queue entries and the hub
// holds NO currentTask, lease or credential for an eval run. This file is
// the half v6 lacks: the relay-to-hub eval_result path, plus the guards
// that keep a task_complete or task_failed naming an eval entry out of the
// production settlement paths.
//
// Standing rules every path here enforces:
//
//   - A result is validated against the queue: the reporting configuration
//     must be one the entry was actually offered to, and only once.
//   - RecordResult retires the entry in v6's queue when it has collected
//     its wanted configurations, so the queue stays the dispatch authority.
//   - No GitHub side effects: an eval frame never claims, labels or
//     comments anywhere, and no credential is minted or delivered for it.
//   - Separate store: results go to eval-runs.jsonl, never task_runs.jsonl,
//     so eval traffic can never enter a production score.
import (
	"strings"
	"time"
)

// evalQueueEntryFor resolves the queue entry an inbound frame names: the
// eval id it carries (EvalID, or TaskID, because an eval_assign stamps the
// entry id into TaskID). Retired entries still match, so a late frame for a
// finished eval is never booked as production work. Nil when the frame
// names no eval.
func (h *ContributeWSHub) evalQueueEntryFor(ids ...string) *EvalQueueEntry {
	if h == nil {
		return nil
	}
	want := map[string]bool{}
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			want[strings.ToLower(id)] = true
		}
	}
	if len(want) == 0 {
		return nil
	}
	for _, e := range h.evalQueueStore().List() {
		if want[strings.ToLower(e.EvalID)] {
			entry := e
			return &entry
		}
	}
	return nil
}

// heldProductionTask reports the connection's current task when the frame
// names it, so an eval guard never swallows a frame for real held work.
func (s *wsSession) heldProductionTask(msg WSMessage) *WSTaskAssign {
	if s.contributor == nil {
		return nil
	}
	s.contributor.mu.Lock()
	defer s.contributor.mu.Unlock()
	task := s.contributor.currentTask
	if task == nil {
		return nil
	}
	if msg.TaskID != "" && task.TaskID != msg.TaskID {
		return nil
	}
	return task
}

// handleEvalResult accepts the relay's eval_result frame (#22336). The
// reporting configuration must be one the queue entry was offered to; the
// result retires the entry in v6's queue (RecordResult) and is stored ONLY
// in the eval log. The task-run log, run stats and every production
// aggregate are untouched, and no task slot exists to free: an eval_assign
// never claimed one.
func (s *wsSession) handleEvalResult(msg WSMessage) {
	h := s.h
	if s.contributor == nil {
		return
	}
	entry := h.evalQueueEntryFor(msg.EvalID, msg.TaskID)
	if entry == nil {
		h.logger.Warn("[contribute-eval] eval_result names no queued eval",
			"username", identityOf(s.contributor), "eval", msg.EvalID, "task", msg.TaskID)
		h.recordDecision(decisionUsername(s.contributor), decisionRefused, msg.TaskID, "", 0,
			"eval_result does not match any queued eval entry")
		return
	}
	configuration := evalConfigurationKey(s.contributor)
	queued, err := h.evalQueueStore().RecordResult(entry.EvalID, configuration, time.Now())
	if err != nil {
		h.logger.Warn("[contribute-eval] eval_result refused by the queue",
			"username", identityOf(s.contributor), "eval", entry.EvalID, "error", err)
		h.recordDecision(decisionUsername(s.contributor), decisionRefused, msg.TaskID, "", 0,
			"eval_result refused: "+truncateFailureReason(err.Error()))
		return
	}
	s.contributor.mu.Lock()
	runConfig := h.runConfigLocked(s.contributor, msg.TaskID, msg.Result == "" || msg.Result == evalOutcomeCompleted)
	s.contributor.mu.Unlock()
	rec := EvalRunRecord{
		EvalID:    queued.EvalID,
		TaskID:    msg.TaskID,
		Repo:      queued.Repo,
		Number:    queued.Number,
		BaseSHA:   queued.BaseSHA,
		Username:  contributorUsername(s.contributor),
		Backend:   s.contributor.cliBackend,
		Model:     msg.Model,
		Effort:    msg.ReasoningEffort,
		RunConfig: runConfig,
		Diff:      msg.Diff,
		Tests:     msg.EvalTests,
		DurationS: msg.EvalDurationS,
		Usage:     msg.EvalUsage,
		Violation: msg.EvalViolation,
		Outcome:   evalOutcomeCompleted,
		Reason:    msg.Reason,
	}
	if msg.Result == evalOutcomeFailed || msg.EvalViolation {
		rec.Outcome = evalOutcomeFailed
	}
	h.appendEvalRun(rec)
	h.logger.Info("[contribute-eval] eval result stored",
		"username", identityOf(s.contributor), "eval", queued.EvalID,
		"configuration", configuration,
		"outcome", rec.Outcome, "violation", rec.Violation,
		"duration_s", rec.DurationS)
}

// rejectEvalTaskComplete refuses a task_complete naming an eval entry
// (#22336): an eval run reported through task_complete, above all one
// carrying a PR URL, broke the sandbox contract, and the completion must
// not be booked as production work. Returns true when the frame was an
// eval completion that this call fully handled (the caller must not
// continue down the production path).
func (s *wsSession) rejectEvalTaskComplete(msg WSMessage) bool {
	h := s.h
	if s.contributor == nil {
		return false
	}
	// A frame for work the connection actually holds is production's.
	if s.heldProductionTask(msg) != nil {
		return false
	}
	entry := h.evalQueueEntryFor(msg.EvalID, msg.TaskID)
	if entry == nil {
		return false
	}
	violation := strings.TrimSpace(msg.PRURL) != ""
	reason := "eval task reported through task_complete instead of eval_result"
	if violation {
		reason = "eval task reported a PR URL (" + truncateFailureReason(msg.PRURL) + "): sandbox policy violation"
	}
	h.logger.Warn("[contribute-eval] eval task_complete refused",
		"username", identityOf(s.contributor), "task", msg.TaskID,
		"pr_url", msg.PRURL, "violation", violation)
	h.recordDecision(decisionUsername(s.contributor), decisionRefused, msg.TaskID, "", 0,
		"eval policy violation: "+reason)
	s.contributor.mu.Lock()
	runConfig := h.runConfigLocked(s.contributor, msg.TaskID, false)
	s.contributor.mu.Unlock()
	h.appendEvalRun(EvalRunRecord{
		EvalID:    entry.EvalID,
		TaskID:    msg.TaskID,
		Repo:      entry.Repo,
		Number:    entry.Number,
		BaseSHA:   entry.BaseSHA,
		Username:  contributorUsername(s.contributor),
		Backend:   s.contributor.cliBackend,
		Model:     msg.Model,
		Effort:    msg.ReasoningEffort,
		RunConfig: runConfig,
		Outcome:   evalOutcomeFailed,
		Violation: violation,
		Reason:    reason,
	})
	return true
}

// handleEvalTaskFailed routes a task_failed naming an eval entry into the
// eval log (#22316): the run is over, but it must never write a
// TaskRunRecord or book a production failure cooldown. Returns true when
// handled.
func (s *wsSession) handleEvalTaskFailed(msg WSMessage) bool {
	h := s.h
	if s.contributor == nil {
		return false
	}
	// A frame for work the connection actually holds is production's.
	if s.heldProductionTask(msg) != nil {
		return false
	}
	entry := h.evalQueueEntryFor(msg.EvalID, msg.TaskID)
	if entry == nil {
		return false
	}
	s.contributor.mu.Lock()
	runConfig := h.runConfigLocked(s.contributor, msg.TaskID, false)
	s.contributor.mu.Unlock()
	h.appendEvalRun(EvalRunRecord{
		EvalID:    entry.EvalID,
		TaskID:    msg.TaskID,
		Repo:      entry.Repo,
		Number:    entry.Number,
		BaseSHA:   entry.BaseSHA,
		Username:  contributorUsername(s.contributor),
		Backend:   s.contributor.cliBackend,
		Model:     msg.Model,
		Effort:    msg.ReasoningEffort,
		RunConfig: runConfig,
		Outcome:   evalOutcomeFailed,
		Reason:    msg.Reason,
	})
	h.logger.Info("[contribute-eval] eval task failed",
		"username", identityOf(s.contributor), "eval", entry.EvalID,
		"reason", truncateFailureReason(msg.Reason))
	return true
}

package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Eval result store (hivecommons/hive#22336, family #22316).
//
// Eval runs - sandboxed same-issue runs used for head-to-head model
// comparison - are stored in a SEPARATE append-only JSONL log, never in the
// task-run log. That separation is the family's central safety property:
// every existing reader of task_runs.jsonl (run-stats, the effective-models
// aggregation, the wall) stays correct without changes, and eval traffic
// can never enter a production score. A hive decision recorded on #22336:
// a separate log instead of a flag on TaskRunRecord, because it is the
// simplest way to guarantee the production score stays clean.

// evalRunLogFileName is the eval result log, written beside the task-run log
// in the contributors directory.
const evalRunLogFileName = "eval-runs.jsonl"

// evalRunLogPath is where eval results are appended when no hub/server
// override is available. A var (not const) so tests point it at a scratch
// file.
var evalRunLogPath = filepath.Join(defaultContributorsDir, evalRunLogFileName)

// evalRunLogMaxBytes bounds the live eval log, mirroring the task-run log's
// rotation: on overflow the file rotates to a single ".1" predecessor, so
// disk use is capped at ~2x this regardless of fleet size or uptime.
const evalRunLogMaxBytes = 10 << 20

// evalDiffMaxBytes bounds the diff an eval_result may store. The diff is
// comparison data (file sets and changed lines), not work product: a diff
// larger than this is truncated with a marker, and the similarity scoring
// reads the file-set from the diff headers it still contains. The cap also
// bounds what a registered relay can push into an operator-readable log.
const evalDiffMaxBytes = 256 << 10

// evalDiffTruncationMarker is appended when a diff is cut by the cap, so a
// reader can tell a truncated diff from a small one.
const evalDiffTruncationMarker = "\n… (eval diff truncated at 256 KiB)"

// evalRunMu guards the eval log's append path.
var evalRunMu sync.Mutex

// EvalRunRecord is one eval result, as stored in eval-runs.jsonl. It carries
// everything the scoring and rating passes need: the eval entry it belongs
// to, the configuration that produced it, the bounded diff, the test report
// and the usage. It is deliberately NOT a TaskRunRecord and never becomes
// one: eval rows answer "which configuration did better on the same task",
// production rows answer "which models ship".
type EvalRunRecord struct {
	TS      string `json:"ts"`
	EvalID  string `json:"eval_id"`
	TaskID  string `json:"task_id"`
	Repo    string `json:"repo,omitempty"`
	Number  int    `json:"number,omitempty"`
	BaseSHA string `json:"base_sha,omitempty"`
	// Username is the contributor whose relay ran the eval. Recorded so an
	// operator can see who spent the tokens; never used as a rating key.
	Username string `json:"username"`
	Backend  string `json:"backend,omitempty"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
	// RunConfig is the versioned configuration identity, captured from the
	// connection at report time exactly as production run records do, so eval
	// rows and production rows key configurations identically (#22354).
	RunConfig *RunConfig `json:"run_config,omitempty"`
	// Diff is the bounded, token-redacted patch of the sandboxed run.
	Diff string `json:"diff,omitempty"`
	// Tests is the relay-reported test outcome on the patched tree. Nil when
	// the relay could not run tests.
	Tests *EvalTestReport `json:"tests,omitempty"`
	// DurationS is the eval run's wall-clock duration.
	DurationS float64 `json:"duration_s,omitempty"`
	// Usage is the per-role token usage, when the relay measured it.
	Usage map[string]*EvalRoleUsage `json:"usage,omitempty"`
	// Violation marks a run that broke the eval sandbox contract. Stored for
	// the operator; excluded from pairwise scoring and ratings.
	Violation bool `json:"violation,omitempty"`
	// Outcome is "completed" or "failed" - whether the sandboxed agent run
	// itself finished. A failed run (agent error, environment) is stored with
	// whatever partial evidence arrived and loses every pairwise comparison
	// against a completed one.
	Outcome string `json:"outcome"`
	// Reason is the bounded failure reason on a failed run.
	Reason string `json:"reason,omitempty"`
}

// evalRunOutcomes. An eval_result reports completed; a relay that fails the
// eval run reports it through the same frame with Outcome failed (the
// ordinary task_failed path would write a TaskRunRecord, which eval must
// never do).
const (
	evalOutcomeCompleted = "completed"
	evalOutcomeFailed    = "failed"
)

// boundEvalDiff returns the stored copy of a relay-reported eval diff:
// token-redacted (an agent's diff can echo a credential it printed) and
// byte-capped with a truncation marker. Truncation is on bytes but never
// splits a line: the file-set scoring parses diff headers, so a cut
// mid-header would corrupt the parse rather than merely lose data.
func boundEvalDiff(diff string) string {
	diff = redactTokens(diff)
	if len(diff) <= evalDiffMaxBytes {
		return diff
	}
	cut := diff[:evalDiffMaxBytes]
	if idx := strings.LastIndexByte(cut, '\n'); idx > 0 {
		cut = cut[:idx]
	}
	return cut + evalDiffTruncationMarker
}

// appendEvalRun stamps, bounds, and appends one eval record. Best-effort by
// contract, like appendTaskRun: an eval task must never fail (or block its
// read loop) on telemetry. The record is bounded here, at the write
// boundary, for the same reason the task-run log bounds its free text: the
// log outlives the connection and is readable by operators.
func (h *ContributeWSHub) appendEvalRun(rec EvalRunRecord) {
	now := time.Now().UTC()
	rec.TS = now.Format(time.RFC3339)
	rec.Diff = boundEvalDiff(rec.Diff)
	rec.Reason = truncateFailureReason(redactTokens(rec.Reason))
	if rec.Outcome == "" {
		rec.Outcome = evalOutcomeCompleted
	}
	if rec.RunConfig != nil {
		rc := *rec.RunConfig
		rc.Summary = ""
		rec.RunConfig = &rc
	}
	data, err := json.Marshal(rec)
	if err != nil {
		if h != nil && h.logger != nil {
			h.logger.Warn("[contribute-eval] eval-run record marshal failed", "error", err)
		}
		return
	}
	evalRunMu.Lock()
	defer evalRunMu.Unlock()
	path := h.evalRunLogPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		if h != nil && h.logger != nil {
			h.logger.Warn("[contribute-eval] eval-run log directory creation failed", "error", err)
		}
		return
	}
	if st, err := os.Stat(path); err == nil && st.Size() >= evalRunLogMaxBytes {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		if h != nil && h.logger != nil {
			h.logger.Warn("[contribute-eval] eval-run log open failed", "error", err)
		}
		return
	}
	defer f.Close()
	if _, err := f.Write(append(data, '\n')); err != nil && h != nil && h.logger != nil {
		h.logger.Warn("[contribute-eval] eval-run log write failed", "error", err)
	}
}

// evalRunLogPathFor resolves the eval log path the same way the task-run log
// does: the hub's configured file, else the package default. A nil hub (a
// standalone server) reads the default.
func (h *ContributeWSHub) evalRunLogPath() string {
	if h != nil && h.evalRunLogFile != "" {
		return h.evalRunLogFile
	}
	return evalRunLogPath
}

// readEvalRuns reads the live eval log (rotated history deliberately
// excluded, matching the task-run log's readers). Torn tail lines are
// skipped, never fatal. window <= 0 means everything in the live file.
func readEvalRuns(path string, window time.Duration) ([]EvalRunRecord, error) {
	evalRunMu.Lock()
	data, err := os.ReadFile(path)
	evalRunMu.Unlock()
	if err != nil {
		if os.IsNotExist(err) {
			return []EvalRunRecord{}, nil
		}
		return nil, err
	}
	cutoff := ""
	if window > 0 {
		cutoff = time.Now().UTC().Add(-window).Format(time.RFC3339)
	}
	out := []EvalRunRecord{}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec EvalRunRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		if cutoff != "" && rec.TS < cutoff { // RFC3339 is lexically sortable
			continue
		}
		out = append(out, rec)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].TS < out[j].TS })
	return out, nil
}


// evalDayStart returns the start of the current UTC day - the eval budget's
// window boundary. UTC (not local) so a relay and a hub in different
// timezones agree on when the counter resets.
func evalDayStart(now time.Time) time.Time {
	u := now.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

// evalDayKey renders a UTC day for day-keyed counters (the judge's daily
// cap); the lexicographically comparable counterpart of evalDayStart.
func evalDayKey(t time.Time) string {
	return t.UTC().Format("2006-01-02")
}

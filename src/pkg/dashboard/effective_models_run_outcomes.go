package dashboard

import (
	"fmt"
	"strings"
)

// Run outcome split behind the model rankings (hivecommons/hive#24302).
//
// A completed run with no verified PR used to be one bucket, "shipped
// nothing", charged against the model. Most of those runs did the right
// thing: found the issue already done, handed it to a person, or stopped on
// something outside the repository. Only a run that reached no conclusion
// (verdict idle, none, or a PR that did not verify) gave up, and only that
// one is charged. A wrong_base run is not: the prompt asks for that verdict
// when the dispatched base is wrong, so it is reported on its own label.
// Rework (fix-pr) runs, which used to be left out altogether, are counted
// too, and one that pushed nothing is charged like a run that gave up.

// effectiveRunOutcomeSplit is the per-row count of completed no-PR runs by
// what they concluded, and of rework runs by whether they pushed.
// NothingToShipRuns (the only charged runs: those that gave up) sits beside it on the row.
type effectiveRunOutcomeSplit struct {
	// NoWorkNeededRuns found nothing to do (verdict no_work_needed).
	NoWorkNeededRuns int `json:"no_work_needed_runs"`
	// NeedsDecisionRuns asked a person (verdict needs_decision).
	NeedsDecisionRuns int `json:"needs_decision_runs"`
	// BlockedRuns could not proceed for a reason outside the model: a
	// blocked verdict (external dependency), or one the hub demoted to idle
	// because its reason was the contributor's own tooling (push refused,
	// token scope, credentials; contribute_blocked_tooling.go).
	BlockedRuns int `json:"blocked_runs"`
	// WrongBaseRuns named another branch than the one dispatched (verdict
	// wrong_base). The prompt asks for this verdict when the dispatched base is
	// wrong, so it is not charged and is not counted in NothingToShipRuns.
	WrongBaseRuns int `json:"wrong_base_runs"`
	// ReworkRuns are the rework (fix-pr) runs, environment failures left
	// out; ReworkPushedRuns pushed a fix, ReworkNoPushRuns pushed nothing
	// where the next rework run of the PR did push one. The rest (ReworkRuns
	// - pushed - no push) did not say, or had nothing shown to fix, and are
	// not charged.
	ReworkRuns       int `json:"rework_runs"`
	ReworkPushedRuns int `json:"rework_pushed_runs"`
	ReworkNoPushRuns int `json:"rework_no_push_runs"`
}

// The classes of a completed run with no verified PR.
const (
	noPRRunGaveUp        = "gave_up"
	noPRRunNoWorkNeeded  = "no_work_needed"
	noPRRunNeedsDecision = "needs_decision"
	noPRRunBlocked       = "blocked"
	noPRRunWrongBase     = "wrong_base"
)

// effectiveNoPRRunClass classifies a completed run with no verified PR by its
// verdict. noPRRunGaveUp counts against the model (see
// effectiveNoPRRunCharged); the rest are not the model's fault.
func effectiveNoPRRunClass(rec TaskRunRecord) string {
	switch strings.TrimSpace(rec.Verdict) {
	case completionVerdictNoWorkNeeded:
		return noPRRunNoWorkNeeded
	case completionVerdictNeedsDecision:
		return noPRRunNeedsDecision
	case completionVerdictBlocked:
		return noPRRunBlocked
	case completionVerdictWrongBase:
		return noPRRunWrongBase
	case completionVerdictIdle:
		// The hub demotes a blocked verdict whose reason is the
		// contributor's own tooling to idle so the issue is re-offered;
		// that block is the setup's, not the model's.
		if isBlockedVerdictToolingFailure(rec.VerdictReason) {
			return noPRRunBlocked
		}
	}
	return noPRRunGaveUp
}

// effectiveNoPRRunCharged reports whether a no-PR run class counts against the
// model, in NothingToShipRuns and its rate, score and verdict factor.
func effectiveNoPRRunCharged(class string) bool {
	return class == noPRRunGaveUp
}

// addRework counts one rework record (not an environment failure).
// ReworkRuns always grows; the pushed and no-push counts grow only for a
// record whose push state the hub confirmed against GitHub
// (reworkPushKnown, #25017), so the relay's self-report alone is never
// charged.
func (st *effectiveRunStats) addRework(rec TaskRunRecord) {
	st.ReworkRuns++
	if !reworkPushKnown(rec) {
		return
	}
	switch rec.FixPush {
	case fixPushPushed:
		st.ReworkPushedRuns++
	case fixPushNone:
		st.ReworkNoPushRuns++
	}
}

// reworkPushKnown reports whether a rework record's push state was confirmed
// against GitHub when the run ended (fix_push_checked, #25017), so it enters
// the rework factor's denominator. A record the relay alone reported — every
// record written before the check existed — does not. Nor does a run
// excuseReworkWithNothingToFix marked.
func reworkPushKnown(rec TaskRunRecord) bool {
	return rec.FixPushChecked && !rec.reworkExcused && (rec.FixPush == fixPushPushed || rec.FixPush == fixPushNone)
}

// prModelSummaryRunSplit renders a row's runs as the split behind its
// verdict, e.g. "of 40 runs: 25 opened a PR, 5 found nothing to do, 3 asked
// a person, 7 gave up; 6 rework runs pushed nothing". It is lower case: the
// caller capitalises it only when it starts the sentence. Zero categories are
// left out; "" when there is nothing to say.
func prModelSummaryRunSplit(c prModelSummaryCounts) string {
	var parts []string
	add := func(n int, what string) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, what))
		}
	}
	add(c.verified, "opened a PR")
	add(c.noWork, "found nothing to do")
	add(c.decision, "asked a person")
	add(c.wrongBase, "named another branch")
	add(c.blocked, "were blocked")
	add(c.empty, "gave up")
	add(c.failed, "failed")
	out := ""
	if c.runs > 0 && len(parts) > 0 {
		out = fmt.Sprintf("of %s: %s", prModelSummaryPlural(c.runs, "run", "runs"), strings.Join(parts, ", "))
	}
	if c.reworkNoPush > 0 {
		rework := prModelSummaryPlural(c.reworkNoPush, "rework run", "rework runs") + " pushed nothing"
		if out == "" {
			return rework
		}
		out += "; " + rework
	}
	return out
}

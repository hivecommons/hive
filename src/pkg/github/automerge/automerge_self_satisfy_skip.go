package automerge

import "strings"

// selfSatisfyReasonTrainInLine is the skip reason of a pull request that is
// in line for a merge train.
const selfSatisfyReasonTrainInLine = "train-pr:in-line"

// selfSatisfyRoutineSkipReasons are the skip reasons that say "not a
// candidate" rather than "a candidate the pass declined": a PR that is
// closed, a draft, on a side branch, untrusted, already labelled or already
// labelled for this head is parked for reasons an operator already
// understands, so those skips stay DEBUG-only. Every other reason — a stage
// the pass does not cover (including stage/050 with the knob off), the soak,
// mergeability, CI, Tide, a taken-back label, an ADOPTERS change, a sentinel
// alert, a writeback refusal — happens to a PR that otherwise looks
// eligible, and an operator who enabled the knob needs to see it
// (hivecommons/hive#24861).
func selfSatisfySkipReasonRecordable(reason string) bool {
	switch reason {
	case "not-open", "draft", "missing-base", "not-default-branch",
		"untrusted-author", "already-satisfied", "applied-for-head":
		return false
	}
	return true
}

// noteSelfSatisfySkip logs at INFO, once per PR head and reason, why the
// pass declined a PR that otherwise looks eligible. The mark lives in the
// shared sweep memory, so the one-shot sweep engine and the long-lived loop
// agree on what was already reported, and a new push re-arms it.
func (c *Engine) noteSelfSatisfySkip(displayRepo, owner, repo string, number int, head, reason string) {
	if !selfSatisfySkipReasonRecordable(reason) {
		return
	}
	key := "self-satisfy:" + selfSatisfyKey(owner, repo, number) + "@" + strings.ToLower(strings.TrimSpace(head)) + ":" + reason
	if !c.memory().markHoldLogged(key, c.clock()) {
		return
	}
	c.info("self-satisfy merge gate skipped PR", "repo", displayRepo, "pr", number, "head", head, "reason", reason)
}

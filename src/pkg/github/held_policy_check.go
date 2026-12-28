package github

import (
	"slices"
	"strings"
)

// HeldPolicyChecks names the red checks that are red only because the pull
// request wears needs-human: native-queue-policy. The policy script refuses a
// held pull request before it reads any evidence
// (.github/scripts/native-queue-policy.cjs, ineligibleReason), so while the
// label is on that check cannot pass and its red is not a CI failure. Read as
// one, agents were handed fix tasks with nothing to fix (hivecommons/hive#26180,
// #26328), and a review waited for a green head that could not come
// (hivecommons/hive#25807). Any other red check is unaffected. The match is by
// name, so an actor with write access could name another failing job
// native-queue-policy and have it dropped too while the label is on: a known
// trade-off, harmless because the label parks the pull request out of every
// merge lane and the drop ends when the label is lifted.
func HeldPolicyChecks(labels, red []string) []string {
	var held []string
	for _, name := range red {
		if IsHeldPolicyCheck(labels, name) {
			held = append(held, name)
		}
	}
	return held
}

// IsHeldPolicyCheck reports whether name is one of HeldPolicyChecks: a red
// check the needs-human label alone keeps red.
func IsHeldPolicyCheck(labels []string, name string) bool {
	if !slices.ContainsFunc(labels, func(l string) bool { return strings.EqualFold(strings.TrimSpace(l), issueNeedsHumanLabel) }) {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(name), NativeQueuePolicyCheck)
}

// WithoutHeldPolicyChecks is red without HeldPolicyChecks, nil when none
// remain: the one reading of "which red checks are a CI failure" for a pull
// request that wears needs-human, shared by the review lane, the row and the
// Let hive decide plan so they cannot disagree.
func WithoutHeldPolicyChecks(labels, red []string) []string {
	return withoutHeldPolicyChecks(labels, red)
}

// withoutHeldPolicyChecks is red without HeldPolicyChecks, nil when none remain.
func withoutHeldPolicyChecks(labels, red []string) []string {
	held := HeldPolicyChecks(labels, red)
	if len(held) == 0 {
		return red
	}
	var rest []string
	for _, name := range red {
		if !slices.Contains(held, name) {
			rest = append(rest, name)
		}
	}
	return rest
}

// IsPolicyVerdictCheck reports a check that is a merge policy's verdict on the
// pull request and not a test of its code: the merge gate contexts
// (IsMergeGateContext: Prow's tide and enforce-guardrails, the DCO gate) and
// native-queue-policy, with or without needs-human. Such a check is red for a
// reason no "make CI green" push answers, so its red alone never makes a head
// read "CI red" where the base branch requires no check by name
// (hivecommons/hive#27321). HeldPolicyChecks is the narrower list that is also
// left out of the tally while needs-human is on.
func IsPolicyVerdictCheck(name string) bool {
	return IsMergeGateContext(name) || strings.EqualFold(strings.TrimSpace(name), NativeQueuePolicyCheck)
}

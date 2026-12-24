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
// (hivecommons/hive#25807). Any other red check is unaffected.
func HeldPolicyChecks(labels, red []string) []string {
	if !slices.ContainsFunc(labels, func(l string) bool { return strings.EqualFold(strings.TrimSpace(l), issueNeedsHumanLabel) }) {
		return nil
	}
	var held []string
	for _, name := range red {
		if strings.EqualFold(strings.TrimSpace(name), NativeQueuePolicyCheck) {
			held = append(held, name)
		}
	}
	return held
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

// GatingCheckNames drops the checks the merge policy ignores by name.
func GatingCheckNames(names []string) []string { return nonIgnorableChecks(names) }

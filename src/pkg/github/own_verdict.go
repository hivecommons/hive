package github

import (
	"slices"
	"strings"
)

// ownVerdictMarkers are the phrases native-queue-policy
// (.github/scripts/native-queue-policy.cjs) writes into a failure annotation
// when its red is the pull request's own state (held, draft, head or base
// moved) or its own provider's verdict. bin/hive-baseline-check.sh excuses the
// same two.
var ownVerdictMarkers = []string{"PR state, not a CI failure", "not a shared CI incident"}

// CheckRedIsOwnVerdict reports whether the annotations read for check say its
// red is p's own, so it is no evidence of a failure shared with other pull
// requests (hivecommons/hive#27963). The excerpt is read too because
// CIFailureAnnotations is never persisted.
func (p PullRequest) CheckRedIsOwnVerdict(check string) bool {
	for _, line := range strings.Split(p.CIFailureAnnotations+"\n"+p.CIFailureExcerpt, "\n") {
		msg, ok := strings.CutPrefix(strings.TrimSpace(line), check+": ")
		if ok && slices.ContainsFunc(ownVerdictMarkers, func(m string) bool { return strings.Contains(msg, m) }) {
			return true
		}
	}
	return false
}

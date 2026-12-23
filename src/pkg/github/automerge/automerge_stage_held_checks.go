package automerge

import (
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

// humanHeldChecks names the held checks the human route skips: the head's red
// native-queue-policy check while the PR wears needs-human. The policy
// script refuses a held PR before it reads any evidence
// (.github/scripts/native-queue-policy.cjs, ineligibleReason), so while the
// label is on that check cannot pass and its red is not a CI failure. Read
// as one, the label's own 085 park became 070 check-failing and agents were
// handed fix tasks with nothing to fix (hivecommons/hive#26180, #26328).
// Any other red check is unaffected.
func humanHeldChecks(labels, red []string) []string {
	if !hasLabelFold(labels, config.DefaultNeedsHumanLabel) {
		return nil
	}
	for _, name := range red {
		if strings.EqualFold(strings.TrimSpace(name), hgithub.NativeQueuePolicyCheck) {
			return []string{name}
		}
	}
	return nil
}

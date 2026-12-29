package dashboard

import (
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/github"
)

// stageTrackerOwnVerdict marks, in CIFailingSignatures, a check whose red is
// the pull request's own (github.PullRequest.CheckRedIsOwnVerdict), so it never
// counts toward a shared failure. The NUL keeps it apart from annotation text.
const stageTrackerOwnVerdict = "\x00own-verdict"

// stageTrackerFailingSignatures is the error signature of each check the
// listing saw red on the pull request's head: askpolicy.FailureSignature
// over the failure annotations read for it, "" per check that carried none,
// and stageTrackerOwnVerdict per check red for the pull request's own reason.
func stageTrackerFailingSignatures(pr github.PullRequest) map[string]string {
	if len(pr.FailingChecks) == 0 || strings.TrimSpace(pr.CIFailureAnnotations+pr.CIFailureExcerpt) == "" {
		return nil
	}
	out := make(map[string]string, len(pr.FailingChecks))
	for _, name := range pr.FailingChecks {
		if pr.CheckRedIsOwnVerdict(name) {
			out[name] = stageTrackerOwnVerdict
			continue
		}
		out[name] = askpolicy.FailureSignature(name, pr.CIFailureAnnotations)
	}
	return out
}

// stageTrackerFailingChecks is the checks red on the row's current head that
// may be shared with other pull requests, each with the signature of the error
// it printed.
func stageTrackerFailingChecks(it StageTrackerItem) []askpolicy.SharedCIFailureCheck {
	if it.Kind != "pr" || it.CIActivity == nil || !stageTrackerHumanGateOnHead(it.CIActivity, it.Head) {
		return nil
	}
	checks := make([]askpolicy.SharedCIFailureCheck, 0, len(it.CIActivity.ChecksFailing))
	for _, name := range it.CIActivity.ChecksFailing {
		if signature := it.CIFailingSignatures[name]; signature != stageTrackerOwnVerdict {
			checks = append(checks, askpolicy.SharedCIFailureCheck{Check: name, Signature: signature})
		}
	}
	return checks
}

// stageTrackerSharedCIFailures is the checks red on at least min open pull
// requests of one repository in this build, keyed by check plus error
// signature (askpolicy.SharedCIFailures).
func stageTrackerSharedCIFailures(items []StageTrackerItem, min int) map[string]int {
	byRepo := map[string][][]askpolicy.SharedCIFailureCheck{}
	for _, it := range items {
		if it.Kind != "pr" || it.Stage >= stageTrackerHumanGateTerminal || slices.Contains(it.Modifiers, "merged") {
			continue
		}
		if failing := stageTrackerFailingChecks(it); len(failing) > 0 {
			byRepo[it.Repo] = append(byRepo[it.Repo], failing)
		}
	}
	shared := map[string]int{}
	for _, failing := range byRepo {
		for key, n := range askpolicy.SharedCIFailures(failing, min) {
			if n > shared[key] {
				shared[key] = n
			}
		}
	}
	return shared
}

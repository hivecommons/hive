package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// stageTrackerApplyIssueChurn rewrites an actionable issue row the
// contributor queue withholds for issue_churn (#7995). Several pull requests
// already merged or closed on it, so a maintainer moves it next, not the
// scanner: they close it or add the churn-triaged label
// (hivecommons/hive#25797). stash is the published card stash; nil, before
// the first publish, changes nothing.
func stageTrackerApplyIssueChurn(it *StageTrackerItem, stash *cardStash, repoFull string) {
	if it == nil || stash == nil || it.Kind != "issue" || it.Stage != stagelabels.Actionable.Number() {
		return
	}
	if it.OpenChildren > 0 || it.Mirrored || stageTrackerFiledForHelpStuckReason(*it) != "" {
		return
	}
	item, ok := stash.withheld[cardStashKey(repoFull, it.Number)]
	if !ok || item.Reason != contributorAdmissionReasonIssueChurn {
		return
	}
	detail := strings.TrimSpace(item.Detail)
	if detail == "" {
		detail = "Several PRs already merged or closed on it"
	}
	it.issueChurnReason = detail
	it.Caption = detail + " — close it if it is done, or add `" + churnTriagedMarker + "` to give it back to agents"
	it.Actor = "maintainer"
}

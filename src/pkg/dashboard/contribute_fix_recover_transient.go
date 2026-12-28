package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// reworkNeedsOnlyRerun reports whether a returned PR's rework is a CI failure
// the hive's own triage calls transient on this head: every failing check
// carries a `hive-ci-transient` marker (PullRequest.TransientCITriaged). Such
// a head needs its failed jobs re-run. A fix task cannot do that, so handing
// it out ends with no push. The CI lane leaves the same PRs out
// (clankerCIQueueExclusion). A PR returned for any other reason, or triaged
// on another head, is still rework.
func (h *ContributeWSHub) reworkNeedsOnlyRerun(repo string, number int, rec stagelabels.Record) bool {
	if stagelabels.NudgeReasonSlug(rec.Reason) != stagelabels.NudgeReasonCIFailure {
		return false
	}
	want := h.canonicalRepoKey(repo)
	prs := h.server.lastActionableForPRModels().PRs
	for _, list := range [][]github.PullRequest{prs.Items, prs.Held} {
		for _, pr := range list {
			if pr.Number != number || !strings.EqualFold(h.canonicalRepoKey(pr.Repo), want) {
				continue
			}
			return pr.TransientCITriaged && (rec.TakeoverClock().Head == "" || strings.EqualFold(rec.TakeoverClock().Head, pr.HeadSHA))
		}
	}
	return false
}

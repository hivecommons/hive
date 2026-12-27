package dashboard

import "strings"

// fixPRNoWorkRule tells a worker on a one-PR fix-pr task how to say that the
// pull request needs no push from it.
const fixPRNoWorkRule = "\nIf you pushed nothing because this head needs no commit (the failing checks only need a re-run, or every requested change is already on the head), " +
	"print 'HIVE_VERDICT: no_work_needed - <reason>' as the final line, naming the run or the commit in the reason. Do not print it if you pushed a commit.\n"

// recordFixNoWork keeps a relay's no_work_needed on a one-PR fix task against
// the head it was handed, as a lane worker's release does
// (recordLaneNoWorkOutcome): the head is then off every fix lane until it
// moves or something new is known about it. A blocked or needs-decision report,
// a coalesced task and any other completion record nothing.
func (h *ContributeWSHub) recordFixNoWork(c *ContributorConnection, prs []WSFixPR, msg WSMessage) {
	if h.server == nil || c == nil || c.profile == nil || len(prs) != 1 {
		return
	}
	if normalizeCompletionVerdict(msg.Verdict, msg.VerdictBlocked, msg.VerdictNeedsDecision, "") != completionVerdictNoWorkNeeded {
		return
	}
	s := h.server
	repo, number := s.canonicalLaneRepo(prs[0].Repo), prs[0].Number
	rec := clankerLaneNoWork{
		Outcome: clankerLaneOutcomeNoWorkNeeded, Holder: c.profile.GitHubUsername,
		HeadSHA: strings.TrimSpace(prs[0].HeadSHA), Reason: strings.TrimSpace(msg.VerdictReason),
	}
	if pr, ok := s.listedPR(repo, number); ok && strings.EqualFold(pr.HeadSHA, rec.HeadSHA) {
		seen := clankerLaneHeadSignalsOf(pr)
		rec.Seen = &seen
	}
	s.clankerLaneClaims().recordNoWork(repo, number, rec)
}

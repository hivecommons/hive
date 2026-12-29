package dashboard

import (
	"strings"
	"time"
)

// fixPRNoWorkRule tells a worker on a one-PR fix-pr task how to say that the
// pull request needs no push from it.
const fixPRNoWorkRule = "\nIf you pushed nothing because this head needs no commit (the failing checks only need a re-run, or every requested change is already on the head), " +
	"print 'HIVE_VERDICT: no_work_needed - <reason>' as the final line, naming the run or the commit in the reason. Do not print it if you pushed a commit.\n"

// recordFixNoWork keeps a relay's no_work_needed or blocked on a one-PR fix
// task against the head it was handed, as a lane worker's release does
// (recordLaneNoWorkOutcome): the head is then off every fix lane until it
// moves or, for no_work_needed, something new is known about it. A blocked
// report about the contributor's own tooling or without a reason, a
// needs-decision report, a coalesced task and any other completion record
// nothing.
func (h *ContributeWSHub) recordFixNoWork(c *ContributorConnection, prs []WSFixPR, msg WSMessage) {
	if h.server == nil || c == nil || c.profile == nil || len(prs) != 1 {
		return
	}
	outcome, _ := reclassifyToolingBlockedVerdict(normalizeCompletionVerdict(msg.Verdict, msg.VerdictBlocked, msg.VerdictNeedsDecision, ""), msg.VerdictReason)
	if outcome != clankerLaneOutcomeNoWorkNeeded && outcome != clankerLaneOutcomeBlocked {
		return
	}
	s := h.server
	repo, number := s.canonicalLaneRepo(prs[0].Repo), prs[0].Number
	rec := clankerLaneNoWork{
		Outcome: outcome, Holder: c.profile.GitHubUsername,
		HeadSHA: strings.TrimSpace(prs[0].HeadSHA), Reason: strings.TrimSpace(msg.VerdictReason),
	}
	if pr, ok := s.listedPR(repo, number); ok && strings.EqualFold(pr.HeadSHA, rec.HeadSHA) {
		seen := clankerLaneHeadSignalsOf(pr)
		rec.Seen, rec.BaseTip = &seen, baseTipSHA(repo, pr.BaseRef)
	}
	if s.clankerLaneClaims().recordNoWork(repo, number, rec) {
		s.closeFixAttempt(repo, number, rec.HeadSHA, rec.Holder, outcome, rec.Reason, time.Now())
	}
}

package dashboard

import (
	"context"
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The REST lanes' half of fixReasonStale (hivecommons/hive#28105). A lane
// claim is admitted from the stored tracker row, whose conflict can predate
// the push that resolved it. The relay path re-reads the pull request before
// it hands one out; without the same read here a scanner worker was given a
// pull request the relay path had just dropped, found nothing to do, and the
// hive asked a person about a conflict that no longer existed.

const (
	// laneRefusalConflictCleared is the withheld_reason of a claim refused
	// because the row's only defect, a conflict, is gone on GitHub.
	laneRefusalConflictCleared = "conflict_cleared"
	laneConflictClearedDetail  = "its conflict with the base was the only thing to fix, and GitHub no longer reports one: the pull request goes on to its checks and review"
)

// laneConflictOnlyReason is the conflict reason repo#number is on a fix lane
// for when a conflict is the only defect the hive knows of, else "".
func (s *Server) laneConflictOnlyReason(ctx context.Context, repo string, number int) string {
	trackerItems, ok := s.contributeTrackerItems(ctx)
	if !ok {
		return ""
	}
	want := normalizeClankerLaneRepo(repo)
	for _, it := range trackerItems {
		if it.Number != number || it.Kind != "pr" || !laneRepoMatches(it.Repo, want) {
			continue
		}
		// An offered draft is offered to be finished, not for its conflict.
		if slices.Contains(it.Modifiers, modDraft) || !stageTrackerReworkDefects(it).baseOnly() || s.laneOtherDefect(repo, number) {
			return ""
		}
		reason, _ := stagelabels.HumanApprovedReason(it.Reason)
		if reason = strings.ToLower(strings.TrimSpace(reason)); slices.Contains(reworkReasonsConflicting, reason) {
			return reason
		}
		return reworkReasonNeedsRebaseLabel
	}
	return ""
}

// laneOtherDefect reports a defect besides a conflict that the tracker row may
// not carry: a red check or a change request in the pull request listing, or a
// fix queued for another reason.
func (s *Server) laneOtherDefect(repo string, number int) bool {
	if pr, listed := s.listedPR(repo, number); listed {
		sig := clankerLaneHeadSignalsOf(pr)
		if len(sig.ChangesRequestedBy) > 0 || len(sig.FailedSoFar) > 0 || (len(sig.Checks) > 0 && sig.Checks[0] == "failure") {
			return true
		}
	}
	if s.contributeHub == nil {
		return false
	}
	want := normalizeClankerLaneRepo(repo)
	for _, it := range s.contributeHub.FixQueueItems("") {
		if it.Number == number && laneRepoMatches(it.Repo, want) &&
			(it.HumanChangesRequested || it.Cause.Check != "" || !slices.Contains(reworkReasonsConflicting, it.Cause.Signature)) {
			return true
		}
	}
	return false
}

// laneConflictCleared reads repo#number and reports that the conflict reason
// names is gone, with the head it was read at. False when GitHub cannot be
// read or is still computing: the caller then goes on as it did before.
func (s *Server) laneConflictCleared(ctx context.Context, repo string, number int, reason string) (head string, cleared bool) {
	if s == nil || s.contributeHub == nil {
		return "", false
	}
	pr, err := s.contributeHub.fixPRRead(ctx, repo, number)
	if err != nil {
		if fixPRReadDeferred(err) {
			s.logger.Debug("lane: conflict recheck deferred by api pacing", "repo", repo, "pr", number, "error", err)
		} else {
			s.logger.Warn("lane: could not re-check the conflict", "repo", repo, "pr", number, "error", err)
		}
		return "", false
	}
	if pr == nil || strings.TrimSpace(pr.GetMergeableState()) == "" {
		return "", false
	}
	// No queued head: a head that moved but still conflicts is still work.
	holds, known := automerge.ConflictReasonHolds(reason, "", pr)
	return strings.TrimSpace(pr.GetHead().GetSHA()), known && !holds
}

// conflictOnlyTurnAnswered reports that a worker handed repo#number for its
// conflict alone found nothing to change because the conflict is gone. That is
// no finding about the pull request, so it must not be recorded as one: the
// record would ask a person. Any other defect, and any checks that were cut
// off on this head, keep the report. head is the head GitHub showed.
func (s *Server) conflictOnlyTurnAnswered(ctx context.Context, repo string, number int, reason string) (head string, answered bool) {
	if s.laneOtherDefect(repo, number) {
		return "", false
	}
	// A caller that hangs up must not turn into a question for a person.
	head, cleared := s.laneConflictCleared(context.WithoutCancel(ctx), repo, number, reason)
	if !cleared {
		return "", false
	}
	if pr, listed := s.listedPR(repo, number); listed && strings.EqualFold(pr.HeadSHA, head) && len(checksCutOff(pr)) > 0 {
		return "", false
	}
	s.logger.Info("lane: nothing-to-change report not recorded: the conflict it was handed out for is gone", "repo", repo, "pr", number, "head", shortSHA(head))
	return head, true
}

// conflictClearedNoWork is the release answer for a no_work_needed on a claim
// granted for conflictOnly alone, once that conflict is gone. Nil for every
// other release: the caller then records the report as usual.
func (s *Server) conflictClearedNoWork(ctx context.Context, repo string, req clankerRoleClaimRequest, conflictOnly string) map[string]any {
	if conflictOnly == "" || !strings.EqualFold(strings.TrimSpace(req.Outcome), clankerLaneOutcomeNoWorkNeeded) {
		return nil
	}
	head, answered := s.conflictOnlyTurnAnswered(ctx, repo, req.Number, conflictOnly)
	if !answered {
		return nil
	}
	return map[string]any{
		"outcome": clankerLaneOutcomeNoWorkNeeded, "withheld": false,
		"resolution": laneRefusalConflictCleared, "head_sha": head,
	}
}

// noteClaimConflictOnly records on the holder's live claim that it was granted
// for a conflict alone, so its release can be read against that.
func (st *clankerLaneClaimStore) noteClaimConflictOnly(role, repo string, number int, holder, reason string) {
	if st == nil || reason == "" {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if unlock := st.lockLedgerLocked(); unlock != nil {
		defer unlock()
	}
	key := clankerLaneClaimKey(role, repo, number)
	claim, ok := st.claims[key]
	if !ok || !strings.EqualFold(claim.Holder, holder) {
		return
	}
	claim.ConflictOnly = reason
	st.claims[key] = claim
	st.persistLocked()
}

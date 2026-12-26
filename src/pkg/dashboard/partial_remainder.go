package dashboard

import (
	"slices"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/worksource"
)

// The rest of a partly done issue (hivecommons/hive#26711).
//
// A pull request that says "Refs #N" or "Part of #N" merges, and the hive marks
// the issue hive/partially-addressed. What is left is ordinary work, not a
// tracker. In the simple workflow the issue goes back on offer once per such
// merge, with the ask below, and one of three things ends the offer:
//
//   - a new pull request opens;
//   - a worker says nothing is left, and the row asks to close the issue;
//   - a worker names a blocker, and the row says what it waits for.
//
// Two of these are a worker's report (simpleIssueFinding), and workers that
// report nothing are counted (simpleIssueSpent), so the same state is never
// offered in a loop. A later partial merge, like a person's decision, is a new
// state (simpleDecidedAtKey).
//
// Merged partial pull requests are therefore no churn: issue_churn asks "what
// is left?" only for pull requests closed without merging
// (IssueChurn.WithoutPartialMerges), until `hive: churn-triaged` or a decision
// answers it.
//
// The detailed workflow has no such loop guard and keeps withholding the
// issue until a person gives a direction or takes the label off.

const (
	partialRemainderAskWork = "Work out what is left from the issue's text and the owner's latest direction, then do it. " +
		"If nothing is left, say so in one sentence and stop."
	partialRemainderPersonDetail = "Partly done: a merged pull request covered part of this issue. Say what is left, or close it"
	partialRemainderDoneDetail   = "Partly done, and the hive has evidence that nothing is left. Close it, or say what is left"
	// partialRemainderDoneQuestion is the row's ask once a worker says so.
	partialRemainderDoneQuestion = "A worker says nothing is left. Close it?"
)

// issuePartlyDone reports an issue merged pull requests did part of. The bare
// spelling of the label counts too.
func issuePartlyDone(labels []string) bool {
	return hasLabelSegmentFold(labels, partiallyAddressedLabelSegment)
}

// partialRemainderRefusal is why the rest of a partly done issue is not handed
// to a worker; every offer path asks it. refused is false for any other issue,
// and while an owner's direction newer than the last cover stands. Evidence that
// the issue is finished asks the owner to close it instead, in either workflow.
func (h *ContributeWSHub) partialRemainderRefusal(repoFull string, number int, labels []string) (detail string, refused bool) {
	if !issuePartlyDone(labels) || !h.standingDirectionAt(repoFull, number).IsZero() {
		return "", false
	}
	if slices.ContainsFunc(verifiedDoneLabels, func(l string) bool { return hasLabelFold(labels, l) }) {
		return partialRemainderDoneDetail, true
	}
	if h.simpleWorkflow() {
		return "", false
	}
	return partialRemainderPersonDetail, true
}

// partialRemainderHold is partialRemainderRefusal for one enumerated issue, with
// the withheld reason. On a self-closing workflow issue the workflow's next run
// says whether anything is left, not a person: the issue waits until that run
// reports, and is work once it failed again. A merge the ledger no longer
// remembers counts as reported on only when the workflow has commented at all.
func (h *ContributeWSHub) partialRemainderHold(repoFull string, number int, issue map[string]any) (reason, detail string, held bool) {
	detail, refused := h.partialRemainderRefusal(repoFull, number, stringSliceFromAny(issue["labels"]))
	if !refused {
		return "", "", false
	}
	marked, authorCommentedAt, _ := closesOnNextRunFromIssueMap(issue)
	if !marked || detail == partialRemainderDoneDetail {
		return withheldReasonPartiallyAddressed, detail, true
	}
	waits := authorCommentedAt.IsZero()
	if claim, ok := h.partialMergeClaim(repoFull, number); ok {
		waits = ghpkg.ClosesOnNextRunWaits(true, authorCommentedAt, claim)
	}
	if waits {
		return contributorAdmissionReasonClosesOnNextRun, "", true
	}
	return "", "", false
}

// partialRemainderAsk is the job stated for the worker who gets such an issue,
// naming the merged pull requests the hive remembers; "" for any other issue.
func (h *ContributeWSHub) partialRemainderAsk(repoFull string, number int, labels []string) string {
	if number <= 0 || !issuePartlyDone(labels) {
		return ""
	}
	done := "Part of this issue is done"
	if merged := h.partialMergedPRs(repoFull, number); len(merged) > 0 {
		done += " (merged: " + strings.Join(merged, ", ") + ")"
	}
	return done + ". " + partialRemainderAskWork
}

// remainderTitle puts the ask before the title: every worker is shown the title.
func remainderTitle(ask, title string) string {
	return strings.TrimSpace(ask + " " + title)
}

// partialMergedPRs names the merged pull requests the claim ledger remembers
// for the issue, each as "#N" ("owner/repo#N" from another repository).
func (h *ContributeWSHub) partialMergedPRs(repoFull string, number int) []string {
	if h == nil || h.server == nil || h.server.deps == nil {
		return nil
	}
	if lookup := h.server.deps.IssueChurn; lookup != nil {
		for _, repo := range []string{repoFull, repoNameOf(repoFull)} {
			if churn, ok := lookup(repo, number); ok && len(churn.Merged) > 0 {
				merged := ghpkg.IssueChurn{Repo: churn.Repo, Merged: churn.Merged}.PRNumbers()
				slices.Sort(merged)
				return slices.Compact(merged)
			}
		}
	}
	if c, ok := h.partialMergeClaim(repoFull, number); ok && c.PRNumber > 0 {
		return ghpkg.IssueChurn{Repo: c.Repo, Merged: []ghpkg.IssuePRRecord{{PRNumber: c.PRNumber, PRRepo: c.PRRepo}}}.PRNumbers()
	}
	return nil
}

// partialMergeClaim is the ledger's merged reference-only claim on the issue.
func (h *ContributeWSHub) partialMergeClaim(repoFull string, number int) (ghpkg.IssueClaim, bool) {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.IssueClaimed == nil {
		return ghpkg.IssueClaim{}, false
	}
	for _, repo := range []string{repoFull, repoNameOf(repoFull)} {
		if c, ok := h.server.deps.IssueClaimed(repo, number); ok && mergedReferenceClaim(c) {
			return c, true
		}
	}
	return ghpkg.IssueClaim{}, false
}

// partialMergedAt is when the last partial pull request on ref merged, zero
// when the ledger does not know. ObservedAt is not used: every scan moves it,
// which would put a reported issue back on offer again and again.
func (h *ContributeWSHub) partialMergedAt(ref worksource.Ref) time.Time {
	c, ok := h.partialMergeClaim(ref.Repo, ref.Number)
	if !ok {
		return time.Time{}
	}
	if !c.MergedAt.IsZero() {
		return c.MergedAt
	}
	return c.FirstObservedAt
}

// remainderFinding is a worker's conclusion as the row and the hive's comment
// word it: on a partly done issue "nothing left" is the question whether to
// close it.
func (rec noWorkVerdictRecord) remainderFinding(labels []string) string {
	if !rec.saysDone() || !issuePartlyDone(labels) {
		return rec.issueFinding()
	}
	if note := workerFindingText(rec.Reason); note != "" {
		return partialRemainderDoneQuestion + " It said: " + note + "."
	}
	return partialRemainderDoneQuestion
}

// saysDone reports a worker's "nothing left to do".
func (rec noWorkVerdictRecord) saysDone() bool { return !rec.Blocked && !rec.NeedsDecision }

// remainderDoneActions are the two answers to "nothing is left".
func remainderDoneActions() []StageTrackerSimpleAction {
	return []StageTrackerSimpleAction{{decisionActionCloseIssue, "Close"}, {decisionActionDirection, "Say what is left"}}
}

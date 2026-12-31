package dashboard

import (
	"slices"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/github"
)

// "PR in progress" says why the pull request is there (hivecommons/hive#27807).
//
// The chevron alone read the same for a pull request a worker is fixing and
// for one nobody has: only its brightness differed. It now always carries one
// word, in every mode of the one rule, and the hover says
// the rest: what is owed, who has it or is offered it, and when the hive takes
// it over.

// The words StageTrackerSimple.Word adds to the facts the row already has
// (simpleFactConflicts, simpleFactDraft, simpleFactFixOwed).
const (
	// simpleWordFixing: a worker is on it.
	simpleWordFixing = "fixing"
	// simpleWordWaiting: nobody is on it and nothing is known to be owed.
	simpleWordWaiting = "waiting"
	// simpleWordStuck: something is owed and no worker is offered it, because
	// one reported that it cannot do it (hivecommons/hive#27998).
	simpleWordStuck = "stuck"
)

// stageTrackerSettlePRWords gives every row that stands at "PR in progress" its
// word. It runs last, over the resolved rows. An issue that shows its pull
// request's state takes that pull request's word.
func stageTrackerSettlePRWords(items []StageTrackerItem) {
	key := func(repo string, number int) string { return repo + "#" + strconv.Itoa(number) }
	prs, drafts := map[string]*StageTrackerSimple{}, map[string]bool{}
	for i := range items {
		if it := &items[i]; it.Kind == "pr" && it.Simple != nil {
			it.Simple.Word, it.Simple.Owed = stageTrackerPRWord(*it)
			prs[key(it.Repo, it.Number)] = it.Simple
			if drafts[key(it.Repo, it.Number)] = stageTrackerIsDraft(*it); drafts[key(it.Repo, it.Number)] {
				stageTrackerNotChecking(it.Simple)
			}
		}
	}
	for i := range items {
		it := &items[i]
		if it.Kind == "pr" || it.Simple == nil {
			continue
		}
		word, owed := stageTrackerPRWord(*it)
		if pr := prs[key(it.Repo, it.Simple.PR)]; word != "" && pr != nil && pr.Word != "" {
			word, owed = pr.Word, pr.Owed
		}
		it.Simple.Word, it.Simple.Owed = word, owed
		if drafts[key(it.Repo, it.Simple.PR)] || word == simpleFactDraft {
			stageTrackerNotChecking(it.Simple)
		}
	}
}

// stageTrackerIsDraft reports a pull request row that is a draft.
func stageTrackerIsDraft(it StageTrackerItem) bool {
	return slices.Contains(it.Modifiers, modDraft) || it.Simple != nil && it.Simple.Fact == simpleFactDraft
}

// stageTrackerNotChecking takes "checking" off a draft's row. The merge policy's
// CI state of a draft stays unknown for as long as it is one: that is no check in
// progress, and the row waits for its author whatever its checks say.
func stageTrackerNotChecking(row *StageTrackerSimple) {
	if row.Outcome != nil {
		row.Outcome.Checking = false
	}
}

// stageTrackerPRWord is the one word a pull request in progress carries and
// what it owes, as sentences. Both are empty on a row in another column, and on
// one that is held, blocked or being checked: those have their own word. The
// first thing in the way of progress wins; a worker on it says "fixing".
func stageTrackerPRWord(it StageTrackerItem) (word, owed string) {
	row := it.Simple
	if row == nil || row.Stage != simpleStagePR || row.Checking {
		return "", ""
	}
	if row.Marker == "" && row.Blocked {
		return simpleFactBlocked, "" // it waits for the owner, as its second line says
	}
	if row.parked() {
		return "", ""
	}
	fact := row.Fact
	if fact == simpleFactStuck {
		fact = row.stuckOn
	}
	fact, _, _ = strings.Cut(fact, ",") // "red, decision deferred"
	conflict := fact == simpleFactConflicts || stageTrackerBaseConflict(it)
	draft := fact == simpleFactDraft || stageTrackerIsDraft(it)
	var ci, review StageTrackerActivity
	if stageTrackerHumanGateOnHead(it.CIActivity, it.Head) {
		ci = *it.CIActivity
	}
	if stageTrackerHumanGateOnHead(it.ReviewActivity, it.Head) {
		review = *it.ReviewActivity
	}
	red := fact == simpleFactRed || stageTrackerActivityRed(ci) || stageTrackerListingRed(it)
	changes := fact == simpleFactChangesRequested || reviewAskedForChanges(review)

	var owes []string
	if conflict {
		owes = append(owes, "It conflicts with "+nonEmpty(strings.TrimSpace(it.BaseRef), "its base branch")+".")
	}
	if draft {
		owes = append(owes, "It is a draft: its author has not marked it ready.")
	}
	if red {
		redChecks := stageTrackerRedChecks(ci)
		if len(redChecks) == 0 {
			redChecks = stageTrackerListingRedChecks(it.failingChecks)
		}
		if names := stageTrackerRedChecksWord(redChecks); names != "" {
			owes = append(owes, "Red: "+names+".")
		} else {
			owes = append(owes, "A check is red.")
		}
	}
	if changes {
		by := "the review"
		if len(it.ChangesRequestedBy) > 0 && !(it.changesRequestedOnOlderCommit && reviewAskedForChanges(review)) {
			by = strings.ReplaceAll(strings.Join(it.ChangesRequestedBy, ", "), "@", "")
		}
		owes = append(owes, "Changes requested by "+by+".")
	}
	if len(owes) == 0 && fact == simpleFactFixOwed {
		owes = append(owes, "A fix is owed.")
	}
	if it.baseMergeNote != "" && len(owes) > 0 {
		owes = append(owes, it.baseMergeNote)
	}
	owed = strings.Join(owes, " ")
	switch {
	case it.Work != nil && it.Work.Active:
		return simpleWordFixing, owed
	case it.Kind == "pr" && it.workerFinding != "" && !draft:
		// Nobody is offered it: the report is the reason, and it names what
		// is red. A draft stays its author's.
		return simpleWordStuck, it.workerFinding
	case conflict:
		return simpleFactConflicts, owed
	case draft:
		return simpleFactDraft, owed
	case owed != "":
		return simpleFactFixOwed, owed
	}
	return simpleWordWaiting, ""
}

// stageTrackerBaseConflict reports a pull request that conflicts with its base,
// whichever of the hive's readings says so.
func stageTrackerBaseConflict(it StageTrackerItem) bool {
	if it.Kind != "pr" {
		return false
	}
	return it.baseConflict || it.MergeBlocker != nil && it.MergeBlocker.Kind == mergeBlockerConflict || slices.Contains(it.Modifiers, modNeedsRebase) ||
		it.HumanGate != nil && it.HumanGate.WaitingOn != nil && it.HumanGate.WaitingOn.Kind == gateWaitConflict
}

// stageTrackerListingRedChecks are the failing checks the listing saw on the
// head that a push by somebody answers: the real CI checks plus the DCO
// sign-off gate, whose failed status posts no run on the CI track
// (hivecommons/hive#28997). A merge policy's verdict — Prow's tide and
// enforce-guardrails, native-queue-policy — is red for a reason no push
// answers, so alone it is not one (github.IsPolicyVerdictCheck).
func stageTrackerListingRedChecks(failing []string) []string {
	var out []string
	for _, name := range failing {
		n := strings.TrimSpace(name)
		if n == "" || github.IsIgnorableCICheck(n) {
			continue
		}
		if github.IsPolicyVerdictCheck(n) && !github.IsDCOContext(n) {
			continue
		}
		out = append(out, n)
	}
	return out
}

// stageTrackerListingRed reports a pull request the listing saw a real check
// fail on, at its current head. A failed status such as the sign-off check
// may have no run on the CI track; a merge policy's verdict alone is not red
// (stageTrackerActivityRed, hivecommons/hive#28997).
func stageTrackerListingRed(it StageTrackerItem) bool {
	return it.Kind == "pr" && it.ciRed && len(stageTrackerListingRedChecks(it.failingChecks)) > 0
}

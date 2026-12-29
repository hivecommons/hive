package dashboard

import (
	"slices"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
)

// What the Review chevron says, decided once.
//
// The same finished review read "Review · passed", "Review" with a shield,
// "Review" alone or a dimmed "Review", by whether the row asked, was parked or
// was on its way, because four places each had a part of the answer. This has
// the last word now, for every row at Review that says what its review did:
//
//   - a review that passed reads "passed";
//   - one the row already calls "changes requested" keeps that word;
//   - any other says how many reviewers have answered;
//   - the shield is there when a security sign-off is what it waits for.
//
// A row that says something else in that place (on hold, blocked, checking,
// fix pushed, filed for help, stuck) is left as it came: its shield is still
// the one stageTrackerReviewVocabulary set. A change to when the shield shows
// belongs in both.
//
// stageTrackerChevronActorOf says whose face is on it, and the page draws it
// dimmed only while reviewers are still owed and nobody is reviewing.

// reviewPassed reports a finished review that found nothing to change: every
// reviewer has answered, and nobody asked for a change. A reviewer who leaves
// the decision to a person asked for none.
func reviewPassed(review StageTrackerActivity) bool {
	finished := review.State == reviewStateApproved || review.State == reviewStateHumanDecision ||
		review.PerspectivesTotal > 0 && len(review.Perspectives) >= review.PerspectivesTotal
	return finished && !reviewAskedForChanges(review) && !slices.ContainsFunc(review.Perspectives, func(p StageTrackerPerspective) bool {
		return p.Verdict != "approve" && p.Verdict != reviewVerdictRequiresHuman
	})
}

// stageTrackerSettleReviews sets the words and the shield of every row at
// Review. It runs after everything that decides whether the row asks.
func stageTrackerSettleReviews(items []StageTrackerItem) {
	stageTrackerEachSubject(items, func(row *StageTrackerSimple, subject StageTrackerItem) {
		stageTrackerSettleReview(row, subject)
	})
}

func stageTrackerSettleReview(row *StageTrackerSimple, pr StageTrackerItem) {
	if pr.Kind != "pr" || row.Stage != simpleStageReview || row.parked() || row.Checking ||
		slices.Contains([]string{simpleFactChecking, simpleFactFixPushed, simpleFactFiledForHelp, simpleFactStuckHive}, row.Fact) {
		return
	}
	review, ci := StageTrackerActivity{}, (*StageTrackerActivity)(nil)
	if stageTrackerHumanGateOnHead(pr.ReviewActivity, pr.Head) {
		review = *pr.ReviewActivity
	}
	if stageTrackerHumanGateOnHead(pr.CIActivity, pr.Head) {
		ci = pr.CIActivity
	}
	count := simpleCount(review.PerspectivesDone, review.PerspectivesTotal)
	switch {
	case reviewPassed(review) && (row.Fact == simpleFactPassed || stageTrackerCIKnownGreen(ci)):
		// "passed" is said only of a head whose checks are not known to be
		// red, running or unread (stageTrackerWithholdPassed).
		row.Fact = simpleFactPassed
	case count != "" && row.Fact != simpleFactChangesRequested:
		row.Fact = count
	}
	row.Security = stageTrackerWaitsForSignOff(row, pr, review)
}

// stageTrackerWaitsForSignOff reports a row that a security sign-off holds: the
// ask is that one, or a security flag or the security reviewer's hand-over
// stands with nobody's answer on this head yet.
func stageTrackerWaitsForSignOff(row *StageTrackerSimple, pr StageTrackerItem, review StageTrackerActivity) bool {
	if o := row.Outcome; o != nil && o.Ask == string(askpolicy.AskPRSecurity) {
		return true
	}
	if pr.reviewAnswered || stageTrackerOwnerApproved(pr) {
		return false
	}
	return stageTrackerSentinelHeld(pr) || slices.ContainsFunc(review.Perspectives, func(p StageTrackerPerspective) bool {
		return p.Verdict == reviewVerdictRequiresHuman && strings.EqualFold(strings.TrimSpace(p.Name), reviewPerspectiveSecurity)
	})
}

// stageTrackerEachSubject calls f with every row and the item it speaks for: an
// issue's covering pull request, or the item itself.
func stageTrackerEachSubject(items []StageTrackerItem, f func(*StageTrackerSimple, StageTrackerItem)) {
	prs := map[string]*StageTrackerItem{}
	key := func(repo string, number int) string { return repo + "#" + strconv.Itoa(number) }
	for i := range items {
		if items[i].Kind == "pr" {
			prs[key(items[i].Repo, items[i].Number)] = &items[i]
		}
	}
	for i := range items {
		it := &items[i]
		if it.Simple == nil {
			continue
		}
		subject := *it
		if it.Kind == "issue" && it.Simple.PR != 0 {
			if pr := prs[key(it.Repo, it.Simple.PR)]; pr != nil {
				subject = *pr
			}
		}
		f(it.Simple, subject)
	}
}

package dashboard

import (
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// stallFallbackLiftCandidate reports whether an item is parked at 085 only
// by the stall fallback's own needs-human, after the adjudicator cleared it
// (reviewer-passed, no hand-off or close recommendation) with every required
// check green on the current head (hivecommons/hive#25831). It reads the row
// alone; the caller confirms the adjudicator's review on the head and that no
// person relabeled needs-human since (adjudicatorClearedHead,
// needsHumanRelabeledSince) before lifting.
func stallFallbackLiftCandidate(it StageTrackerItem, rec stagelabels.Record) bool {
	if rec.StallAction != stagelabels.StallActionNeedsHuman {
		return false
	}
	if it.Reason != "label:needs-human" || it.OnHold {
		return false
	}
	has := func(label string) bool {
		for _, l := range it.Labels {
			if l == label {
				return true
			}
		}
		return false
	}
	if !has("needs-human") || !has("reviewer-passed") || has("reviewer-handoff") || has("reviewer-recommend-close") {
		return false
	}
	ci := it.CIActivity
	return ci != nil && ci.State == "passing" && ci.Head != "" && ci.Head == it.Head
}

// adjudicatorClearedHead reports whether appLogin submitted a DE-ESCALATE or
// REPAIR adjudication on head after since (the stall fallback's own time). A
// hand-off, another author's review, an older head, or a review from before
// the stall does not count.
func adjudicatorClearedHead(reviews []ghpkg.AdjudicationReview, appLogin, head string, since time.Time) bool {
	for _, r := range reviews {
		if r.Author != appLogin || r.CommitID != head || !r.SubmittedAt.After(since) {
			continue
		}
		body := strings.ToUpper(r.Body)
		if strings.Contains(body, "REVIEWER ADJUDICATION: HAND-OFF") {
			continue
		}
		if strings.Contains(body, "REVIEWER ADJUDICATION: DE-ESCALATE") || strings.Contains(body, "REVIEWER ADJUDICATION: REPAIR") {
			return true
		}
	}
	return false
}

// needsHumanRelabeledSince reports whether needs-human was labeled again
// after since, i.e. a person or another lane re-asked for a human after the
// fallback placed its own label, so the lift must leave it alone.
func needsHumanRelabeledSince(events []ghpkg.IssueEvent, since time.Time) bool {
	for _, e := range events {
		if e.Event == "labeled" && e.Label == "needs-human" && e.At.After(since) {
			return true
		}
	}
	return false
}

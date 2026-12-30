package dashboard

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/delegatedecision"
)

// A "Let hive decide" that was accepted (202) and then did not land says so
// (hivecommons/hive#28091). kubestellar/kubestellar-mcp#1866 was delegated
// twice in 40 minutes while its review was still queued: both jobs ended with
// nothing written, as the mid-flight guard intends, but the preview kept
// proposing "approve it and let the merge queue merge it", so the caller could
// not tell. The preview now applies the same guard, and a job that fails after
// it was accepted leaves one comment on the item.

const (
	// delegatedNotLandedMarker opens the HTML comment on that note. It is not
	// delegatedecision.MarkerPrefix: the note records a failure and must never
	// be read back as a decision.
	delegatedNotLandedMarker = "<!-- hive:delegate-not-landed"
	// delegatedNotLandedTimeout bounds posting it, on a context of its own: the
	// job's may be the very thing that ran out.
	delegatedNotLandedTimeout = 15 * time.Second
	// delegatedNotLandedReasonMax caps the error text quoted in it, in runes.
	delegatedNotLandedReasonMax = 300
	// delegatedReportingIncompleteNote opens both job notes for an approval
	// the hive recorded in its own store whose write-back to GitHub then did
	// not finish: the outer action loop stopped at the error, or the
	// approval's own bounded reporting failed while that loop went on. Either
	// way the job is done, the approval stands, and the item shows part of it
	// at most.
	delegatedReportingIncompleteNote = "native approval recorded; external reporting incomplete: "
	// delegatedReportingStoppedNote is that note for a write-back the outer
	// action loop stopped at; the reason names where it stopped.
	delegatedReportingStoppedNote = delegatedReportingIncompleteNote + "stopped at "
	// delegatedMidFlightNothingYet opens the preview of a mid-flight PR.
	delegatedMidFlightNothingYet = "Nothing to decide yet: "
)

// delegatedPlanMidFlight fills plan with the answer the decision itself gives
// on a PR whose current head is still being checked: nothing is decided and
// nothing is written.
func delegatedPlanMidFlight(plan *delegatedDecisionPlan, mf *StageTrackerMidFlight) {
	plan.Would, plan.Rule = string(delegatedecision.VerdictRefused), delegatedecision.RuleMidFlight
	plan.Summary = delegatedMidFlightNothingYet + mf.Text + "."
	plan.Why = "A decision now would rest on a commit nobody has finished checking."
	plan.RulePlain = delegatedecision.RulePlain(delegatedecision.RuleMidFlight)
	plan.Consequences = []string{"Let hive decide writes nothing until CI and review finish on this commit."}
	plan.Alternatives = []StageTrackerDecisionOption{}
	// The dialog offers no "Let hive do that": pressing it would change nothing.
	plan.Cannot = true
}

// delegatedNotLanded is why an accepted decision is missing from the item, ""
// when it landed or ended with nothing to write. recorded is true when the
// approval stands in the hive's own store and only its write-back stopped.
func delegatedNotLanded(out delegatedOutcome) (why string, recorded bool) {
	if out.Err != nil {
		var closed *delegatedItemNotOpenError
		if errors.As(out.Err, &closed) {
			// Closed or merged since the click: there is nobody to tell.
			return "", false
		}
		return out.Err.Error(), false
	}
	for _, n := range out.Notes {
		if rest, ok := strings.CutPrefix(n, delegatedReportingStoppedNote); ok {
			return rest, true
		}
		// The approval's own reporting failed while the outer action loop
		// went on: the approval stands, so the item is told the same.
		if rest, ok := strings.CutPrefix(n, delegatedReportingIncompleteNote); ok {
			return rest, true
		}
	}
	return "", false
}

// inertDelegatedReason drops what could end the code span or open an HTML
// comment. It repeats until nothing is left to drop: taking one delimiter out
// can join the text on either side of it into another ("<!" + "<!--" + "--").
func inertDelegatedReason(why string) string {
	r := strings.NewReplacer("`", "'", "<!--", "", "-->", "")
	for {
		next := r.Replace(why)
		if next == why {
			return why
		}
		why = next
	}
}

// delegatedNotLandedBody is the note left on the item. The error is quoted as
// code, so nothing in it can mention a person or act as a command, and its
// comment openers are dropped, so nothing in it can forge a marker in a
// scanner that reads the raw body.
func delegatedNotLandedBody(why string, recorded bool, requester, hiveID string) string {
	reason := []rune(strings.Join(strings.Fields(inertDelegatedReason(why)), " "))
	if len(reason) > delegatedNotLandedReasonMax {
		reason = append(reason[:delegatedNotLandedReasonMax], '…')
	}
	what := "The hive accepted this request and could not carry it out. Part of it may already be on this item, so check it, then ask again."
	if recorded {
		what = "The approval is recorded in the hive, but writing it here stopped before it finished. The merge gates still apply."
	}
	by := ""
	if r := strings.TrimSpace(requester); r != "" {
		by = " Asked for by `" + strings.ReplaceAll(r, "`", "") + "`."
	}
	return "**Let hive decide did not finish.** " + what + by + "\n\nReason: `" + string(reason) + "`\n\n" +
		delegatedNotLandedMarker + " by=" + hiveID + " -->"
}

// reportDelegatedNotLanded leaves that note when out did not land. It runs
// after the item's job is settled, so its status and ledger never wait for it;
// a note GitHub refuses as well is logged.
func (s *Server) reportDelegatedNotLanded(ctx context.Context, repoFull string, number int, requester string, out delegatedOutcome) {
	why, recorded := delegatedNotLanded(out)
	if why == "" || s.deps == nil || s.deps.GHClient == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), delegatedNotLandedTimeout)
	defer cancel()
	body := delegatedNotLandedBody(why, recorded, requester, s.delegateHiveID())
	err := s.deps.GHClient.CreateIssueComment(ctx, repoFull, number, body) // writeback:solicited answers the person who pressed Let hive decide
	if err != nil && s.logger != nil {
		s.logger.Warn("delegated decision did not land and the item could not be told", "repo", repoFull, "number", number, "reason", why, "error", err)
	}
}

package dashboard

import (
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The reviewer lane's admission predicate (hivecommons/hive#26188, split out
// of api_clanker_role_work.go for the .go-file-size ratchet in
// hivecommons/hive#29460): the one predicate the lane lists, counts and
// claims by, the verdict-route refusals it mirrors, and the withheld row that
// explains a head it will not offer. Moved verbatim; it reads no Server state
// beyond the forge client reviewerLaneVerdictRefusal binds, beside its own
// clanker_role_work_reviewer_admission_test.go.

// reviewerLaneHeadClaimable reports whether the swarm still owes the head a
// verdict: it has no aggregate verdict for its current head (!Reviewed), or it
// has one that is still being collected (ReviewIncomplete). The local reviewer
// farm applies the same rule client-side (bin/reviewer-farm.sh,
// `select(.reviewed != true or .review_incomplete == true)`). It is one rung
// of reviewerLaneAdmission, which is what the lane lists and claims by.
//
// ConfidenceScore is deliberately not read: it is a mergeability score capped
// at 3 by ConfidenceNeedsAttentionCap for any requires_human perspective, so a
// fully covered head can score 3 (see src/pkg/review/confidence.go).
func reviewerLaneHeadClaimable(entry ghpkg.ReviewQueueEntry) bool {
	return !entry.Reviewed || entry.ReviewIncomplete
}

// reviewerLaneVerdictRefusalFunc answers, for one queue entry, the refusal the
// external verdict route would give the lane's caller on that head for a
// reason that cannot change while the head stays the same. nil means the
// route cannot be asked (no forge client), so nothing is withheld on its
// behalf.
type reviewerLaneVerdictRefusalFunc func(entry ghpkg.ReviewQueueEntry) (ghpkg.ExternalVerdictStatus, bool)

// reviewerLaneVerdictRefusal binds the verdict route's head-bound refusals
// (ghpkg.Client.ExternalVerdictHeadRefusal, the same checks
// SubmitExternalVerdict runs) to the lane's caller. It installs the live
// review.external_verdicts grant first, exactly as the verdict route does
// before it submits, so the lane and the route read one grant. A hive with no
// forge client has no verdict route to mirror (it answers 503 for every
// head), so the lane withholds nothing on its behalf.
func (s *Server) reviewerLaneVerdictRefusal(login string) reviewerLaneVerdictRefusalFunc {
	if s == nil || s.deps == nil || s.deps.GHClient == nil {
		return nil
	}
	s.installExternalReviewerGrant()
	client := s.deps.GHClient
	onFile := client.ExternalVerdictsOnFile()
	return func(entry ghpkg.ReviewQueueEntry) (ghpkg.ExternalVerdictStatus, bool) {
		if status, refused := client.ExternalVerdictHeadRefusal(login, entry); refused {
			return status, true
		}
		if onFile(entry.Repo, entry.Number, entry.HeadSHA) {
			return ghpkg.ExternalVerdictRefusedDuplicate, true
		}
		return "", false
	}
}

// reviewerLaneVerdictRefusalReasons maps each head-bound verdict refusal onto
// the lane's withheld reason. rate_limited is deliberately absent: it depends
// on the clock, not on the head, so it is never a reason to withhold a head.
var reviewerLaneVerdictRefusalReasons = map[ghpkg.ExternalVerdictStatus]string{
	ghpkg.ExternalVerdictRefusedRedCI:        withheldReasonReviewRedCI,
	ghpkg.ExternalVerdictRefusedAuthor:       withheldReasonReviewOwnPR,
	ghpkg.ExternalVerdictRefusedUnauthorized: withheldReasonReviewNotGranted,
	ghpkg.ExternalVerdictRefusedDuplicate:    withheldReasonReviewSettled,
}

// reviewerLaneAdmission is the ONE predicate the reviewer lane lists, counts
// (offerable_total) and claims by, so the three cannot disagree. It returns
// the withheld reason for a head the lane must not offer the caller:
//
//   - review_settled: a settled aggregate verdict already answers this head
//     (reviewerLaneHeadClaimable), or every perspective's report is on file
//     and the aggregate has not been collected yet (ExternalVerdictsOnFile).
//   - review_stage: the stage engine has the PR in a stage that does not wait
//     on a reviewer (070 fixing, 071 needs-author, 072
//     returned-to-contributor, 085 needs-decision). A PR with no stage yet is
//     still reviewable.
//   - review_red_ci / review_own_pr / review_not_granted: the verdict route
//     would refuse this caller's verdict on this head (refusal), so the
//     review would be run in full and recorded nowhere.
//
// A head whose checks are still running is not this predicate's business: the
// verdict route admits it, and whether it is offered is the operator's
// setting (reviewWaitsForChecks), applied right after this one.
func reviewerLaneAdmission(entry ghpkg.ReviewQueueEntry, refusal reviewerLaneVerdictRefusalFunc) (reason string, withheld bool) {
	if !reviewerLaneHeadClaimable(entry) {
		return withheldReasonReviewSettled, true
	}
	if _, out := entry.OutOfReviewStage(); out {
		return withheldReasonReviewStage, true
	}
	if refusal == nil {
		// No verdict route to ask. A definitely red head is still rework,
		// not review: the queue entry says so by itself.
		if entry.ReworkRequired() {
			return withheldReasonReviewRedCI, true
		}
		return "", false
	}
	status, refused := refusal(entry)
	if !refused {
		return "", false
	}
	if reason, known := reviewerLaneVerdictRefusalReasons[status]; known {
		return reason, true
	}
	// A head-bound refusal this table does not name yet is still a refusal:
	// withhold it under the route's own status rather than offer a head the
	// route would refuse.
	return string(status), true
}

// reviewerLaneWithheldRow explains a head the reviewer lane will not offer,
// under the reason reviewerLaneAdmission gave. A stage withhold names the
// stage in its short phrase, so a row reads "at 072-returned-to-contributor"
// rather than only "not in a review stage".
func reviewerLaneWithheldRow(entry ghpkg.ReviewQueueEntry, reason string) clankerRoleWorkWithheld {
	short := withheldShortPhrase(AdmissionWithheldItem{Reason: reason})
	if reason == withheldReasonReviewStage {
		if stage, out := entry.OutOfReviewStage(); out {
			short = "at " + stage
		}
	}
	detail := withheldReasonLabel(reason)
	if reason == withheldReasonReviewChecksRunning && entry.ChecksWait != "" {
		// What it waits for and for how long, not only that it waits.
		detail += "; " + entry.ChecksWait
	}
	return clankerRoleWorkWithheld{
		Repo:     entry.Repo,
		Number:   entry.Number,
		Title:    entry.Title,
		URL:      entry.URL,
		Reason:   reason,
		Filtered: withheldFilteredKey(reason),
		Short:    short,
		Detail:   detail,
	}
}

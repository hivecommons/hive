package github

import (
	"log/slog"
	"time"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A standing owner direction makes an issue work (hivecommons/hive#25980).
//
// The owner answered quorum-companion#160, #148 and #185 from the dashboard
// and half an hour later none had a claimant, a branch or a pull request:
// each is a tracker whose listed items were all covered by merged pull
// requests, so it rested at stage/040-covered-by-pr, a stage the scanner
// lane does not read, and #185 was also withheld by a no_work_needed verdict
// recorded before the direction. Everything that held them was evidence the
// owner already had when they said what to do next.
//
// The rule, in one place for the board and the lane:
//
//   - the direction is the hive's accepted `/hive decision` / `/hive approve`
//     reply the enumeration already reads for the agent's prompt
//     (Issue.UnparkDecision), dated by when that reply was posted
//     (Issue.UnparkDecisionAt);
//   - it stands until a claim whose evidence is newer than it covers the
//     issue: a pull request opened after the direction (open or merged), or
//     a no_work_needed verdict recorded after it (IssueClaim.EvidenceAt);
//   - the stage store remembers both instants on the issue's record
//     (stagelabels.Record.DirectionAt / DirectionAnsweredAt), so an answered
//     direction stays answered after the claim leaves the ledger, and the
//     dashboard's offer ladder reads the same record the stage derivation
//     did (Record.StandingDirectionAt).
//
// While it stands the stage engine stages an unclaimed issue 010 / 015 past
// the covered-remainder and likely-done rests, and the tracker auto-close
// leaves the issue open. An issue with no direction is untouched.

// claimAnswersDirection reports whether the claim an issue row carries
// answers an owner direction recorded at directionAt: its evidence (the
// pull request's open instant, or when a verdict claim was recorded) is
// newer than the direction. A claim with no evidence instant never answers
// one, so an undated ledger entry cannot spend a direction.
func claimAnswersDirection(c *IssueClaimContext, directionAt time.Time) bool {
	return c != nil && !directionAt.IsZero() && c.EvidenceAt.After(directionAt)
}

// withStandingDirection records the row's owner direction on the issue's
// stage record and sets IssueStageInput.StandingDirection from the record:
// true while the direction is on record and nothing newer has covered the
// issue. Only a row whose direction the enumeration established this cycle
// (DirectionRead) rewrites the record's direction, clearing it when the
// issue carries none. A row that did not read it - a held or work-detail
// row, or an actionable row whose comment read was over budget or failed -
// keeps the direction already on record, so a busy repository cannot erase
// a standing direction and flap the issue back to its covered rest; the
// claim such a row carries still answers the recorded direction. Nor can a
// row read before the decision was posted: one whose UpdatedAt predates the
// recorded direction was enumerated too early to say the issue carries
// none, so the recorded direction stands until a row that is both fresh
// and direction-read clears it (a newer enumeration whose comment read
// finds no direction). A nil
// store leaves the row without a standing direction, which is the behaviour
// before the rule existed.
func withStandingDirection(in IssueStageInput, store *stagelabels.Store, key string, logger *slog.Logger) IssueStageInput {
	in.StandingDirection = false
	if store == nil {
		return in
	}
	rec, _ := store.Get(key)
	at := in.DirectionAt
	// A row last updated before the recorded direction was read before the
	// decision was posted, so it cannot say the issue carries none.
	if !in.DirectionRead || (!in.UpdatedAt.IsZero() && in.UpdatedAt.Before(rec.DirectionAt) && at.Before(rec.DirectionAt)) {
		at = rec.DirectionAt
	}
	changed := store.NoteDirection(key, at, claimAnswersDirection(in.Claim, at))
	rec, _ = store.Get(key)
	in.StandingDirection = !rec.StandingDirectionAt().IsZero()
	if changed && logger != nil {
		logger.Info("issue stage labels: owner direction on the issue changed",
			"repo", in.Repo, "issue", in.Number, "standing", in.StandingDirection,
			"direction_at", rec.DirectionAt, "answered_at", rec.DirectionAnsweredAt)
	}
	return in
}

// enrichStandingDirection gives an out-of-cycle fact (a claim release, an
// un-park, a covering PR's close) the standing direction the last sweep
// recorded, so the issue does not fall back to its covered rest for the one
// pass until the sweep derives it again. It reads the stage record only: no
// API call, and a direction the sweep has not seen yet is simply absent.
func enrichStandingDirection(store *stagelabels.Store, f stageengine.Facts) stageengine.Facts {
	if store == nil || f.Issue == nil || f.Ref.Kind != stagelabels.IssueItem {
		return f
	}
	rec, _ := store.Get(f.Ref.Key())
	f.Issue.StandingDirection = !rec.StandingDirectionAt().IsZero()
	return f
}

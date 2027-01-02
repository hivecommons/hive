package dashboard

import (
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/adjudication"
	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// The Flow panel's "Your turn" list (hivecommons/hive#28692, step 4), read from
// the board. What a recommendation is worth is decided in pkg/adjudication:
// the board settles the record on the row (stageTrackerApplyRecommendations)
// and this file only carries it into the list.
//
// This code lived in clanker_adjudication_recommendation.go until that file
// crossed the 800-line limit for non-test Go files
// (src/.go-file-size-ratchet.txt, hivecommons/hive#28821): it is the Flow
// panel's read of the board rather than the recommendation record itself, so
// it moved verbatim into this file, next to its own flow_your_turn_test.go,
// following the split-for-the-ratchet root pattern of
// hold_labels.go (hivecommons/hive#29248) rather than a subpackage move.

// flowYourTurn is the payload's one "Your turn" list (hivecommons/hive#28903),
// each with its flags and recommendation, in the same order. It decides nothing
// about who is asked and leaves nothing out, so the card counts what the badge
// counts. An issue that shows its pull request is decided on the pull request.
func flowYourTurn(cfg *config.Config, claims *clankerLaneClaimStore, resp *StageTrackerResponse) []autobalance.TurnRow {
	key := func(kind, repo string, number int) string { return repo + "/" + kind + "#" + strconv.Itoa(number) }
	list := resp.YourTurn
	if list == nil {
		list = &resp.WaitingOnHuman
	}
	items, listed := map[string]StageTrackerItem{}, map[string]bool{}
	for _, it := range resp.Items {
		items[key(it.Kind, it.Repo, it.Number)] = it
	}
	for _, w := range list.Items {
		listed[key(w.Type, w.Repo, w.Number)] = true
	}
	rows := []autobalance.TurnRow{}
	for _, w := range list.Items {
		own := key(w.Type, w.Repo, w.Number)
		it, ok := items[own]
		if !ok {
			it = StageTrackerItem{Kind: w.Type, Repo: w.Repo, Number: w.Number}
		}
		why, under := "", ""
		if it.Simple != nil {
			why = it.Simple.Why
			if at := key("pr", it.Repo, it.Simple.PR); it.Kind == "issue" && !it.Simple.Own && !listed[at] {
				if change, ok := items[at]; ok {
					it = change
				}
			}
		}
		if it.NestedUnder > 0 {
			under = key("issue", it.Repo, it.NestedUnder)
		}
		row := flowYourTurnRow(cfg, claims, it)
		row.Key, row.Under, row.Why, row.Since = own, under, why, w.Since
		rows = append(rows, row)
	}
	return rows
}

// flowYourTurnRow is one item with its flags and what the adjudicator says
// about its current revision.
func flowYourTurnRow(cfg *config.Config, claims *clankerLaneClaimStore, it StageTrackerItem) autobalance.TurnRow {
	facts := stageTrackerAskFacts(it)
	row := autobalance.TurnRow{Repo: it.Repo, ID: strconv.Itoa(it.Number), Type: adjudication.TypeIssue, Title: it.Title, URL: it.URL, Author: it.Author,
		AuthorTrusted: it.authorTrusted || it.AuthorKind == authorKindHive, Since: it.StageSince}
	if it.Kind == "pr" {
		row.Type, row.Revision, row.AuthorTrusted = adjudication.TypeChange, it.Head, !facts.Untrusted()
	}
	// The rule names one merge kind; the lane's and the row's own are read
	// too, so one flag never hides another.
	kinds := []askpolicy.MergeKind{facts.MergeKind, it.laneMergeKind, askpolicy.MergeKind(it.HumanMergeReason)}
	for _, f := range []struct {
		flag string
		on   bool
	}{
		{autobalance.FlagSecurity, it.SentinelAlert || it.Simple != nil && it.Simple.Security},
		{autobalance.FlagWorkflow, it.WorkflowPath || slices.Contains(kinds, askpolicy.MergeKindWorkflowFiles)},
		{autobalance.FlagProtected, slices.Contains(kinds, askpolicy.MergeKindHumanMergePath)},
		{autobalance.FlagAdopters, slices.Contains(kinds, askpolicy.MergeKindAdoptersFile)},
		{autobalance.FlagRedTeam, it.attrAgent != "" && cfg.IsRedTeamAgent(it.attrAgent)},
		{autobalance.FlagUntrusted, !row.AuthorTrusted},
	} {
		if f.on {
			row.Flags = append(row.Flags, f.flag)
		}
	}
	row.Recommendation = flowRecommendation(claims, it)
	// The page and a bulk approval read the same answer.
	row.Selectable = row.MayApproveTogether(it.WaitingOnYou && it.Simple != nil && it.Simple.Approve == decisionActionApprove)
	return row
}

// flowRecommendation is what the adjudicator says about the item's current
// revision. The board settles the record before the row carries it
// (stageTrackerApplyRecommendations): a record on another revision is void,
// and an approval the hive's own facts refuse was turned into "needs the
// owner" (adjudication.Record.Stands and Refuse), so this only puts the record
// in the row's short form. Failing a record, a verdict the adjudication lane
// delivered on an escalated pull request is read as a recommendation; nil
// while there is neither. None of today's verdicts approves the change:
// repair and de-escalate judge why it got stuck, so they say nothing here. A
// record that can recommend an approval is hivecommons/hive#28737.
func flowRecommendation(claims *clankerLaneClaimStore, it StageTrackerItem) *autobalance.Recommendation {
	if rec := it.Recommendation; rec != nil {
		out := &autobalance.Recommendation{Recommendation: rec.Recommendation, Says: rec.Says, Shadow: rec.Shadow, Reason: rec.Reason, Revision: rec.Revision, By: rec.By, At: rec.At}
		if rec.Requested == adjudication.Approve && len(rec.Refusals) > 0 {
			// The hive refused the approval the adjudicator asked for: the row
			// names the facts that refused it, not the reason it gave.
			why := make([]string, 0, len(rec.Refusals))
			for _, r := range rec.Refusals {
				why = append(why, r.Detail)
			}
			out.Reason = "It asked to approve, and the hive refused: " + strings.Join(why, " ")
		}
		return out
	}
	if it.Kind != "pr" {
		return nil
	}
	said := map[string]string{
		adjudicationOutcomeRecommendClose: "It recommends closing this. Its comment says why.",
		adjudicationOutcomeHandOff:        "Only a person can do the next step. Its comment names it.",
	}
	if r, ok := claims.ruling(it.Repo, it.Number); ok && r.Pending == nil && said[r.Outcome] != "" {
		// Record.Stands decides void: the verdict is about another head.
		judged := adjudication.Record{Type: adjudication.TypeChange, Revision: r.HeadSHA}
		if !judged.Stands(adjudication.TypeChange, it.Head) {
			return nil
		}
		reason := said[r.Outcome]
		if r.Outcome == adjudicationOutcomeHandOff && r.NextStep != "" {
			reason = "Only a person can do the next step: " + r.NextStep
		}
		return &autobalance.Recommendation{Recommendation: adjudication.NeedsOwner, Reason: reason, Revision: r.HeadSHA, By: r.Holder, At: r.At}
	}
	// The adjudicator inside the hive leaves its label and no record.
	outcome := ""
	switch {
	case stageTrackerHasLabel(it.Labels, scheduler.ReviewerRecommendCloseLabel):
		outcome = adjudicationOutcomeRecommendClose
	case stageTrackerHasLabel(it.Labels, scheduler.ReviewerHandoffLabel):
		outcome = adjudicationOutcomeHandOff
	default:
		return nil
	}
	return &autobalance.Recommendation{Recommendation: adjudication.NeedsOwner, Reason: said[outcome]}
}

// approvalPin ties a person's approval to what they saw: the revision, the
// press of the Flow panel's Approve button it belongs to, and what the
// adjudicator had said. The last two are for the audit log.
type approvalPin struct{ Head, Bulk, Adjudicated string }

// flowBulkNameRE is what one press of the Approve button may be called, up to
// 40 letters, digits and hyphens, so a name cannot carry anything into the
// audit detail.
var flowBulkNameRE = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

// flowApprovalMovedHead is the one refusal for an approval whose item has
// newer commits than the head the person judged, shared by the single
// approval's 409 and the bulk path's.
const flowApprovalMovedHead = "Not approved: there are new commits since this was judged. Look at it again."

// flowBulkApproval checks an approval that is one of several given at once.
// The page selects the rows, so the server asks again: each must be one the
// adjudicator recommends approving, at the revision it judged. It returns the
// adjudicator's reason, or why the approval is refused. An approval given on
// its own passes.
func flowBulkApproval(s *Server, repo string, number int, itemType, decision string, body repoItemDecisionRequest) (reason, refusal string, code int) {
	if body.Bulk == "" {
		return "", "", 0
	}
	if !flowBulkNameRE.MatchString(strings.ToLower(body.Bulk)) ||
		decision != repoItemDecisionApprove || itemType != "pr" || strings.TrimSpace(body.Head) == "" || body.OverrideReason != "" {
		return "", "a bulk approval takes pull requests only, each with its head, and overrides nothing", http.StatusBadRequest
	}
	it, ok := s.stageTrackerItemFor(repo, number)
	if !ok || it.Kind != "pr" {
		return "", "Not approved: it is no longer on the board.", http.StatusConflict
	}
	if it.Head != strings.TrimSpace(body.Head) {
		return "", flowApprovalMovedHead, http.StatusConflict
	}
	// A flag does not refuse: a person may tick a flagged row by hand.
	row := flowYourTurnRow(s.deps.Config, s.clankerLaneClaims(), it)
	if !row.Selectable {
		return "", "Not approved: the adjudicator does not recommend approving this now.", http.StatusConflict
	}
	return row.Recommendation.Reason, "", 0
}

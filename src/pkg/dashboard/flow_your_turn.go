package dashboard

import (
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// The Flow panel's "Your turn" list (hivecommons/hive#28692, step 4), read from
// the board. What a recommendation is worth is decided in pkg/autobalance.

// flowYourTurn lists the rows that ask a person. It decides nothing about who
// is asked: it takes the activity monitor's own rows (stageTrackerRowIndices)
// and their own answer (simple.needs_decision). A row that shows a pull request
// is decided on that pull request, as in the monitor.
func flowYourTurn(cfg *config.Config, claims *clankerLaneClaimStore, items []StageTrackerItem) []autobalance.TurnRow {
	key := func(kind, repo string, number int) string {
		return strings.ToLower(repo) + "/" + kind + "#" + strconv.Itoa(number)
	}
	changes := map[string]StageTrackerItem{}
	for _, it := range items {
		if it.Kind == "pr" {
			changes[key("pr", it.Repo, it.Number)] = it
		}
	}
	rows := []autobalance.TurnRow{}
	for _, i := range stageTrackerRowIndices(items) {
		shown := items[i]
		if shown.Simple == nil || !shown.Simple.NeedsDecision {
			continue
		}
		it := shown
		if it.Kind == "issue" && it.Simple.PR != 0 && !it.Simple.Own {
			if change, ok := changes[key("pr", it.Repo, it.Simple.PR)]; ok {
				it = change
			}
		}
		row := flowYourTurnRow(cfg, claims, it)
		row.Key = shown.Repo + "/" + shown.Kind + "#" + strconv.Itoa(shown.Number)
		row.Why = shown.Simple.Why
		row.Selectable = row.MayApproveTogether(shown.Simple.Approve == decisionActionApprove)
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i].Since, rows[j].Since
		return a != nil && (b == nil || a.Before(*b))
	})
	return rows
}

// flowYourTurnRow is one item with its flags and what the adjudicator says
// about its current revision.
func flowYourTurnRow(cfg *config.Config, claims *clankerLaneClaimStore, it StageTrackerItem) autobalance.TurnRow {
	facts := stageTrackerAskFacts(it)
	row := autobalance.TurnRow{Repo: it.Repo, ID: strconv.Itoa(it.Number), Type: autobalance.TurnIssue, Title: it.Title, URL: it.URL, Author: it.Author,
		AuthorTrusted: it.authorTrusted || it.AuthorKind == authorKindHive, Since: it.StageSince}
	if it.Kind == "pr" {
		row.Type, row.Revision, row.AuthorTrusted = autobalance.TurnChange, it.Head, !facts.Untrusted()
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
	row.Recommendation = flowRecommendation(claims, it, facts)
	return row
}

// flowRecommendation reads what the adjudicator records today, the verdict on
// an escalated pull request, as a recommendation; nil while there is none for
// this revision. None of today's verdicts approves the change: repair and
// de-escalate judge why it got stuck, so they say nothing here. A record that
// can recommend an approval is hivecommons/hive#28737.
func flowRecommendation(claims *clankerLaneClaimStore, it StageTrackerItem, facts askpolicy.Facts) *autobalance.Recommendation {
	if it.Kind != "pr" {
		return nil
	}
	said := map[string]string{
		adjudicationOutcomeRecommendClose: "It recommends closing this. Its comment says why.",
		adjudicationOutcomeHandOff:        "Only a person can do the next step. Its comment names it.",
	}
	if rec, ok := claims.ruling(it.Repo, it.Number); ok && rec.Pending == nil && said[rec.Outcome] != "" {
		settled, stands := autobalance.SettleRecommendation(autobalance.Recommendation{
			Recommendation: autobalance.RecommendOwner, Reason: said[rec.Outcome], Revision: rec.HeadSHA, By: rec.Holder, At: rec.At,
		}, autobalance.TurnFacts{
			Revision: it.Head, ReviewFinished: facts.ReviewFinished, ChangeRequest: facts.StandingChangeRequest(), ChecksGreen: facts.CI == askpolicy.CIGreen,
			AICredit: it.CIActivity != nil && slices.ContainsFunc(it.CIActivity.ChecksFailing, github.IsMessageRewriteCheck),
		})
		if !stands {
			return nil
		}
		return &settled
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
	return &autobalance.Recommendation{Recommendation: autobalance.RecommendOwner, Reason: said[outcome]}
}

// approvalPin ties a person's approval to what they saw: the revision, the
// press of the Flow panel's Approve button it belongs to, and what the
// adjudicator had said. The last two are for the audit log.
type approvalPin struct{ Head, Bulk, Adjudicated string }

// flowBulkMaxLen bounds the name of one press of the Approve button.
const flowBulkMaxLen = 40

// flowBulkApproval checks an approval that is one of several given at once.
// The page selects the rows, so the server asks again: each must be one the
// adjudicator recommends approving, at the revision it judged. It returns the
// adjudicator's reason, or why the approval is refused. An approval given on
// its own passes.
func flowBulkApproval(s *Server, repo string, number int, itemType, decision string, body repoItemDecisionRequest) (reason, refusal string, code int) {
	if body.Bulk == "" {
		return "", "", 0
	}
	if len(body.Bulk) > flowBulkMaxLen || strings.Trim(strings.ToLower(body.Bulk), "abcdefghijklmnopqrstuvwxyz0123456789-") != "" ||
		decision != repoItemDecisionApprove || itemType != "pr" || strings.TrimSpace(body.Head) == "" || body.OverrideReason != "" {
		return "", "a bulk approval takes pull requests only, each with its head, and overrides nothing", http.StatusBadRequest
	}
	it, ok := s.stageTrackerItemFor(repo, number)
	if !ok || it.Kind != "pr" {
		return "", "Not approved: it is no longer on the board.", http.StatusConflict
	}
	if it.Head != strings.TrimSpace(body.Head) {
		return "", "Not approved: there are new commits since this was judged. Look at it again.", http.StatusConflict
	}
	row := flowYourTurnRow(s.deps.Config, s.clankerLaneClaims(), it)
	if !row.MayApproveTogether(true) {
		return "", "Not approved: the adjudicator does not recommend approving this now.", http.StatusConflict
	}
	return row.Recommendation.Reason, "", 0
}

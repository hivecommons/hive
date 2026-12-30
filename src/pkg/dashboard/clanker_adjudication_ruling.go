package dashboard

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/stallfallback"
)

// One ruling per pull request per head (hivecommons/hive#26540).
//
// The adjudication lane's rows come from the hive's work file, which a merge
// eligibility pass rewrites from an enumeration taken minutes earlier. The
// verdict label that takes a row out of the lane is therefore not seen for up
// to two passes, and neither is a merge. Until then the lane kept handing out
// the same pull request and every worker posted another verdict comment.
//
// A delivered verdict is now recorded against its head in the lane claim
// ledger, beside the fix lanes' nothing-to-push outcomes
// (clanker_lane_no_work.go), and the lane reads that record before it offers,
// grants or delivers anything. The pull request's own state is read from the
// forge when a claim is taken and when a verdict arrives; the listing uses
// what the hive already knows and makes no forge call.

const (
	// withheldReasonAdjudicated: a verdict on this head was already delivered.
	withheldReasonAdjudicated = "adjudicated_at_head"
	// adjudicationRefusalClosed: the pull request closed or merged. It is the
	// withheld_reason of a refused claim and the reason_code of a refused
	// verdict; a closed pull request has no withheld row.
	adjudicationRefusalClosed = "pull_request_closed"
	// adjudicationStatusRuled is the release status of a verdict refused
	// because the head already has one.
	adjudicationStatusRuled = "already_ruled"

	// adjudicationClosedWindow is how long a closed pull request found by a
	// forge read stays out of the lane without another read. It covers the
	// work file's lag; a reopened pull request returns after it.
	adjudicationClosedWindow = 30 * time.Minute
	// adjudicationReadTimeout bounds the forge read of one claim or verdict.
	adjudicationReadTimeout = 15 * time.Second
	// adjudicationReadRetry is the Retry-After of a claim whose pull request
	// could not be read.
	adjudicationReadRetry = 30 * time.Second
	// adjudicationRecordAttempts is how often a ruling is written before the
	// hive gives up on a ledger another process keeps locked. Each attempt
	// waits up to clankerLaneClaimLockWait.
	adjudicationRecordAttempts = 3
)

// errAdjudicationLabelsFailed marks a delivery whose comment was posted and
// whose labels were not.
var errAdjudicationLabelsFailed = errors.New("the verdict comment was posted but its labels were not")

// clankerLaneRuling is one adjudication verdict recorded on a pull request
// head.
type clankerLaneRuling struct {
	// HeadSHA is the pull request's head when the verdict was delivered.
	HeadSHA string `json:"head_sha"`
	// ListedHead is the head the lane listed at that moment. After a repair
	// the work file still names the head from before the push, which is not a
	// new head.
	ListedHead string    `json:"listed_head,omitempty"`
	Outcome    string    `json:"outcome"`
	Holder     string    `json:"holder"`
	At         time.Time `json:"at"`
	// Pending is set while the comment is posted and the labels are not. The
	// row stays on offer then, and the next verdict finishes these labels
	// instead of posting a second comment.
	Pending *clankerLanePendingRuling `json:"pending,omitempty"`
}

// clankerLanePendingRuling is what is left to write of a ruling.
type clankerLanePendingRuling struct {
	AddLabels      []string `json:"add_labels,omitempty"`
	RemoveLabels   []string `json:"remove_labels,omitempty"`
	NeedsHumanKept string   `json:"needs_human_kept,omitempty"`
}

// covers reports whether head is one the ruling stands for. An unknown head
// is covered: silence is not a new head.
func (rec clankerLaneRuling) covers(head string) bool {
	head = strings.TrimSpace(head)
	return head == "" || strings.EqualFold(head, rec.HeadSHA) ||
		(rec.ListedHead != "" && strings.EqualFold(head, rec.ListedHead))
}

// ruling returns the recorded ruling on repo#number, whatever its head.
func (st *clankerLaneClaimStore) ruling(repo string, number int) (clankerLaneRuling, bool) {
	if st == nil {
		return clankerLaneRuling{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	rec, ok := st.rulings[clankerLaneNoWorkKey(repo, number)]
	return rec, ok
}

// recordRuling stores rec for repo#number and reports whether it is durable.
// A write that finds the ledger locked is tried again: a ruling kept only in
// memory is lost on the next read of the file, and the verdict would repeat.
func (st *clankerLaneClaimStore) recordRuling(repo string, number int, rec clankerLaneRuling) bool {
	rec.HeadSHA = strings.TrimSpace(rec.HeadSHA)
	if st == nil || rec.HeadSHA == "" {
		return false
	}
	for attempt := 0; attempt < adjudicationRecordAttempts; attempt++ {
		if st.tryRecordRuling(repo, number, rec) {
			return true
		}
	}
	return false
}

func (st *clankerLaneClaimStore) tryRecordRuling(repo string, number int, rec clankerLaneRuling) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	unlockLedger := st.lockLedgerLocked()
	if unlockLedger != nil {
		defer unlockLedger()
	}
	if st.rulings == nil {
		st.rulings = map[string]clankerLaneRuling{}
	}
	rec.At = st.now()
	st.rulings[clankerLaneNoWorkKey(repo, number)] = rec
	for len(st.rulings) > clankerLaneNoWorkMax {
		oldest, found := "", false
		for key, r := range st.rulings {
			if !found || r.At.Before(st.rulings[oldest].At) {
				oldest, found = key, true
			}
		}
		delete(st.rulings, oldest)
	}
	st.persistLocked()
	return unlockLedger != nil || st.path == ""
}

// adjudicationListedAtFunc is when the lane's work file was last written; a
// test seam.
var adjudicationListedAtFunc = scheduler.ReviewerLaneListedAt

// adjudicationRuled returns the ruling that stands on repo#number at head: a
// complete verdict on this head, with no fresh escalation since.
func (s *Server) adjudicationRuled(repo string, number int, head string) (clankerLaneRuling, bool) {
	repo = s.canonicalLaneRepo(repo)
	rec, ok := s.clankerLaneClaims().ruling(repo, number)
	if !ok || rec.Pending != nil || !rec.covers(head) || s.adjudicationEscalatedSince(repo, number, rec.At) {
		return clankerLaneRuling{}, false
	}
	return rec, true
}

// adjudicationEscalatedSince reports whether the hive recorded a new
// needs-human on repo#number after at, and the work file was written after
// that. The second half keeps the old file, whose labels predate the verdict,
// from offering a pull request that already carries a verdict label.
func (s *Server) adjudicationEscalatedSince(repo string, number int, at time.Time) bool {
	escalated, ok := escalation.Load(ownershipEscalationLedgerPath).LabelAppliedAt(repo, number)
	return ok && escalated.After(at) && adjudicationListedAtFunc().After(escalated)
}

// adjudicationListedHead is the head the lane's work file lists for
// repo#number, "" when it lists none.
func (s *Server) adjudicationListedHead(repo string, number int) string {
	rows, _ := adjudicationRowsFunc()
	want := normalizeClankerLaneRepo(repo)
	for _, row := range rows {
		if row.Number == number && laneRepoMatches(row.Repo, want) {
			return row.HeadSHA
		}
	}
	return ""
}

// noteAdjudicationClosed remembers a pull request a forge read found closed.
func (st *clankerLaneClaimStore) noteAdjudicationClosed(repo string, number int, at time.Time) {
	st.adjudicationClosed.Store(clankerLaneNoWorkKey(repo, number), at)
}

// adjudicationClosedNoted reports a pull request noted closed within
// adjudicationClosedWindow of now.
func (st *clankerLaneClaimStore) adjudicationClosedNoted(repo string, number int, now time.Time) bool {
	if st == nil {
		return false
	}
	key := clankerLaneNoWorkKey(repo, number)
	v, ok := st.adjudicationClosed.Load(key)
	if !ok {
		return false
	}
	if at, _ := v.(time.Time); now.Sub(at) < adjudicationClosedWindow {
		return true
	}
	st.adjudicationClosed.Delete(key)
	return false
}

// adjudicationPRClosed reports whether the hive already knows repo#number is
// closed or merged: the merged ledger, a recent claim's forge read, the
// webhook-fed forge cache, then the recently closed list. It makes no forge
// call, so the listing can ask it for every row.
func (s *Server) adjudicationPRClosed(repo string, number int, now time.Time) bool {
	repo = s.canonicalLaneRepo(repo)
	if s.mergedLedger().Has(repo, number) || s.clankerLaneClaims().adjudicationClosedNoted(repo, number, now) {
		return true
	}
	if s.contributeHub != nil {
		if open, known := s.contributeHub.prOpenStateFor(repo, number, stagelabels.Record{}, false, time.Time{}); known {
			return !open
		}
	}
	for _, closed := range s.stageTrackerRecentlyClosed(now) {
		if closed.Number == number && strings.EqualFold(closed.Repo, repo) {
			return true
		}
	}
	return false
}

// adjudicationPullStateFunc replaces the forge read of a pull request's state
// and head in tests; nil in production.
var adjudicationPullStateFunc func(ctx context.Context, repo string, number int) (open bool, head string, err error)

// adjudicationPullState reads repo#number from the forge. A hive with no
// forge client answers from what it holds: open unless it knows better, at
// the listed head. It cannot deliver a verdict either.
func (s *Server) adjudicationPullState(ctx context.Context, repo string, number int) (open bool, head string, err error) {
	read := adjudicationPullStateFunc
	if read == nil {
		if s.deps == nil || s.deps.GHClient == nil {
			return !s.adjudicationPRClosed(repo, number, time.Now()), s.adjudicationListedHead(repo, number), nil
		}
		read = s.deps.GHClient.PullRequestOpenHead
	}
	ctx, cancel := context.WithTimeout(ctx, adjudicationReadTimeout)
	defer cancel()
	open, head, err = read(ctx, repo, number)
	if err == nil && !open {
		if claims := s.clankerLaneClaims(); claims != nil {
			claims.noteAdjudicationClosed(repo, number, time.Now())
		}
	}
	return open, strings.TrimSpace(head), err
}

const adjudicationClosedSentence = "the pull request is closed or merged, so there is nothing left to adjudicate"

func adjudicationRuledSentence(rec clankerLaneRuling) string {
	return "this head already has an adjudication verdict (" + rec.Outcome + ", " + rec.At.UTC().Format(time.RFC3339) +
		"); it is offered again when its head changes or the hive escalates it afresh"
}

// refuseAdjudicationClaim refuses a claim on a pull request that is closed or
// whose current head was already ruled on, and reports whether it wrote the
// answer. The work file cannot say either for minutes after the fact, so the
// pull request is read here. A failed read refuses the claim too: granting it
// would spend a turn on a pull request that may be gone.
func (s *Server) refuseAdjudicationClaim(w http.ResponseWriter, r *http.Request, role, repo string, number int) bool {
	open, head, err := s.adjudicationPullState(r.Context(), repo, number)
	if err != nil {
		writeWorkerRouteFailure(w, r, http.StatusServiceUnavailable, workerRouteReasonPullRequestUnreadable,
			"the pull request could not be read from the forge, so the claim was neither taken nor refused", err.Error(), adjudicationReadRetry)
		return true
	}
	withheld, reason := "", ""
	if !open {
		withheld, reason = adjudicationRefusalClosed, adjudicationClosedSentence
	} else if rec, ruled := s.adjudicationRuled(repo, number, head); ruled {
		withheld, reason = withheldReasonAdjudicated, adjudicationRuledSentence(rec)
	}
	if withheld == "" {
		return false
	}
	writeClaimResult(w, "not_in_lane", clankerLaneClaim{}, nil, map[string]any{
		"role": role, "repo": repo, "number": number, "withheld_reason": withheld, "reason": reason,
	})
	return true
}

// refuseAdjudicationVerdict answers a verdict that will not be recorded and
// frees the caller's claim: there is nothing left for its holder to do.
func (s *Server) refuseAdjudicationVerdict(w http.ResponseWriter, r *http.Request, role, repo, holder string, req clankerRoleClaimRequest, status, code, sentence string) {
	noteWorkerRouteReason(r, code, sentence)
	s.clankerLaneClaims().ReleaseWithOutcome(role, repo, req.Number, holder, req.Outcome, code, "")
	s.logger.Info("[clanker-lane] adjudication verdict refused; nothing written",
		"repo", repo, "number", req.Number, "holder", holder, "outcome", req.Outcome, "reason", code)
	msg := "verdict refused, nothing was written: " + sentence
	writeJSONStatus(w, http.StatusConflict, map[string]any{
		"ok": false, "status": status, workerRouteReasonField: code, "error": msg, "reason": msg,
		"role": role, "repo": repo, "number": req.Number,
	})
}

// pendingAdjudicationVerdict is the unfinished half of a ruling on head: the
// labels of a verdict whose comment is already on the pull request.
func (s *Server) pendingAdjudicationVerdict(repo string, number int, head string) (clankerLaneRuling, adjudicationVerdict, bool) {
	rec, ok := s.clankerLaneClaims().ruling(repo, number)
	if !ok || rec.Pending == nil || !rec.covers(head) {
		return clankerLaneRuling{}, adjudicationVerdict{}, false
	}
	return rec, adjudicationVerdict{
		Outcome: rec.Outcome, AddLabels: rec.Pending.AddLabels, RemoveLabels: rec.Pending.RemoveLabels,
		NeedsHumanKept: rec.Pending.NeedsHumanKept,
	}, true
}

// recordAdjudicationRuling writes the ruling to the claim ledger. pending
// marks a verdict whose labels are still to be written.
func (s *Server) recordAdjudicationRuling(repo string, number int, rec clankerLaneRuling, v adjudicationVerdict, pending bool) {
	rec.Pending = nil
	if pending {
		rec.Pending = &clankerLanePendingRuling{AddLabels: v.AddLabels, RemoveLabels: v.RemoveLabels, NeedsHumanKept: v.NeedsHumanKept}
	}
	if !s.clankerLaneClaims().recordRuling(repo, number, rec) {
		s.logger.Error("[clanker-lane] adjudication ruling not recorded; the lane may offer this head again",
			"repo", repo, "number", number, "head", rec.HeadSHA, "outcome", rec.Outcome)
	}
}

// holdAdjudicatedStall makes a verdict that lifted needs-human final for the
// stall fallback on this head: every reason on record that would have asked a
// person is marked lifted, as the fallback's own lift does (#25831). Without
// it a reason whose budget ran out while needs-human was already on the pull
// request escalated again on the next sweep (hivecommons/hive#26348). A new
// head, or a reason that was not on record, still escalates.
func (s *Server) holdAdjudicatedStall(repo string, number int, head string, now time.Time) {
	store := s.stageStoreOrShared()
	key := stagelabels.Key(repo, number)
	rec, ok := store.Get(key)
	if !ok || head == "" {
		return
	}
	for _, reason := range stallfallback.PersonReasons(rec, head) {
		store.NoteStallFallback(key, reason, head, stagelabels.StallActionNeedsHumanLifted, "",
			stallfallback.Cycles(rec.History, reason, head), now)
	}
}

// The Flow panel's "Your turn" list (hivecommons/hive#28692, step 4), read from
// the board. What a recommendation is worth is decided in pkg/autobalance.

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
	// The page and a bulk approval read the same answer.
	row.Selectable = row.MayApproveTogether(it.WaitingOnYou && it.Simple != nil && it.Simple.Approve == decisionActionApprove)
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
			AICredit: it.CIActivity != nil && slices.ContainsFunc(it.CIActivity.ChecksFailing, github.IsAICreditCheck),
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
	if len(body.Bulk) > flowBulkMaxLen || strings.Trim(strings.ToLower(body.Bulk), "abcdefghijklmnopqrstuvwxyz0123456789-") != "" ||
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

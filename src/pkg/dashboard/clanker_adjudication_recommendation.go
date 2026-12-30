package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/prosefilter"
	"github.com/hivecommons/hive/pkg/review"
)

// The adjudicator's recommendation on an item that asks a person
// (hivecommons/hive#28737, part of #28692).
//
// The Flow card's "Your turn" section shows, beside every item that asks a
// person, what the adjudicator recommends, and lets a person approve the
// recommended ones together. This file is the record it reads: one per item,
// the newest wins, kept in the lane claim ledger beside the rulings so a
// restart keeps it.
//
// The record is written through one route, POST
// /api/contribute/role-work/recommendation, by a caller whose verified login
// holds a role that resolves to the adjudication lane. The record's `by` is
// that role and its `login` the verified login; neither is read from the
// body. The lane's level gate applies: below scheduler.ReviewerLaneMinACMMLevel
// the route refuses.
//
// Writing a recommendation writes nothing to the forge: no label, no comment,
// no push. The four verdicts of the escalated-PR lane are unchanged.
//
// The server checks an `approve` itself, when the record arrives and again
// when the stage tracker reads it. The adjudicator's text cannot switch the
// checks off. A refused `approve` is stored as `needs-owner` with the reason
// the server found:
//
//   - the hive's review of that head is not an approval (it requests
//     changes, or names a finding a person must answer), or a person's change
//     request stands on the pull request;
//   - there is no finished review of that head;
//   - a commit on the pull request carries an AI credit line (a disclosure
//     line in the description is fine);
//   - the head (for an issue, its text) cannot be read, or is not the one
//     judged.
//
// A record is void, and not shown, when the head changes (for an issue, when
// its text changes), or when the item no longer asks a person.

// The recommendations an adjudicator may record.
const (
	recommendationApprove    = "approve"
	recommendationSendBack   = "send-back"
	recommendationHold       = "hold"
	recommendationNeedsOwner = "needs-owner"
)

// Why the server stored an `approve` as `needs-owner`. The code travels as
// refused_code; the sentence leads the stored reason.
const (
	recommendationRefusedReviewBlocks   = "review_blocks"
	recommendationRefusedPersonChanges  = "person_changes_requested"
	recommendationRefusedNoReview       = "no_finished_review"
	recommendationRefusedAICredit       = "ai_credit_commit"
	recommendationRefusedHeadUnreadable = "head_unreadable"
	recommendationRefusedHeadMoved      = "head_not_judged"
)

// recommendationReasonMax bounds the stored reason and note: one or two plain
// sentences, not a review.
const recommendationReasonMax = 600

// adjudicationRecommendation is one recorded recommendation, in the wire
// shape GET /api/stage-tracker carries as `recommendation`.
type adjudicationRecommendation struct {
	Repo           string `json:"repo"`
	Number         int    `json:"number"`
	Type           string `json:"type"`
	Recommendation string `json:"recommendation"`
	Reason         string `json:"reason"`
	// Note is what a send-back sends to the author.
	Note string `json:"note,omitempty"`
	// HeadSHA is the pull request head that was read; BodyDigest stands in
	// for it on an issue.
	HeadSHA    string `json:"head_sha,omitempty"`
	BodyDigest string `json:"body_digest,omitempty"`
	// By is the adjudicating role, Login the verified login that holds it.
	By    string    `json:"by"`
	Login string    `json:"login,omitempty"`
	At    time.Time `json:"at"`
	// Requested is what the adjudicator asked for when the server stored
	// something else; RefusedCode says why.
	Requested   string `json:"requested,omitempty"`
	RefusedCode string `json:"refused_code,omitempty"`
}

// isRecommendation reports whether v is one of the four recommendations.
func isRecommendation(v string) bool {
	switch v {
	case recommendationApprove, recommendationSendBack, recommendationHold, recommendationNeedsOwner:
		return true
	}
	return false
}

// recommendationFor returns the stored record on repo#number, void or not.
func (st *clankerLaneClaimStore) recommendationFor(repo string, number int) (adjudicationRecommendation, bool) {
	if st == nil {
		return adjudicationRecommendation{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	rec, ok := st.recommendations[clankerLaneNoWorkKey(repo, number)]
	return rec, ok
}

// recordRecommendation stores rec, replacing any earlier one on the item, and
// reports whether it is durable. A locked ledger is tried again, as a ruling
// is.
func (st *clankerLaneClaimStore) recordRecommendation(rec adjudicationRecommendation) bool {
	if st == nil {
		return false
	}
	for attempt := 0; attempt < adjudicationRecordAttempts; attempt++ {
		if st.tryRecordRecommendation(rec) {
			return true
		}
	}
	return false
}

func (st *clankerLaneClaimStore) tryRecordRecommendation(rec adjudicationRecommendation) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	unlockLedger := st.lockLedgerLocked()
	if unlockLedger != nil {
		defer unlockLedger()
	}
	if st.recommendations == nil {
		st.recommendations = map[string]adjudicationRecommendation{}
	}
	if rec.At.IsZero() {
		rec.At = st.now()
	}
	st.recommendations[clankerLaneNoWorkKey(rec.Repo, rec.Number)] = rec
	for len(st.recommendations) > clankerLaneNoWorkMax {
		oldest, found := "", false
		for key, r := range st.recommendations {
			if !found || r.At.Before(st.recommendations[oldest].At) {
				oldest, found = key, true
			}
		}
		delete(st.recommendations, oldest)
	}
	st.persistLocked()
	return unlockLedger != nil || st.path == ""
}

// recommendationRow is the part of a stage-tracker row the route reads: the
// set of items that ask a person comes from the tracker's own answer, not
// from a second rule.
type recommendationRow struct {
	Repo               string   `json:"repo"`
	Number             int      `json:"number"`
	Kind               string   `json:"kind"`
	Head               string   `json:"head"`
	ChangesRequestedBy []string `json:"changes_requested_by"`
	Simple             *struct {
		NeedsDecision bool `json:"needs_decision"`
	} `json:"simple"`
}

func (r recommendationRow) asks() bool { return r.Simple != nil && r.Simple.NeedsDecision }

// recommendationRowFunc replaces the stage-tracker read in tests; nil in
// production.
var recommendationRowFunc func(ctx context.Context, repo string, number int) (recommendationRow, bool, error)

// recommendationTrackerRow finds repo#number in the stage tracker's latest
// answer.
// A stale answer is used rather than building one in the request.
func (s *Server) recommendationTrackerRow(ctx context.Context, repo string, number int) (recommendationRow, bool, error) {
	if recommendationRowFunc != nil {
		return recommendationRowFunc(ctx, repo, number)
	}
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		return recommendationRow{}, false, fmt.Errorf("the hive has not built its stage tracker since it started")
	}
	body, _, _, _ := s.stageTrackerPayloadFrom(ctx, status, mergedLedgerNow().UTC(), false, true)
	if body == nil {
		return recommendationRow{}, false, fmt.Errorf("the stage tracker could not be read")
	}
	var resp struct {
		Items []recommendationRow `json:"items"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return recommendationRow{}, false, fmt.Errorf("the stage tracker could not be decoded: %w", err)
	}
	want := normalizeClankerLaneRepo(repo)
	for _, row := range resp.Items {
		if row.Number == number && laneRepoMatches(row.Repo, want) {
			return row, true, nil
		}
	}
	return recommendationRow{}, false, nil
}

// recommendationHeadReviewFunc replaces the review artifact read in tests;
// nil in production. found is false when no review of head is recorded.
var recommendationHeadReviewFunc func(repo string, number int, head string) (verdict string, found bool)

// recommendationHeadReview is the hive's review verdict on exactly head, with
// no fallback to an older head.
func recommendationHeadReview(repo string, number int, head string) (string, bool) {
	if recommendationHeadReviewFunc != nil {
		return recommendationHeadReviewFunc(repo, number, head)
	}
	art, err := review.LoadArtifact("")
	if err != nil {
		return "", false
	}
	atHead := stageTrackerVerdictLookup(&art)
	if a, ok := atHead(repo, number, head); ok {
		return string(a.Verdict), true
	}
	if _, short, _ := strings.Cut(repo, "/"); short != "" {
		if a, ok := atHead(short, number, head); ok {
			return string(a.Verdict), true
		}
	}
	return "", false
}

// recommendationCommitMessagesFunc replaces the forge read of a pull
// request's commit messages in tests; nil in production.
var recommendationCommitMessagesFunc func(ctx context.Context, repo string, number int) ([]string, error)

func (s *Server) recommendationCommitMessages(ctx context.Context, repo string, number int) ([]string, error) {
	if recommendationCommitMessagesFunc != nil {
		return recommendationCommitMessagesFunc(ctx, repo, number)
	}
	if s.deps == nil || s.deps.GHClient == nil {
		return nil, fmt.Errorf("the hive has no forge client to read the commits with")
	}
	ctx, cancel := context.WithTimeout(ctx, adjudicationReadTimeout)
	defer cancel()
	commits, err := s.deps.GHClient.ListPRCommits(ctx, repo, number)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(commits))
	for _, c := range commits {
		out = append(out, c.Message)
	}
	return out, nil
}

// recommendationIssueTextFunc replaces the forge read of an issue's title and
// body in tests; nil in production.
var recommendationIssueTextFunc func(ctx context.Context, repo string, number int) (title, body string, err error)

func (s *Server) recommendationIssueDigest(ctx context.Context, repo string, number int) (string, error) {
	read := recommendationIssueTextFunc
	if read == nil {
		if s.deps == nil || s.deps.GHClient == nil {
			return "", fmt.Errorf("the hive has no forge client to read the issue with")
		}
		read = func(ctx context.Context, repo string, number int) (string, string, error) {
			snap, err := s.deps.GHClient.ReadIssueSnapshot(ctx, repo, number)
			return snap.Title, snap.Body, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, adjudicationReadTimeout)
	defer cancel()
	title, body, err := read(ctx, repo, number)
	if err != nil {
		return "", err
	}
	return review.PullRequestBodyDigest(title, body), nil
}

// approveRefusedOnPR is the first rule an approval of head breaks on a pull
// request whose stage-tracker row is row, from what the hive holds about that
// head: "" when none does. reviewVerdict and reviewFound are the hive's
// review of head.
func approveRefusedOnPR(row recommendationRow, reviewVerdict string, reviewFound bool) (code, sentence string) {
	switch {
	case len(row.ChangesRequestedBy) > 0:
		return recommendationRefusedPersonChanges, "a person's change request stands on this pull request (" + strings.Join(row.ChangesRequestedBy, ", ") + ")"
	case !reviewFound || reviewVerdict == "" || reviewVerdict == string(review.VerdictIncomplete):
		return recommendationRefusedNoReview, "the hive has no finished review of this head"
	case reviewVerdict != string(review.VerdictApprove):
		return recommendationRefusedReviewBlocks, "the hive's review of this head is " + reviewVerdict + ", not an approval"
	}
	return "", ""
}

// commitsCarryAICredit reports the first AI credit line among messages.
func commitsCarryAICredit(messages []string) (string, bool) {
	for _, msg := range messages {
		if lines := prosefilter.AIAttributionLines(msg); len(lines) > 0 {
			return strings.TrimSpace(lines[0]), true
		}
	}
	return "", false
}

// refuseApprove turns an approval into needs-owner with the server's reason.
func refuseApprove(rec *adjudicationRecommendation, code, sentence string) {
	if rec.Recommendation != recommendationApprove || code == "" {
		return
	}
	rec.Requested, rec.RefusedCode = rec.Recommendation, code
	rec.Recommendation, rec.Note = recommendationNeedsOwner, ""
	rec.Reason = clipRecommendationText("Hive did not record an approval: " + sentence + ". Adjudicator: " + rec.Reason)
}

func clipRecommendationText(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > recommendationReasonMax {
		s = string(r[:recommendationReasonMax-1]) + "…"
	}
	return s
}

// recommendationRequest is the route's body. Who wrote it is not in it.
type recommendationRequest struct {
	Role           string `json:"role"`
	Repo           string `json:"repo"`
	Number         int    `json:"number"`
	Type           string `json:"type"`
	Recommendation string `json:"recommendation"`
	Reason         string `json:"reason"`
	Note           string `json:"note"`
	HeadSHA        string `json:"head_sha"`
	BodyDigest     string `json:"body_digest"`
}

// handleAdjudicationRecommendation serves POST
// /api/contribute/role-work/recommendation.
func (s *Server) handleAdjudicationRecommendation(w http.ResponseWriter, r *http.Request) {
	var req recommendationRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid recommendation JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	username, role, ok := s.gateRoleWorkCaller(w, r, req.Role)
	if !ok {
		return
	}
	if lane := resolveClankerLane(s.laneConfig(), role); lane.Kind != clankerLaneAdjudication {
		jsonError(w, "only an adjudicator records a recommendation: role "+role+" does not work the adjudication lane", http.StatusForbidden)
		return
	}
	if dormant := s.adjudicationLaneDormantReason(); dormant != "" {
		jsonError(w, dormant, http.StatusConflict)
		return
	}
	rec, err := s.validateRecommendationRequest(req)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	rec.By, rec.Login = role, username
	row, found, err := s.recommendationTrackerRow(r.Context(), rec.Repo, rec.Number)
	if err != nil {
		writeWorkerRouteFailure(w, r, http.StatusServiceUnavailable, workerRouteReasonPullRequestUnreadable,
			"the stage tracker could not be read, so nothing was recorded", err.Error(), adjudicationReadRetry)
		return
	}
	if !found || !row.asks() || !strings.EqualFold(row.Kind, rec.Type) {
		writeJSONStatus(w, http.StatusConflict, map[string]any{
			"ok": false, "status": "not_asking", "repo": rec.Repo, "number": rec.Number,
			"error": "this item does not ask a person right now, so there is nothing to recommend and nothing was recorded",
		})
		return
	}
	s.checkRecommendation(r.Context(), &rec, row)
	store := s.clankerLaneClaims()
	rec.At = store.now()
	if !store.recordRecommendation(rec) {
		s.logger.Error("[clanker-lane] adjudication recommendation not recorded durably",
			"repo", rec.Repo, "number", rec.Number, "recommendation", rec.Recommendation)
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "status": "not_durable", "repo": rec.Repo, "number": rec.Number,
			"error": "the recommendation could not be written to the lane ledger, so it may be lost on restart; send it again",
		})
		return
	}
	s.logger.Info("[clanker-lane] adjudication recommendation recorded",
		"repo", rec.Repo, "number", rec.Number, "by", rec.By, "login", rec.Login,
		"recommendation", rec.Recommendation, "requested", rec.Requested, "refused_code", rec.RefusedCode)
	writeJSONStatus(w, http.StatusOK, map[string]any{"ok": true, "status": "recorded", "recommendation": rec})
}

// validateRecommendationRequest checks the body's shape and returns the
// record it asks for, before anything is read from the forge.
func (s *Server) validateRecommendationRequest(req recommendationRequest) (adjudicationRecommendation, error) {
	rec := adjudicationRecommendation{
		Repo:           s.canonicalLaneRepo(strings.TrimSpace(req.Repo)),
		Number:         req.Number,
		Type:           strings.ToLower(strings.TrimSpace(req.Type)),
		Recommendation: strings.ToLower(strings.TrimSpace(req.Recommendation)),
		Reason:         clipRecommendationText(github.SanitizeWorkerSuppliedText(req.Reason)),
		Note:           clipRecommendationText(github.SanitizeWorkerSuppliedText(req.Note)),
		HeadSHA:        strings.TrimSpace(req.HeadSHA),
		BodyDigest:     strings.ToLower(strings.TrimSpace(req.BodyDigest)),
	}
	switch {
	case rec.Repo == "" || rec.Number <= 0:
		return rec, fmt.Errorf("a recommendation needs repo and a positive number")
	case rec.Type != "pr" && rec.Type != "issue":
		return rec, fmt.Errorf("type must be pr or issue")
	case !isRecommendation(rec.Recommendation):
		return rec, fmt.Errorf("recommendation must be one of %s, %s, %s or %s",
			recommendationApprove, recommendationSendBack, recommendationHold, recommendationNeedsOwner)
	case rec.Reason == "":
		return rec, fmt.Errorf("a recommendation needs its reason: one or two plain sentences")
	case rec.Recommendation == recommendationSendBack && rec.Note == "":
		return rec, fmt.Errorf("a send-back needs note: what to send the author")
	case rec.Type == "pr" && rec.HeadSHA == "":
		return rec, fmt.Errorf("a recommendation on a pull request needs head_sha: the head that was read")
	case rec.Type == "issue" && rec.BodyDigest == "":
		return rec, fmt.Errorf("a recommendation on an issue needs body_digest: the digest of the text that was read")
	}
	if rec.Recommendation != recommendationSendBack {
		rec.Note = ""
	}
	if rec.Type == "pr" {
		rec.BodyDigest = ""
	} else {
		rec.HeadSHA = ""
	}
	return rec, nil
}

// checkRecommendation applies the server's checks to an approval as it
// arrives. Every other recommendation is stored as given.
func (s *Server) checkRecommendation(ctx context.Context, rec *adjudicationRecommendation, row recommendationRow) {
	if rec.Recommendation != recommendationApprove {
		return
	}
	if rec.Type == "issue" {
		digest, err := s.recommendationIssueDigest(ctx, rec.Repo, rec.Number)
		switch {
		case err != nil:
			refuseApprove(rec, recommendationRefusedHeadUnreadable, "the issue's text could not be read")
		case !strings.EqualFold(digest, rec.BodyDigest):
			refuseApprove(rec, recommendationRefusedHeadMoved, "the issue's text is not the text that was judged")
		}
		return
	}
	open, head, err := s.adjudicationPullState(ctx, rec.Repo, rec.Number)
	switch {
	case err != nil || !open || head == "":
		refuseApprove(rec, recommendationRefusedHeadUnreadable, "the pull request's head could not be read")
		return
	case !review.SameHeadSHA(head, rec.HeadSHA):
		refuseApprove(rec, recommendationRefusedHeadMoved, "the pull request's head is "+head+", not the head that was judged")
		return
	}
	verdict, found := recommendationHeadReview(rec.Repo, rec.Number, head)
	if code, sentence := approveRefusedOnPR(row, verdict, found); code != "" {
		refuseApprove(rec, code, sentence)
		return
	}
	messages, err := s.recommendationCommitMessages(ctx, rec.Repo, rec.Number)
	if err != nil {
		refuseApprove(rec, recommendationRefusedHeadUnreadable, "the pull request's commits could not be read")
		return
	}
	if line, credited := commitsCarryAICredit(messages); credited {
		refuseApprove(rec, recommendationRefusedAICredit, "a commit on this pull request carries an AI credit line ("+line+")")
	}
}

// stageTrackerApplyRecommendations sets `recommendation` on every row that
// asks a person and has a standing record. A record whose head (for an
// issue, whose text) is not the row's, or whose row no longer asks, is void
// and left off. An approval is checked again against what the row says now:
// one that a check refuses reads as needs-owner. Rows are those of one
// settled build; nothing here calls the forge.
func (s *Server) stageTrackerApplyRecommendations(items []StageTrackerItem) {
	claims := s.clankerLaneClaims()
	if claims == nil {
		return
	}
	for i := range items {
		it := &items[i]
		if it.Simple == nil || !it.Simple.NeedsDecision {
			continue
		}
		rec, ok := claims.recommendationFor(s.canonicalLaneRepo(it.Repo), it.Number)
		if !ok || !recommendationStands(rec, *it) {
			continue
		}
		if rec.Recommendation == recommendationApprove && rec.Type == "pr" {
			row := recommendationRow{ChangesRequestedBy: it.ChangesRequestedBy}
			if code, sentence := approveRefusedOnPR(row, it.headReviewVerdict, it.headReviewVerdict != ""); code != "" {
				refuseApprove(&rec, code, sentence)
			}
		}
		out := rec
		it.Recommendation = &out
	}
}

// recommendationStands reports whether rec is about the row as it is now.
func recommendationStands(rec adjudicationRecommendation, it StageTrackerItem) bool {
	if !strings.EqualFold(rec.Type, it.Kind) {
		return false
	}
	if rec.Type == "issue" {
		return it.bodyDigest != "" && strings.EqualFold(rec.BodyDigest, it.bodyDigest)
	}
	return it.Head != "" && review.SameHeadSHA(rec.HeadSHA, it.Head)
}

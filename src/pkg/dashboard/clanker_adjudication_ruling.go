package dashboard

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/escalation"
	ghpkg "github.com/hivecommons/hive/pkg/github"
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
	// NextStep is the maintainer's step the verdict named: its comment's
	// first line after the hand-off prefix. The delegated decider shows it
	// when it leaves the step to a person (hivecommons/hive#28783); records
	// written before the field existed carry none and the decider falls back
	// to the standing comment's own wording.
	NextStep string `json:"next_step,omitempty"`
	// NeedsHumanKept is why the verdict left needs-human in place (an
	// adjudicationKept* code); "" when it lifted the hold or never kept one.
	// The delegated decider reads it to refuse carrying out a confirmation
	// whose hold the verdict does not leave the hive's own
	// (hivecommons/hive#28783); records written before the field existed
	// carry none and are not confirmable either.
	NeedsHumanKept string `json:"needs_human_kept,omitempty"`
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

// adjudicationVerdictNextStep is the maintainer's step a verdict comment
// names: the text after the hand-off prefix on its first non-blank line, ""
// when the comment opens with something else (a verdict that lifted
// needs-human posts no step).
func adjudicationVerdictNextStep(comment string) string {
	for _, line := range strings.Split(comment, "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		rest, ok := strings.CutPrefix(line, scheduler.ReviewerHandoffNextStepPrefix)
		if !ok {
			return ""
		}
		return strings.TrimSpace(rest)
	}
	return ""
}

// delegatedReviewerHandoff reads the adjudicator's hand-off that still
// stands on repo#number at head, for the delegated decider's input
// (hivecommons/hive#28783). It stands when the pull request carries the
// hand-off label and the lane recorded a complete ruling for exactly this
// head: a ruling on an older head — the branch moved after the verdict —
// is void, and so is a label a person already took off. A fresh
// needs-human escalation does not void it (adjudicationRuled refuses one
// so the lane may rule again; the delegate asks the opposite question,
// whether a person's step is still owed, and the label answers that).
// step is the verdict's named maintainer step ("" when the record
// predates the step being recorded), confirm marks the verdict whose step
// is the maintainer's confirmation of the adjudicator's own repair or
// de-escalation, and ok reports that a hand-off stands for this head. A
// hand-off the ledger never learned of — the in-pod adjudicator applied
// the label itself — is read from the relayed verdict review instead
// (delegatedRelayedReviewerHandoff).
//
// confirm is narrowed by why the verdict kept needs-human: person_applied
// and applier_unknown kept the hold because a person owns it, and a record
// with no kept code either predates the field or lifted the hold itself,
// so none of them is confirmable. setting_off, the default, is the one
// code whose hold may still be the hive's own — the forge read that settles
// it (delegatedHandoffHoldIsHivesOwn) is the gather's to make, because the
// confirmation claims to mirror /hive approve and that release lifts only
// the hive's own hold. The board's fallback plan reads nothing from the
// forge, so it leaves the step with the person the verdict named.
func (s *Server) delegatedReviewerHandoff(repoFull string, number int, head string, labels []string) (step string, confirm, ok bool) {
	if !stageTrackerHasLabel(labels, ownershipLabelReviewerHandoff) {
		return "", false, false
	}
	rec, ruled := s.clankerLaneClaims().ruling(s.canonicalLaneRepo(repoFull), number)
	if !ruled || rec.Pending != nil || !rec.covers(head) {
		return "", false, false
	}
	switch strings.ToLower(strings.TrimSpace(rec.Outcome)) {
	case adjudicationOutcomeRepair, adjudicationOutcomeDeEscalate:
		confirm = strings.ToLower(strings.TrimSpace(rec.NeedsHumanKept)) == adjudicationKeptSettingOff
	}
	return strings.TrimSpace(rec.NextStep), confirm, true
}

// delegatedRelayedReviewerHandoff reads the hand-off the in-pod adjudicator
// left on repo#number for head (hivecommons/hive#28783). That adjudicator
// follows the reviewer lane's kick contract (scheduler/reviewer_lane.go): it
// posts its verdict through the relay and applies the reviewer-handoff label
// itself, so no ruling reaches the ledger and delegatedReviewerHandoff reads
// nothing. The relayed review is the record instead — posted under one of the
// hive's own adjudicator identities, opened by the hand-off prefix, at exactly
// this head, so a new head voids it as a ruling would. It is never
// confirmable: the confirmation is earned only by a ruling's kept code, which
// no comment carries. A review by anyone else, or one that opens with
// anything else, is not the adjudicator's; ok reports that such a hand-off
// stands for this head.
func delegatedRelayedReviewerHandoff(ctx context.Context, logger *slog.Logger, client *ghpkg.Client, repoFull string, number int, head string) (string, bool) {
	head = strings.TrimSpace(head)
	if client == nil || head == "" {
		return "", false
	}
	appLogins := client.AdjudicatorLogins()
	if len(appLogins) == 0 {
		return "", false
	}
	readCtx, cancel := context.WithTimeout(ctx, adjudicationReadTimeout)
	defer cancel()
	reviews, err := client.AdjudicationReviewsSince(readCtx, repoFull, number, time.Time{})
	if err != nil {
		if logger != nil {
			logger.Debug("delegated hand-off: reading the relayed adjudication failed",
				"repo", repoFull, "number", number, "error", err)
		}
		return "", false
	}
	// Newest first: the standing hand-off is the latest such review at this
	// head, exactly as the newest complete ruling is the standing one.
	for i := len(reviews) - 1; i >= 0; i-- {
		r := reviews[i]
		if !r.AuthorIsBot || !strings.EqualFold(strings.TrimSpace(r.CommitID), head) {
			continue
		}
		byHive := false
		for _, l := range appLogins {
			if sameHiveLogin(r.Author, l) {
				byHive = true
				break
			}
		}
		if !byHive {
			continue
		}
		if step := adjudicationVerdictNextStep(r.Body); step != "" {
			return step, true
		}
	}
	return "", false
}

// delegatedHandoffHoldIsHivesOwn reports whether the needs-human a
// confirmable hand-off kept on repo#number is the hive's own and still on
// the pull request: the same attribution releaseHiveNeedsHumanOnPR reads
// for a trusted merger's /hive approve, which lifts only the hive's own
// hold and performs no transition at all over a person's or an unreadable
// one — or over a head whose hold a person already took off by hand. The
// confirmation mirrors that release, so it earns nothing broader
// (hivecommons/hive#28783).
func delegatedHandoffHoldIsHivesOwn(ctx context.Context, client *ghpkg.Client, repoFull string, number int, labels []string) bool {
	if !stageTrackerHasLabel(labels, escalation.NeedsHumanLabel) {
		return false
	}
	read := adjudicationNeedsHumanByHiveFunc
	if read == nil {
		if client == nil {
			return false
		}
		read = client.NeedsHumanAppliedByHive
	}
	ctx, cancel := context.WithTimeout(ctx, adjudicationReadTimeout)
	defer cancel()
	byHive, _, err := read(ctx, repoFull, number)
	return err == nil && byHive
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
		// A ruling evicted here takes a standing hand-off's evidence with
		// it: "Let hive decide" falls back to the ordinary rules for that
		// pull request. Say so rather than regress silently.
		slog.Warn("adjudication ruling evicted at ledger cap; a standing reviewer-handoff on it no longer has its ruling",
			"key", oldest, "cap", clankerLaneNoWorkMax)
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
// marks a verdict whose labels are still to be written. The kept-hold code
// rides along on the completed record, so the delegated decider can refuse
// a confirmation whose hold the verdict does not leave the hive's own
// (hivecommons/hive#28783).
func (s *Server) recordAdjudicationRuling(repo string, number int, rec clankerLaneRuling, v adjudicationVerdict, pending bool) {
	rec.NeedsHumanKept = v.NeedsHumanKept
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

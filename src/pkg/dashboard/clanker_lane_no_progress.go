package dashboard

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Lane turns that end without a new head (hivecommons/hive#25999).
//
// Measured on the hive's own hive (2026-12-22): one author-owned rework pull
// request sat on the scanner lane at one head. Three farm workers claimed it
// within 22 minutes, each finished its turn without pushing, released the
// claim as "completed", and the lane offered the same head to the next worker
// at once. Two of them left a long comment for the author. The lane had no
// memory of any of it: a release settled the item only when it reported a
// pushed head, and every other release deleted the claim and nothing else.
//
// This file is that memory. A claim on a pull request records the head it was
// taken at; a turn released without a head counts against that head; after
// clankerLaneNoProgressCap such turns (or one release that says the worker
// cannot act on the branch at all) the lane stops offering the head and
// reports it as withheldReasonNoProgress. A new head starts from zero, and so
// does a release that reports a push. The count lives in the durable claim
// ledger beside the claims, so a restart does not hand the head out again.

const (
	// clankerLaneNoProgressRetention bounds how long a no-progress record is
	// kept. It is the backstop that keeps the ledger from growing for pull
	// requests that closed without a new head; a head that still stands a
	// week later is offered once more rather than held away forever on a
	// stale count.
	clankerLaneNoProgressRetention = 7 * 24 * time.Hour

	// clankerLaneReleaseNotWritable is the release reason a worker sends when
	// it may not (or cannot) push to the pull request's branch: no later
	// worker of the same lane can either, so the head leaves the lane at once
	// instead of after the cap.
	clankerLaneReleaseNotWritable = "not_writable"

	// The release outcomes that describe a turn the agent ran to its end.
	// "abandoned" (a worker stopped mid-turn, a refused gate) is not a
	// finished turn and is never counted.
	clankerLaneOutcomeCompleted = "completed"
	clankerLaneOutcomeFailed    = "failed"
)

// clankerLaneNoProgress is one lane item's count of turns that ended without
// a new head, for the head they were claimed at.
type clankerLaneNoProgress struct {
	HeadSHA string `json:"head_sha"`
	Turns   int    `json:"turns"`
	// CannotAct: a worker released with clankerLaneReleaseNotWritable.
	CannotAct bool      `json:"cannot_act,omitempty"`
	Holder    string    `json:"holder,omitempty"`
	At        time.Time `json:"at"`
}

// clankerLaneNoProgressCapFromConfig resolves the cap from a hive config:
// hub.clanker_lane_no_progress_cap, default
// config.DefaultClankerLaneNoProgressCap when unset or not positive.
func clankerLaneNoProgressCapFromConfig(cfg *config.Config) int {
	if cfg == nil || cfg.HubView().ClankerLaneNoProgressCap <= 0 {
		return config.DefaultClankerLaneNoProgressCap
	}
	return cfg.HubView().ClankerLaneNoProgressCap
}

// noProgressCapValue is the cap applied now: the live source when the server
// wired one (hot reload), else the fixed value, else the default.
func (st *clankerLaneClaimStore) noProgressCapValue() int {
	if st != nil && st.noProgressCapSource != nil {
		if n := st.noProgressCapSource(); n > 0 {
			return n
		}
	}
	if st != nil && st.noProgressCap > 0 {
		return st.noProgressCap
	}
	return config.DefaultClankerLaneNoProgressCap
}

// clankerLaneReleaseEndedTurn reports whether a release describes a turn that
// ran to its end without a head: the relay's explicit "no_head", the worker's
// "not_writable", or a completed / failed outcome. The caller has already
// established that the release did not settle the item (no pushed head).
func clankerLaneReleaseEndedTurn(outcome, reason string) bool {
	switch strings.TrimSpace(reason) {
	case clankerLaneReleaseNoHead, clankerLaneReleaseNotWritable:
		return true
	}
	switch strings.TrimSpace(outcome) {
	case clankerLaneOutcomeCompleted, clankerLaneOutcomeFailed:
		return true
	}
	return false
}

// bindClaimHead records the head the holder's live claim was taken at, so a
// release without a head can be counted against the right one. It changes
// nothing when there is no such claim, when another holder has it, or when the
// head is unknown; the first head bound stays for the life of the claim (a
// renewal on a head the worker itself pushed must not move it).
func (st *clankerLaneClaimStore) bindClaimHead(role, repo string, number int, holder, head string) {
	head = strings.TrimSpace(head)
	if st == nil || head == "" {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	unlockLedger := st.lockLedgerLocked()
	if unlockLedger != nil {
		defer unlockLedger()
	}
	key := clankerLaneClaimKey(role, repo, number)
	claim, ok := st.claims[key]
	if !ok || !strings.EqualFold(claim.Holder, holder) || claim.HeadSHA != "" {
		return
	}
	claim.HeadSHA = head
	st.claims[key] = claim
	st.persistLocked()
}

// noteReleaseLocked is ReleaseWithOutcome's no-progress step for the claim it
// just released. A release that settled the item (a pushed head) clears the
// count; a finished turn with no head adds to the count of the head the claim
// was taken at; anything else (an abandoned turn, a claim with no recorded
// head, an issue) leaves the record alone. Callers hold st.mu and the ledger
// lock.
func (st *clankerLaneClaimStore) noteReleaseLocked(key string, claim clankerLaneClaim, outcome, reason string, settled bool, now time.Time) {
	if settled {
		delete(st.noProgress, key)
		return
	}
	if claim.HeadSHA == "" || !clankerLaneReleaseEndedTurn(outcome, reason) {
		return
	}
	rec := st.noProgress[key]
	if !strings.EqualFold(rec.HeadSHA, claim.HeadSHA) {
		rec = clankerLaneNoProgress{HeadSHA: claim.HeadSHA}
	}
	rec.Turns++
	if strings.TrimSpace(reason) == clankerLaneReleaseNotWritable {
		rec.CannotAct = true
	}
	rec.Holder = claim.Holder
	rec.At = now
	if st.noProgress == nil {
		st.noProgress = map[string]clankerLaneNoProgress{}
	}
	st.noProgress[key] = rec
	// The count may have just taken the head off the lane: the next poll
	// must not read it back from a snapshot built before this release.
	st.laneSnapshots.invalidate()
}

// noProgressLive reports whether rec still speaks for currentHead: it is
// inside the retention window and names the head the item carries now. An
// unknown current head keeps the record (silence is not evidence of new
// work), exactly as settledFor reads a settlement.
func (st *clankerLaneClaimStore) noProgressLive(rec clankerLaneNoProgress, currentHead string, now time.Time) bool {
	if rec.Turns <= 0 || !now.Before(rec.At.Add(clankerLaneNoProgressRetention)) {
		return false
	}
	currentHead = strings.TrimSpace(currentHead)
	return currentHead == "" || strings.EqualFold(rec.HeadSHA, currentHead)
}

// noProgressAt returns role's no-progress record for repo#number at
// currentHead, and whether it has used the head up: the cap is reached, or a
// worker said it cannot act on the branch. ok is false when no live record
// names this head (none yet, a new head, or one past retention).
func (st *clankerLaneClaimStore) noProgressAt(role, repo string, number int, currentHead string) (rec clankerLaneNoProgress, exhausted, ok bool) {
	if st == nil {
		return clankerLaneNoProgress{}, false, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	rec, found := st.noProgress[clankerLaneClaimKey(role, repo, number)]
	if !found || !st.noProgressLive(rec, currentHead, st.now()) {
		return clankerLaneNoProgress{}, false, false
	}
	return rec, rec.CannotAct || rec.Turns >= st.noProgressCapValue(), true
}

// noProgressExhaustedAnyRole is the role-agnostic reading the board uses: the
// tracker captions a row without a role, so it asks whether ANY role's lane
// has used up repo#number's current head (the same shape as
// settledAtHeadAnyRole).
func (st *clankerLaneClaimStore) noProgressExhaustedAnyRole(repo string, number int, currentHead string) (clankerLaneNoProgress, bool) {
	if st == nil {
		return clankerLaneNoProgress{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	now := st.now()
	limit := st.noProgressCapValue()
	want := normalizeClankerLaneRepo(repo)
	for key, rec := range st.noProgress {
		_, item, ok := strings.Cut(key, "\x00")
		if !ok {
			continue
		}
		itemRepo, numText, ok := strings.Cut(item, "#")
		if !ok {
			continue
		}
		if n, err := strconv.Atoi(numText); err != nil || n != number || !laneRepoMatches(itemRepo, want) {
			continue
		}
		if st.noProgressLive(rec, currentHead, now) && (rec.CannotAct || rec.Turns >= limit) {
			return rec, true
		}
	}
	return clankerLaneNoProgress{}, false
}

// livingNoProgressLocked is the no-progress map without the records past
// retention: what persistLocked writes, so the ledger cannot grow without a
// writer to clean it. Callers hold st.mu.
func (st *clankerLaneClaimStore) livingNoProgressLocked(now time.Time) map[string]clankerLaneNoProgress {
	if len(st.noProgress) == 0 {
		return nil
	}
	out := make(map[string]clankerLaneNoProgress, len(st.noProgress))
	for key, rec := range st.noProgress {
		if now.Before(rec.At.Add(clankerLaneNoProgressRetention)) {
			out[key] = rec
		}
	}
	return out
}

// clankerLaneNoProgressDetail is the withheld row's sentence for a head the
// lane gave up on.
func clankerLaneNoProgressDetail(rec clankerLaneNoProgress) string {
	head := rebaseMergeShortSHA(rec.HeadSHA)
	if rec.CannotAct {
		return fmt.Sprintf("a clanker reported it cannot push to this branch at head %s: no lane worker can act on it, so it is not offered again until the head moves or a person decides", head)
	}
	return fmt.Sprintf("%s ended on head %s without a push: the lane stopped offering this head, and it comes back when the head moves or a person decides", plural(rec.Turns, "clanker turn"), head)
}

// stageTrackerLaneNoProgressText is the row's sentence for a head the shared
// lane gave up on.
func stageTrackerLaneNoProgressText(rec clankerLaneNoProgress) string {
	if rec.CannotAct {
		return "a clanker reported it cannot push to this branch, so the shared lane stopped offering this head; a person decides"
	}
	return plural(rec.Turns, "clanker turn") + " ended on this head without a push, so the shared lane stopped offering it; a person decides"
}

// stageTrackerApplyLaneNoProgress makes the lane's give-up visible on the
// rework row it applies to: the adoption pill says the shared lane stopped
// offering the head and why, instead of only losing its "offered to any free
// clanker" wording. The row is an author-owned 072 row or one of the
// hive-authored rework rows the same lane carries (a 070 row carries no
// adoption pill, so its caption tells the give-up — the stage-labels doc
// promises exactly that). The lane and the row read the same record, so a
// withheld no_progress row and a silent board cannot coexist.
func (s *Server) stageTrackerApplyLaneNoProgress(it *StageTrackerItem) {
	// The simple workflow's lane does not read this count: a row it still
	// offers must not say the lane stopped offering it
	// (hivecommons/hive#28233).
	if s == nil || it == nil || it.Kind != "pr" || s.simpleWorkflow() {
		return
	}
	if !(stageTrackerAuthorOwnedLaneStage(it.Stage) && s.authorOwnedReworkItem(*it)) && !s.hiveAuthoredLaneRow(*it) {
		return
	}
	rec, exhausted := s.clankerLaneClaims().noProgressExhaustedAnyRole(it.Repo, it.Number, it.Head)
	if !exhausted {
		return
	}
	text := stageTrackerLaneNoProgressText(rec)
	if it.Adoption == nil {
		// A hive-authored rework row (stage 070) carries no adoption pill:
		// the caption is where the give-up is told.
		it.Caption = text
		return
	}
	it.Adoption.LaneNoProgress = text
	if it.Adoption.Text == "" {
		it.Adoption.Text = text
		return
	}
	it.Adoption.Text += "; " + text
}

// addNoProgressToReleaseAnswer adds the no-progress reading to a release
// answer for a turn that ended without a head: how many such turns the head
// has had and whether the lane has now stopped offering it, so the worker's
// log names the reason the item does not come back. It reads the record
// against the head the tracker holds now, so a head that moved during the turn
// is not reported as withheld (the lane offers the new head).
func (s *Server) addNoProgressToReleaseAnswer(ctx context.Context, extra map[string]any, claims *clankerLaneClaimStore, role, repo string, number int) {
	rec, exhausted, ok := claims.noProgressAt(role, repo, number, s.lanePRHead(ctx, repo, number))
	if !ok {
		return
	}
	extra["no_progress_turns"] = rec.Turns
	extra["no_progress_head"] = rec.HeadSHA
	extra["no_progress_withheld"] = exhausted
}

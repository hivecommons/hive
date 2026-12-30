package dashboard

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Nothing-to-push release outcomes on the fix lanes (hivecommons/hive#25979).
//
// A fixer that takes a pull request and finds nothing to push used to release
// it as an ordinary "completed" turn. Nothing was recorded against the head,
// so the lane offered the same pull request to the next worker, which verified
// the same thing. Measured on hive#25820, whose change had merged as #25857:
// two scanner workers each spent a turn on it within three minutes, and the
// only step left (closing it) is not an agent's action.
//
// A release may now carry one of two outcomes that mean "no push is coming":
//
//   - superseded, with superseded_by naming the merged pull request that
//     carries the change. The hive verifies the report against the forge
//     (ghpkg.Client.ResolveFixerSupersededClaim) and closes its own pull
//     request, or parks it once for the owner. Nothing is closed on the
//     report alone.
//   - no_work_needed: the pull request needs no change at this head.
//   - not_writable, and on the CI lane blocked as well: the worker cannot or
//     should not push at this head, and its sentence says why (for blocked,
//     what the head waits on).
//
// Either one is recorded against the head it was reported on, and the fix
// lanes withhold the pull request with a named reason until that head moves,
// or, for no_work_needed, until something new is known about the head
// (clanker_lane_no_work_lift.go).
// The record is keyed on the pull request, not on a role: no role's fixer
// should be handed a head another role's fixer just found nothing to do on.

const (
	// clankerLaneOutcomeSuperseded is the release outcome "this pull request's
	// change already landed through another, merged pull request".
	clankerLaneOutcomeSuperseded = "superseded"
	// clankerLaneOutcomeNoWorkNeeded is the release outcome "this pull request
	// needs no change at its current head". It is the completion verdict's
	// own word, so a relay and a lane worker say the same thing.
	clankerLaneOutcomeNoWorkNeeded = completionVerdictNoWorkNeeded
	// clankerLaneOutcomeBlocked is the release outcome "this pull request
	// waits on another item". On the CI lane it withholds the head like a
	// nothing-to-push report, with the worker's sentence naming what it waits
	// on; it is the completion verdict's own word, so a relay and a lane
	// worker say the same thing.
	clankerLaneOutcomeBlocked = completionVerdictBlocked

	// clankerLaneNoWorkMax bounds the recorded outcomes. A record lifts when
	// its head moves, but a pull request that is closed never moves again, so
	// the oldest records are dropped past this many.
	clankerLaneNoWorkMax = 500

	// clankerLaneSupersededVerifyTimeout bounds the forge reads and writes one
	// superseded report costs inside the release request.
	clankerLaneSupersededVerifyTimeout = 20 * time.Second

	// clankerLaneNoWorkUnverified is the resolution recorded for a superseded
	// report on a hive with no forge client: it could not be checked, so
	// nothing was closed or asked.
	clankerLaneNoWorkUnverified = "unverified"
)

// clankerLaneNoWork is one recorded nothing-to-push outcome on a pull request
// head.
type clankerLaneNoWork struct {
	// HeadSHA is the head the outcome was reported on. A different head on
	// the pull request lifts the record.
	HeadSHA string `json:"head_sha"`
	// Outcome is one of the clankerLaneOutcome* values.
	Outcome string `json:"outcome"`
	// SupersededBy is the pull request a superseded report named, as given.
	SupersededBy string `json:"superseded_by,omitempty"`
	// Resolution is what the hive did with a superseded report (a
	// ghpkg.FixerSupersededAction* value, or clankerLaneNoWorkUnverified);
	// Reason is why it did not close, or the worker's note on no_work_needed.
	Resolution string    `json:"resolution,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	Holder     string    `json:"holder"`
	At         time.Time `json:"at"`
	// Seen is what the hive had listed for the head when the record was
	// written; a later difference lifts it (clanker_lane_no_work_lift.go).
	Seen *clankerLaneHeadSignals `json:"seen,omitempty"`
	// Reports counts no_work_needed outcomes in a row on this head (0 reads as
	// one); each doubles the time the head stays withheld. Expired is set once
	// that time passed while the pull request still needed work: the record then
	// withholds nothing and only keeps the count (clanker_lane_no_work_expiry.go).
	Reports int  `json:"reports,omitempty"`
	Expired bool `json:"expired,omitempty"`
	// Verified is true when the hive measured a superseded report's whole
	// change on the base. ParkedAt is when the hive asked the owner about the
	// record; Asked is set once needs-human was seen (worker_finding.go).
	Verified bool      `json:"verified,omitempty"`
	ParkedAt time.Time `json:"parked_at,omitzero"`
	Asked    bool      `json:"asked,omitempty"`
	// BaseTip is the base branch's tip when the report was made, or the first
	// one read after it when none was known. BaseOfferedAt is when the head was offered to its author for a base
	// merge, BaseOfferTurns how often that was handed out, and BaseOfferSpent
	// is set on a report made after such an offer on the same head
	// (clanker_lane_base_moved.go).
	BaseTip        string    `json:"base_tip,omitempty"`
	BaseOfferedAt  time.Time `json:"base_offered_at,omitzero"`
	BaseOfferTurns int       `json:"base_offer_turns,omitempty"`
	BaseOfferSpent bool      `json:"base_offer_spent,omitempty"`
	// EarlierCannotPush are the other logins that reported "may not push" on
	// this head before Holder did. TurnsSpent is set once the head's worker
	// turns ran out under such a report: from then on it binds every login
	// (worker_finding.go).
	EarlierCannotPush []string `json:"earlier_cannot_push,omitempty"`
	TurnsSpent        bool     `json:"turns_spent,omitempty"`
	// TakenOver: the hive offered the head to other workers after the report
	// (simple_takeover.go). It then binds its reporters alone, until the turns
	// are spent again.
	TakenOver bool `json:"taken_over,omitempty"`
}

// withheldReason is the lane's named reason for a head under this record.
func (rec clankerLaneNoWork) withheldReason() string {
	if rec.Outcome == clankerLaneOutcomeSuperseded {
		return withheldReasonPRSuperseded
	}
	return withheldReasonPRNoWorkNeeded
}

// detail is the one-line account a withheld row carries: what was reported,
// what the hive did with it, and what brings the pull request back.
func (rec clankerLaneNoWork) detail() string {
	const lifts = " It is offered again when its head moves."
	if rec.Outcome == clankerLaneOutcomeNotWritable {
		return rec.finding(false, "") + lifts
	}
	if rec.Outcome == clankerLaneOutcomeBlocked {
		if rec.Reason != "" {
			return "A fixer reported this head blocked: " + rec.Reason + lifts
		}
		return "A fixer reported this head blocked." + lifts
	}
	if rec.Outcome != clankerLaneOutcomeSuperseded {
		const or = " It is also offered again when a reviewer asks for changes, it conflicts with its base, or a check on this head ends differently. If its CI is red, the hive re-runs it where `auto_merge.ci_rerun` is on; otherwise a person does."
		if rec.Reason != "" {
			return "A fixer found nothing to change at this head: " + rec.Reason + "." + lifts + or
		}
		return "A fixer found nothing to change at this head." + lifts + or
	}
	by := rec.SupersededBy
	if by == "" {
		by = "another pull request"
	}
	what := "the hive is checking the report"
	switch rec.Resolution {
	case ghpkg.FixerSupersededActionParked, ghpkg.FixerSupersededActionAlreadyParked:
		what = "the hive did not close it and asked the owner (" + rec.Reason + ")"
	case ghpkg.FixerSupersededActionSuppressed:
		what = "the hive did not close it, and its settings keep the owner question off the forge (" + rec.Reason + ")"
	case ghpkg.FixerSupersededActionKept:
		what = "the hive left it as it is (" + rec.Reason + ")"
	case clankerLaneNoWorkUnverified:
		what = "this hive has no forge client to check the report with"
	}
	return "A fixer reported this head as superseded by " + by + "; " + what + "." + lifts
}

// clankerLaneNoWorkKey keys a record on the pull request alone, in the same
// repository spelling the lane's dedupe uses.
func clankerLaneNoWorkKey(repo string, number int) string {
	return authorOwnedLaneItemKey(repo, number)
}

// recordNoWork stores rec for repo#number and reports whether it was stored.
// A record with no head is refused: it could never lift, and a pull request
// must not be hidden on an outcome nobody can tie to a head. It follows the
// ledger's mutation pattern (lock, refresh under the file lock, persist).
func (st *clankerLaneClaimStore) recordNoWork(repo string, number int, rec clankerLaneNoWork) bool {
	rec.HeadSHA = strings.TrimSpace(rec.HeadSHA)
	if st == nil || rec.HeadSHA == "" {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	unlockLedger := st.lockLedgerLocked()
	if unlockLedger != nil {
		defer unlockLedger()
	}
	if st.noWork == nil {
		st.noWork = map[string]clankerLaneNoWork{}
	}
	rec.At = st.now()
	key := clankerLaneNoWorkKey(repo, number)
	if prev, ok := st.noWork[key]; ok && strings.EqualFold(prev.HeadSHA, rec.HeadSHA) &&
		prev.Outcome == clankerLaneOutcomeNoWorkNeeded && rec.Outcome == clankerLaneOutcomeNoWorkNeeded {
		rec.Reports = max(prev.Reports, 1) + 1
	}
	if prev, ok := st.noWork[key]; ok && strings.EqualFold(prev.HeadSHA, rec.HeadSHA) && (prev.BaseOfferSpent || !prev.BaseOfferedAt.IsZero()) {
		rec.BaseOfferSpent = true
	}
	if prev, ok := st.noWork[key]; ok && strings.EqualFold(prev.HeadSHA, rec.HeadSHA) {
		// Kept across a different report in between, so a login that said it
		// cannot push is not forgotten on the same head.
		rec.TurnsSpent = prev.TurnsSpent
		for _, login := range prev.cannotPushLogins() {
			if !rec.reportedCannotPush(login) {
				rec.EarlierCannotPush = append(rec.EarlierCannotPush, login)
			}
		}
	}
	st.noWork[key] = rec
	// The head is withheld from now on: drop the shared lane snapshots, so
	// the next listing does not offer it from one built before this record.
	st.laneSnapshots.invalidate()
	for len(st.noWork) > clankerLaneNoWorkMax {
		oldest, found := "", false
		for key, r := range st.noWork {
			if !found || r.At.Before(st.noWork[oldest].At) {
				oldest, found = key, true
			}
		}
		delete(st.noWork, oldest)
	}
	st.persistLocked()
	st.publishNoWorkLocked()
	return true
}

// noWorkAtHead returns the outcome recorded for repo#number when it still
// stands for currentHead. A different head lifts the record: the pull request
// changed, so the earlier finding says nothing about it. An unknown current
// head keeps the record, as settledFor does (silence is not a new head).
func (st *clankerLaneClaimStore) noWorkAtHead(repo string, number int, currentHead string) (clankerLaneNoWork, bool) {
	if st == nil {
		return clankerLaneNoWork{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	key := clankerLaneNoWorkKey(repo, number)
	rec, ok := st.noWork[key]
	if !ok {
		return clankerLaneNoWork{}, false
	}
	if currentHead = strings.TrimSpace(currentHead); currentHead != "" && !strings.EqualFold(rec.HeadSHA, currentHead) {
		delete(st.noWork, key)
		st.publishNoWorkLocked()
		return clankerLaneNoWork{}, false
	}
	return rec, true
}

// laneNoWorkWithheld returns the lane's withheld row for a pull request whose
// current head carries a recorded nothing-to-push outcome.
func (s *Server) laneNoWorkWithheld(claims *clankerLaneClaimStore, repo string, number int, head, title, url string) (clankerRoleWorkWithheld, bool) {
	rec, ok := s.standingNoWork(claims, repo, number, head)
	if !ok || rec.TakenOver && !rec.TurnsSpent {
		// Taken over: only its reporters are refused it (ownCannotPushRefusal).
		return clankerRoleWorkWithheld{}, false
	}
	detail := rec.detail()
	if rec.Outcome == clankerLaneOutcomeNoWorkNeeded {
		detail += " While it still needs work it is offered again after " + stageTrackerShortDuration(s.noWorkWindow(rec)) + " in any case."
	}
	return clankerWithheldRow(AdmissionWithheldItem{
		Repo: repo, Number: number, Title: title, URL: url,
		Reason: rec.withheldReason(), Detail: detail,
	}), true
}

// supersededByRe reads the pull request a superseded report names:
// "owner/repo#123", a pull request URL, "#123" or "123". The repository is
// group 1 or absent; the number is the last group that matched.
var supersededByRe = regexp.MustCompile(`^(?:(?:https?://[^/\s]+/)?([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)(?:#|/pull/)(\d+)/?|#?(\d+))$`)

// parseSupersededBy splits a report's superseded_by into its repository
// ("" when none was given) and number (0 when it names no pull request).
func parseSupersededBy(raw string) (repo string, number int) {
	m := supersededByRe.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return "", 0
	}
	digits := m[2]
	if digits == "" {
		digits = m[3]
	}
	n, err := strconv.Atoi(digits)
	if err != nil {
		return "", 0
	}
	return m[1], n
}

// fixerSupersededResolver is the forge check behind a superseded report.
type fixerSupersededResolver func(ctx context.Context, repo string, number int, byRepo string, by int) (ghpkg.FixerSupersededClaim, error)

// fixerSupersededResolveOverride replaces the forge check in tests; nil means
// the forge client's ResolveFixerSupersededClaim. It is a package variable
// rather than a Server field so that this change adds no line to server.go,
// whose line numbers the API reference cites.
var fixerSupersededResolveOverride fixerSupersededResolver

// supersededResolver returns the server's resolver: the test seam when set,
// else the forge client's, else nil (a hive with no forge client).
func (s *Server) supersededResolver() fixerSupersededResolver {
	if s == nil {
		return nil
	}
	if fixerSupersededResolveOverride != nil {
		return fixerSupersededResolveOverride
	}
	if s.deps == nil || s.deps.GHClient == nil {
		return nil
	}
	return s.deps.GHClient.ResolveFixerSupersededClaim
}

// auditFixerSuperseded records one outcome of a superseded report on the
// audit log, which is where a report the hive did not close on is surfaced
// when nothing could be written to the forge.
func (s *Server) auditFixerSuperseded(action, detail, agent, repo string, number int) {
	if s.audit != nil {
		s.audit.LogRecord("system", action, detail, agent, repo, number)
	}
}

// lanePRHead is the head the fix lanes currently list for repo#number: the fix
// queue's, else the stage tracker's. "" means the lanes do not know the item
// as a pull request.
func (s *Server) lanePRHead(ctx context.Context, repo string, number int) string {
	want := normalizeClankerLaneRepo(repo)
	if hub := s.contributeHub; hub != nil {
		for _, it := range hub.fixQueue().Queued("") {
			if it.Number == number && it.HeadSHA != "" && normalizeClankerLaneRepo(s.canonicalLaneRepo(it.Repo)) == want {
				return it.HeadSHA
			}
		}
	}
	trackerItems, ok := s.contributeTrackerItems(ctx)
	if !ok {
		return ""
	}
	for _, it := range trackerItems {
		if it.Kind == "pr" && it.Number == number && normalizeClankerLaneRepo(s.canonicalLaneRepo(it.Repo)) == want {
			return it.Head
		}
	}
	return ""
}

// recordLaneNoWorkOutcome handles a release whose outcome says no push is
// coming. It returns the fields the release answer adds under "no_work", nil
// when the outcome is not one it acts on or the role's lane carries no fix
// work: the issue lane's pull-request rows and every row of the CI lane.
//
// A superseded report is checked against the forge first, inside this request
// and bounded by clankerLaneSupersededVerifyTimeout; the check outlives a
// caller that hangs up, so a slow forge cannot leave a half-acted report. When
// the forge could not be read or written nothing is recorded: the pull request
// stays on offer and the next turn's report is checked again, rather than
// being hidden on a report nobody verified.
func (s *Server) recordLaneNoWorkOutcome(ctx context.Context, role, repo string, req clankerRoleClaimRequest, holder string) map[string]any {
	outcome := strings.ToLower(strings.TrimSpace(req.Outcome))
	claims := s.clankerLaneClaims()
	laneKind := resolveClankerLane(s.laneConfig(), role).Kind
	// The CI lane's rows are pull requests a worker may also find nothing to
	// push on (a grantee without push rights, a red no commit can fix), and
	// its listing withholds a reported head exactly as the issue lane's fix
	// rows do, so it takes the same reports. Every other lane kind (review,
	// adjudication, none) carries no fix work this record speaks for.
	if claims == nil || (laneKind != clankerLaneIssues && laneKind != clankerLaneCIQueue) {
		return nil
	}
	if booked := s.recordLaneIssueOutcome(repo, req, holder); booked != nil {
		return booked
	}
	// `blocked` is one of the CI turn's outcome words, and the lane's rows are
	// never actionable issues (the case recordLaneIssueOutcome books above), so
	// it is taken here: the worker's sentence names the item the head waits
	// on, and the record withholds the head — named, with that sentence —
	// exactly as a not_writable report does, until the head moves. On the
	// issue lane a blocked report on a fix row keeps the older behaviour of
	// being offered again, which that lane's turn contract still states.
	if outcome != clankerLaneOutcomeSuperseded && outcome != clankerLaneOutcomeNoWorkNeeded && outcome != clankerLaneOutcomeNotWritable &&
		!(laneKind == clankerLaneCIQueue && outcome == clankerLaneOutcomeBlocked) {
		return nil
	}
	// The head the worker was handed, when its release names one, is the head
	// the report is about: the lanes a CI worker reads may list a head the
	// fix queue and tracker no longer carry, and a report keyed on no head is
	// refused below because it could never lift.
	headSHA := strings.TrimSpace(req.HeadSHA)
	if headSHA == "" {
		headSHA = s.lanePRHead(ctx, repo, req.Number)
	}
	rec := clankerLaneNoWork{
		Outcome: outcome, Holder: holder, HeadSHA: headSHA,
		Reason: strings.TrimSpace(req.Reason),
	}
	if pr, ok := s.listedPR(repo, req.Number); ok && strings.EqualFold(pr.HeadSHA, rec.HeadSHA) {
		seen := clankerLaneHeadSignalsOf(pr)
		rec.Seen, rec.BaseTip = &seen, baseTipSHA(repo, pr.BaseRef)
	}
	out := map[string]any{"outcome": outcome}
	if outcome == clankerLaneOutcomeSuperseded {
		rec.SupersededBy = strings.TrimSpace(req.SupersededBy)
		rec.Resolution, rec.Reason = clankerLaneNoWorkUnverified, ""
		if resolve := s.supersededResolver(); resolve != nil {
			byRepo, by := parseSupersededBy(rec.SupersededBy)
			vctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), clankerLaneSupersededVerifyTimeout)
			res, err := resolve(vctx, repo, req.Number, byRepo, by)
			cancel()
			if err != nil {
				s.auditFixerSuperseded(ghpkg.FixerSupersededAuditPrefix+"error",
					fmt.Sprintf("superseded by %q reported by %s; the forge check failed, so the pull request stays on offer: %v", rec.SupersededBy, holder, err), "", repo, req.Number)
				out["withheld"], out["error"] = false, err.Error()
				return out
			}
			rec.noteSuperseded(res, claims.now())
			out["verified"] = res.Verified
			s.auditFixerSuperseded(ghpkg.FixerSupersededAuditPrefix+res.Action,
				fmt.Sprintf("superseded by %q reported by %s at head %s: %s (%s)", rec.SupersededBy, holder, rec.HeadSHA, res.Action, res.Reason), "", repo, req.Number)
		}
		out["superseded_by"], out["resolution"], out["resolution_reason"] = rec.SupersededBy, rec.Resolution, rec.Reason
		if rec.Resolution == ghpkg.FixerSupersededActionClosed || rec.Resolution == ghpkg.FixerSupersededActionNotOpen {
			// The pull request is closed: it leaves every lane on its own.
			out["withheld"] = false
			return out
		}
	}
	out["head_sha"] = rec.HeadSHA
	out["withheld"] = claims.recordNoWork(repo, req.Number, rec)
	if out["withheld"] == true {
		out["withheld_reason"] = rec.withheldReason()
		s.closeFixAttempt(repo, req.Number, rec.HeadSHA, laneClaimHolderLogin(holder), outcome, rec.Reason, time.Now())
	}
	return out
}

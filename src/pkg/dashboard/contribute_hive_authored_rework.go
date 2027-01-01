package dashboard

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Hive-authored rework for scanner workers (hivecommons/hive#26253).
//
// Measured live (2026-12-22 23:20Z): 147 pull requests were in rework, 117 at
// stage/070-fixing and 30 at stage/072-returned-to-contributor, and 111 of
// them were opened by the hive itself. 68 were conflicting or wore
// needs-rebase, the oldest for more than 15 hours. About 15 scanner workers
// were connected and most were idle, because nothing offered them a
// hive-authored PR: the shared lane admitted owner-authored 072 rows only
// (authorOwnedReworkItem), every takeover surface refuses the hive's own PR
// (stageTrackerAdoptHeldSelf), and the hive's one resident fixer works one PR
// at a time.
//
// This file is the lane's half of the change. A hive-authored PR at 070 or 072
// with a defect a push can fix (a conflict, a failing check, changes
// requested) is listed in the shared lane as a rework row, so both hand-out
// paths carry it with no second mechanism: a lane worker claims it on the REST
// endpoint, and an idle relay is handed it by selectLaneReworkTask
// (contribute_relay_lane_rework.go). Who opened the PR does not decide who may
// rework it: any contributor's worker that holds the role and can push the
// branch may take it.
//
// One worker per pull request, the resident fixer included
// (resident_fixer_exclusivity.go): the planner does not kick a fix for a PR a
// worker holds, and a PR the fixer is working is withheld here, by name.
//
// contribute.hive_authored_rework switches all of it off (default on): the
// lane then admits owner-authored 072 rows only, exactly as before.

// stageTrackerHiveAuthoredLaneStages are the rework stages whose hive-authored
// rows the shared lane carries: 070 fixing, where the hive's own PRs wait for
// the resident fixer, and 072 returned.
var stageTrackerHiveAuthoredLaneStages = []int{
	stagelabels.Fixing.Number(),
	stagelabels.ReturnedToContributor.Number(),
}

// The words a withheld hive-authored row carries in its detail. The reason
// code is the lane's existing in_flight: the row is real lane work that
// something else has in hand right now.
const (
	hiveReworkHeldResidentFixer = "the hive's resident fixer is working this head"
	hiveReworkHeldRebaseLoop    = "the hive's fixer was handed the rebase of this head"
	hiveReworkHeldRebaseMerge   = "a maintainer's rebase-then-merge is following this head"
	hiveReworkHeldDeferred      = "the hive deferred this head to an open incident: no push to this branch fixes it"
	// hiveReworkWithheldCannotPush and hiveReworkCannotPushShort are the
	// words of a row withheld from ONE caller's page: that login cannot push
	// the branch.
	hiveReworkWithheldCannotPush = "not offered to you: your login cannot push this pull request's branch, and a lane worker is lent no credential"
	hiveReworkCannotPushShort    = "you cannot push its branch"
)

// hiveAuthoredReworkEnabled resolves contribute.hive_authored_rework.
func (s *Server) hiveAuthoredReworkEnabled() bool {
	cfg := s.laneConfig()
	return cfg != nil && cfg.Contribute.HiveAuthoredReworkEnabled()
}

// reworkBaseOnlyLastEnabled resolves contribute.rework_base_only_last.
func (s *Server) reworkBaseOnlyLastEnabled() bool {
	cfg := s.laneConfig()
	return cfg != nil && cfg.Contribute.ReworkBaseOnlyLastEnabled()
}

// hiveAuthoredReworkItem reports whether a tracker row is one of the hive's
// own pull requests: the row's author kind is hive AND the login that opened
// it is one of the hive's posting identities (the App bot, project.ai_author)
// or one of this hive's owners, whose credentials a hive agent may open a PR
// with. The login test is what keeps a stranger's branch out: an author/hive
// or agent/* label alone never admits a row, so the lane still hands a
// credentialed session only branches this hive wrote
// (hivecommons/hive#25844 review).
func (s *Server) hiveAuthoredReworkItem(it StageTrackerItem) bool {
	if it.Kind != "pr" || it.AuthorKind != authorKindHive {
		return false
	}
	if s != nil && s.deps != nil && s.deps.GHClient != nil && s.deps.GHClient.IsHiveAuthorLogin(it.Author) {
		return true
	}
	return s.delegatedOwnerLogin(it.Author)
}

// hiveAuthoredLaneRow reports whether the lane carries it as hive-authored
// rework: the setting is on, the row is the hive's own, and either it sits at
// a rework stage or it is the hive's own draft with own-draft offers on.
func (s *Server) hiveAuthoredLaneRow(it StageTrackerItem) bool {
	if !s.hiveAuthoredReworkEnabled() || !s.hiveAuthoredReworkItem(it) {
		return false
	}
	if slices.Contains(stageTrackerHiveAuthoredLaneStages, it.Stage) {
		return true
	}
	_, offered := s.ownDraftIdleAfter()
	return offered && s.simpleOwnDraft(it)
}

// reworkDefects is what a rework row asks a worker to repair, read from the
// tracker row: its recorded stage reason, its labels and the CI and review
// activity recorded for its current head.
type reworkDefects struct {
	// Conflicting: the branch conflicts with its base or wears needs-rebase.
	Conflicting bool
	// CheckFailing: a check on the current head is red.
	CheckFailing bool
	// ChangesRequested: a reviewer asked for changes on the current head.
	ChangesRequested bool
}

// any reports a defect a push to the branch can repair.
func (d reworkDefects) any() bool { return d.Conflicting || d.CheckFailing || d.ChangesRequested }

// baseOnly reports rework whose only problem is its base: a conflict or
// needs-rebase with no failing check and no changes requested. The next
// sibling merge moves the base again, so this is the rework a worker is
// spent on last.
func (d reworkDefects) baseOnly() bool {
	return d.Conflicting && !d.CheckFailing && !d.ChangesRequested
}

// The reason prefixes and tokens the stage engine records for a red check, in
// the spellings nudgeDiagnosis reads (pkg/github/automerge).
const (
	reworkReasonRequiredCheckPrefix = "required-check-failing:"
	reworkReasonCheckPrefix         = "check-failing:"
	reworkReasonOptionalCheckPrefix = "optional-check-failing:"
	reworkReasonNeedsRebaseLabel    = "label:needs-rebase"
	reworkReasonNotMergeable        = "not-mergeable"
	reworkReasonChangesRequested    = "changes-requested"
	reworkReasonLaneChanges         = "contributor-lane:changes-requested"
)

// reworkReasonsConflicting are the lane reasons that say a row's problem is
// its base: it conflicts with its base or wears needs-rebase. Both base-only
// readers — stageTrackerReworkDefects below and the merge-train hand-out's
// stageTrackerBaseOnly (merge_train_handout.go) — match this one list on the
// reason after stagelabels.HumanApprovedReason, so the two base_only fields
// cannot drift apart and a reason-vocabulary fix lands in one place.
var reworkReasonsConflicting = []string{stagelabels.LaneReasonConflicting, reworkReasonNotMergeable, reworkReasonNeedsRebaseLabel}

// stageTrackerReworkDefects reads a row's defects. Activity is evidence only
// for the head it was read on, so a verdict on an older head is not an ask on
// this one; the recorded reason speaks for a row whose activity has not been
// read yet. A changes-requested reason the stage pass recorded on a commit
// the PR has since replaced (ReasonHead) is no ask on this head either: the
// author pushed past it, and until the pass reads the new head it is the
// reviewer's to look at again, not a worker's (hivecommons/hive#26470).
func stageTrackerReworkDefects(it StageTrackerItem) reworkDefects {
	var d reworkDefects
	// headMatches is the one rule for "recorded on this head": a head nobody
	// recorded (either side empty) counts as a match, so a row read before
	// heads were stamped keeps the old, stricter on-head interpretation.
	headMatches := func(recorded string) bool {
		return it.Head == "" || recorded == "" || strings.EqualFold(recorded, it.Head)
	}
	onHead := func(a *StageTrackerActivity) bool {
		return a != nil && headMatches(a.Head)
	}
	if a := it.CIActivity; onHead(a) && (strings.EqualFold(a.State, "failing") || a.ChecksFailed > 0 || len(a.ChecksFailing) > 0) {
		d.CheckFailing = true
	}
	if a := it.ReviewActivity; onHead(a) && strings.EqualFold(a.State, "changes_requested") {
		d.ChangesRequested = true
	}
	if slices.Contains(it.Modifiers, modNeedsRebase) {
		d.Conflicting = true
	}
	for _, l := range it.Labels {
		if strings.EqualFold(strings.TrimSpace(l), modNeedsRebase) {
			d.Conflicting = true
		}
	}
	reason, _ := stagelabels.HumanApprovedReason(it.Reason)
	reason = strings.ToLower(strings.TrimSpace(reason))
	switch {
	case slices.Contains(reworkReasonsConflicting, reason):
		d.Conflicting = true
	case strings.HasPrefix(reason, reworkReasonRequiredCheckPrefix), strings.HasPrefix(reason, reworkReasonCheckPrefix),
		strings.HasPrefix(reason, reworkReasonOptionalCheckPrefix):
		d.CheckFailing = true
	case reason == reworkReasonChangesRequested, reason == stagelabels.LaneReasonChangesRequested,
		reason == stagelabels.LaneReasonHumanChangesRequested, reason == reworkReasonLaneChanges:
		if headMatches(it.ReasonHead) {
			d.ChangesRequested = true
		}
	}
	return d
}

// reworkTrainWithhold is a per-row merge-train hook that withholds nothing by
// default. The rule itself (hivecommons/hive#26263: only the front of a train
// gets a new head, and a waiting member whose only problem is its base is
// rebased by nobody) is built, and is applied to the assembled lane rather
// than here: arrangeLaneTrains (merge_train_handout.go) moves such a member to
// the withheld rows as merge_train_waits_for_front, and both hand-out paths of
// this rework read that lane. Words returned here withhold a single row as
// in_flight before the lane is arranged. Separately, base-only rework that is
// offered is ordered after rework with a defect of its own
// (contribute.rework_base_only_last).
var reworkTrainWithhold = func(StageTrackerItem, reworkDefects) string { return "" }

// hiveAuthoredReworkResidentWorking reports that the hive's own fixer is on
// the row's current head: the tracker observed a delivered fix kick for this
// head inside its window (fix-dispatch) or a working agent whose current
// action is on the PR (agent-now). A claim-ledger row or a kick history entry
// is evidence that somebody once picked the row up, not that anybody holds it
// now, and does not withhold it.
func hiveAuthoredReworkResidentWorking(it StageTrackerItem) (agent string, working bool) {
	ev := it.Remediation
	if ev == nil || ev.Kind != remediationKindKick {
		return "", false
	}
	if ev.Source != "fix-dispatch" && ev.Source != "agent-now" {
		return "", false
	}
	return strings.TrimSpace(ev.Actor), true
}

// hiveAuthoredReworkLaneVerdict is the ONE admission decision for a
// hive-authored rework row, shared by the listing and the claim-time
// re-check (authorOwnedReworkLaneVerdict routes here). In order: a head no
// worker can push or that is not a worker's to move is not lane work; a head
// something else has in hand is lane work the lane withholds by name; a row
// with no defect a push repairs is not rework, unless it is the hive's own
// draft past hub.pr_wait_own_draft_idle, which is admitted with finishDraft
// to be finished or closed; the rest is offered.
func (s *Server) hiveAuthoredReworkLaneVerdict(it StageTrackerItem, role string, claims *clankerLaneClaimStore) authorOwnedLaneVerdict {
	if it.FromFork && !it.MaintainerCanModify {
		// No worker credential pushes this fork's branch.
		return authorOwnedLaneVerdict{skip: true}
	}
	if it.Superseded != nil {
		return authorOwnedLaneVerdict{skip: true}
	}
	for _, m := range []string{modNeedsHuman, modNeedsDecision, modBlocked, modUnauthorized} {
		if slices.Contains(it.Modifiers, m) {
			// A person's gate or a dependency: nothing a worker's push settles.
			return authorOwnedLaneVerdict{skip: true}
		}
	}
	finishDraft := slices.Contains(it.Modifiers, modDraft)
	var draftOfferAt time.Time
	if finishDraft {
		if stageTrackerSentinelHeld(it) || it.OnHold || stageTrackerOnHold(it) {
			return authorOwnedLaneVerdict{skip: true}
		}
		var own bool
		draftOfferAt, own = s.simpleOwnDraftOfferAt(it)
		if !own {
			return authorOwnedLaneVerdict{skip: true}
		}
	}
	settled := false
	if claims != nil {
		if finishDraft && role == "" {
			settled = claims.settledAtHeadAnyRole(it.Repo, it.Number, it.Head)
		} else {
			settled = claims.settledFor(role, it.Repo, it.Number, it.Head)
		}
	}
	if settled {
		return authorOwnedLaneVerdict{skip: true}
	}
	if finishDraft && simpleLaneNow(claims).Before(draftOfferAt) {
		return authorOwnedLaneVerdict{skip: true, draftOfferAt: draftOfferAt}
	}
	if row, held := s.laneNoWorkWithheld(claims, it.Repo, it.Number, it.Head, it.Title, it.URL); held {
		return authorOwnedLaneVerdict{withheldReason: row.Reason, detail: row.Detail}
	}
	if hold := hiveAuthoredReworkLaneHold(it); hold != "" {
		return authorOwnedLaneVerdict{withheldReason: withheldReasonInFlight, detail: hold}
	}
	if it.Deferral != nil {
		return authorOwnedLaneVerdict{withheldReason: withheldReasonInFlight, detail: hiveReworkHeldDeferred}
	}
	if it.Rebase != nil && it.Rebase.Delivered {
		// The fixer was handed this rebase attempt and its deadline has not
		// passed. An attempt that is only routed or still to come is the
		// queue behind the fixer's one session: exactly the rework a free
		// worker should take, so it holds nothing.
		return authorOwnedLaneVerdict{withheldReason: withheldReasonInFlight, detail: hiveReworkHeldRebaseLoop}
	}
	if it.RebaseMerge != nil {
		// The follow-through merges the next clean head of a hive-authored
		// PR under the maintainer's approval (pkg/rebasemerge): a worker's
		// head must not be the one it merges.
		return authorOwnedLaneVerdict{withheldReason: withheldReasonInFlight, detail: hiveReworkHeldRebaseMerge}
	}
	if agent, working := hiveAuthoredReworkResidentWorking(it); working && !(it.Remediation.Source == "fix-dispatch" && s.residentFixTurnEnded(it.Repo, it.Number, it.Remediation.Since)) {
		detail := hiveReworkHeldResidentFixer
		if agent != "" {
			detail += " (agent " + agent + ")"
		}
		return authorOwnedLaneVerdict{withheldReason: withheldReasonInFlight, detail: detail}
	}
	defects := stageTrackerReworkDefects(it)
	if !finishDraft && !defects.any() {
		return authorOwnedLaneVerdict{skip: true}
	}
	if hold := reworkTrainWithhold(it, defects); hold != "" {
		return authorOwnedLaneVerdict{withheldReason: withheldReasonInFlight, detail: hold}
	}
	var noProgressRec clankerLaneNoProgress
	var noProgressExhausted bool
	if finishDraft && role == "" {
		noProgressRec, noProgressExhausted = claims.noProgressExhaustedAnyRole(it.Repo, it.Number, it.Head)
	} else {
		noProgressRec, noProgressExhausted, _ = claims.noProgressAt(role, it.Repo, it.Number, it.Head)
	}
	if noProgressExhausted {
		// The lane already spent its turns on this head and none of them
		// pushed (hivecommons/hive#25999). The release answer reports the
		// bound for every issue role's lane, this one included, so the
		// verdict must withhold what the answer says the lane withholds:
		// without this leg a hive-authored rework row kept being handed to
		// worker after worker on the same head while the answer claimed
		// the lane had stopped offering it.
		return authorOwnedLaneVerdict{withheldReason: withheldReasonNoProgress, detail: clankerLaneNoProgressDetail(noProgressRec)}
	}
	if finishDraft && s.simpleOwnDraftSpent(it) {
		v := authorOwnedLaneVerdict{withheldReason: withheldReasonNoProgress, detail: simpleUnmovedFinding("push or a close")}
		if _, on := s.prTakeoverLimit(); on {
			v.takeover, v.retryAt = takeoverPaused, s.simpleOwnDraftRetryAt(it)
		}
		return v
	}
	return authorOwnedLaneVerdict{admitted: true, finishDraft: finishDraft}
}

// hiveAuthoredReworkLaneHold is stageTrackerAuthorOwnedLaneHold for the hive's
// own PR, except that a "pushed" head that conflicts with its base
// does not hold the row. At 070 the push pill reads "pushed" until the head
// changes (stageTrackerPushSettling), and no CI run or re-review ends a
// conflict, so holding on it kept a conflicting PR from every worker for as
// long as nobody pushed (hivecommons/hive#26533). A green draft is not held
// for review either, because nobody reviews a draft. Checks still running on
// the head, same-head checks running again (push state "checking"), a rework
// its lane holds and a maintainer's hold apply as before.
func hiveAuthoredReworkLaneHold(it StageTrackerItem) string {
	if it.Push != nil && it.Push.State == pushStatePushed && stageTrackerReworkDefects(it).Conflicting {
		// it is a copy: the caller's row keeps its push.
		it.Push = nil
	}
	hold := stageTrackerAuthorOwnedLaneHold(it)
	if hold == stageTrackerLaneHeldPushReview && slices.Contains(it.Modifiers, modDraft) {
		it.Push = nil
		return stageTrackerAuthorOwnedLaneHold(it)
	}
	return hold
}

// hiveAuthoredReworkPushRefusal says why login may not be handed a
// hive-authored rework row on the REST lane, or "" when it may. A lane worker
// pushes with the git login of its own machine: the claim answer lends no
// credential (handleClankerRoleWorkClaim), so a login GitHub does not let
// push the PR's branch would claim work it can only fail. The answer is the
// fix queue's own push-access read (fixPushAccessFor), cached there; an
// unreadable answer refuses nothing, as it does for a relay.
func (s *Server) hiveAuthoredReworkPushRefusal(ctx context.Context, login, repo string, number int) string {
	if s == nil || s.contributeHub == nil || strings.TrimSpace(login) == "" {
		return ""
	}
	if s.contributeHub.fixPushAccessFor(ctx, login, repo, number) != fixAccessDenied {
		return ""
	}
	return "@" + login + " cannot push this pull request's branch: a lane worker pushes with its own login and the claim lends no credential, so the rework goes to a worker with write access to the repository (a relay may be lent a key where hub.contribute_fix_lent_push allows it)"
}

// hiveAuthoredReworkClaimRefusal is the claim-time push check for the REST
// lane: when repo#number is a hive-authored rework row the lane offers and
// the caller cannot push its branch, the claim is refused with the reason,
// before the exclusion lock is taken (the read may reach GitHub).
func (s *Server) hiveAuthoredReworkClaimRefusal(ctx context.Context, login, repo string, number int) string {
	if s == nil || !s.hiveAuthoredReworkEnabled() {
		return ""
	}
	trackerItems, ok := s.contributeTrackerItems(ctx)
	if !ok {
		return ""
	}
	want := normalizeClankerLaneRepo(repo)
	for _, it := range trackerItems {
		if it.Number != number || it.Kind != "pr" || !laneRepoMatches(it.Repo, want) {
			continue
		}
		if !s.hiveAuthoredLaneRow(it) {
			return ""
		}
		return s.hiveAuthoredReworkPushRefusal(ctx, login, s.canonicalLaneRepo(it.Repo), number)
	}
	return ""
}

// withoutUnpushableHiveRework moves the hive-authored rework rows the caller
// is known not to be able to push from a lane page to its withheld list, with
// the reason, so the listing does not offer what the claim refuses. Only an
// answer already in the push-access cache is used: a listing never reads
// GitHub per row, and a row not checked yet stays offered until a claim on it
// is answered.
func (s *Server) withoutUnpushableHiveRework(login string, items []clankerRoleWorkItem, withheld []clankerRoleWorkWithheld) ([]clankerRoleWorkItem, []clankerRoleWorkWithheld) {
	if s == nil || s.contributeHub == nil || strings.TrimSpace(login) == "" || len(items) == 0 {
		return items, withheld
	}
	hub := s.contributeHub
	kept := items[:0:0]
	for _, it := range items {
		if !it.HiveAuthored || it.Source != clankerLaneSourceRework {
			kept = append(kept, it)
			continue
		}
		access, cached := hub.fixCachedPushAccess(login, s.canonicalLaneRepo(it.Repo), it.Number)
		if !cached || access != fixAccessDenied {
			kept = append(kept, it)
			continue
		}
		row := clankerWithheldRow(AdmissionWithheldItem{
			Repo: it.Repo, Number: it.Number, Title: it.Title, URL: it.URL,
			Reason: withheldReasonInFlight,
			Detail: hiveReworkWithheldCannotPush,
		})
		// The row is this caller's own: it carries the relay's key and words
		// for the same refusal instead of the shared row's "in flight".
		row.Filtered, row.Short = filterReworkCannotPush, hiveReworkCannotPushShort
		withheld = append(withheld, row)
	}
	return kept, withheld
}

// reworkHandoutAge is how long ago the stage record last booked a hand-out of
// the PR to a worker, and whether it has one.
func reworkHandoutAge(rec stagelabels.Record, now time.Time) (time.Duration, bool) {
	at := rec.ReworkRequeue.At
	if at.IsZero() || at.After(now) {
		return 0, false
	}
	return now.Sub(at), true
}

// hiveAuthoredReworkWithheld returns the withheld reason and words of
// repo#number when it is a hive-authored rework row the issue lane withholds,
// for a refused claim's answer. Empty when the item is not such a row.
func (s *Server) hiveAuthoredReworkWithheld(ctx context.Context, kind clankerLaneKind, role, repo string, number int) (reason, detail string) {
	if s == nil || kind != clankerLaneIssues || !s.hiveAuthoredReworkEnabled() {
		return "", ""
	}
	trackerItems, ok := s.contributeTrackerItems(ctx)
	if !ok {
		return "", ""
	}
	want := normalizeClankerLaneRepo(repo)
	for _, it := range trackerItems {
		if it.Number != number || it.Kind != "pr" || !laneRepoMatches(it.Repo, want) || !s.hiveAuthoredLaneRow(it) {
			continue
		}
		v := s.hiveAuthoredReworkLaneVerdict(it, role, s.clankerLaneClaims())
		if v.withheldReason == "" {
			return "", ""
		}
		return v.withheldReason, nonEmpty(v.detail, withheldReasonLabel(v.withheldReason))
	}
	return "", ""
}

// residentFixerWithheldRows counts the lane's withheld rows that are held by
// the hive's resident fixer, for a relay's idle answer.
func residentFixerWithheldRows(withheld []clankerRoleWorkWithheld) int {
	n := 0
	for _, w := range withheld {
		if w.Reason == withheldReasonInFlight && strings.HasPrefix(w.Detail, hiveReworkHeldResidentFixer) {
			n++
		}
	}
	return n
}

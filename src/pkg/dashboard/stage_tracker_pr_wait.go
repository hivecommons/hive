package dashboard

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A waiting pull request has an owner and a deadline (hivecommons/hive#27329).
//
// "PR waiting" is the Simple row of a pull request in progress that nobody is
// working on. With idle workers on the hive that should last minutes. It
// lasted days, because "nobody is on it" had no owner: a draft was nobody's, a
// bot's red pull request waited for a run that was never asked for, and a
// finished head waited for a person nobody had told.
//
// Every such row is therefore in exactly one of six states. Four have a
// deadline, the fifth is a person's hold and the sixth is stuck:
//
//  1. offered: a hive worker may take it now, or from its deadline on (the
//     hive's own draft still inside its idle limit).
//  2. contributor-online: its author's relay is connected; the deadline is
//     when the adoption clock runs out.
//  3. contributor-offline: its author's relay is away or was never here; the
//     deadline is the shorter offline clock.
//  4. outside: a named thing outside the hive's workers has it (a bot's next
//     run, a run in progress, a rebase the hive already started); the
//     deadline is when the hive looks again.
//  5. hold: a person held it on purpose. No deadline.
//  6. stuck: the hive has no worker to hand this head to and no takeover
//     ends the wait — the hive's own draft the lane will offer to no worker
//     again, a contributor's pull request whose adoption the engine holds,
//     or an offer past its limit that no connected relay can be handed. No
//     deadline; the row reads stuck with the reason (hivecommons/hive#27710).
//
// conflictRulePRWaitUnowned counts the rows in none of them, and the rows
// whose deadline passed with the row still waiting. It must be zero.

// conflictRulePRWaitUnowned is the consistency rule's name in
// StageTrackerConsistency.ByRule.
const conflictRulePRWaitUnowned = "pr-waiting-without-owner-or-deadline"

// The states of StageTrackerPRWait.State.
const (
	prWaitOffered            = "offered"
	prWaitContributorOnline  = "contributor-online"
	prWaitContributorOffline = "contributor-offline"
	prWaitOutside            = "outside"
	prWaitHold               = "hold"
	prWaitStuck              = "stuck"
)

// prWaitThenOwnAuthor is Then on a wait that no takeover ends: the adoption
// engine never takes a person's own pull request over on its own
// (automerge.personAuthored).
const prWaitThenOwnAuthor = "nothing: no takeover runs on this author's own pull request"

// prWaitOverdueSlack is how long past its deadline a row may still wait
// before it is counted: the sweeps that act on a deadline run every few
// minutes, and a row must not be counted between two of their passes.
const prWaitOverdueSlack = 10 * time.Minute

// The owners named where the row names no login.
const (
	prWaitOwnerWorker = "a hive worker"
	prWaitOwnerPerson = "a person"
	prWaitOwnerHive   = "the hive"
)

// StageTrackerPRWait is the `pr_wait` field of a pull request in progress
// that nobody works on.
type StageTrackerPRWait struct {
	// State is one of the six states, or empty when the row is in none.
	State string `json:"state,omitempty"`
	// Owner is who has the row meanwhile: a login, "a hive worker", "the
	// hive" or "a person".
	Owner string `json:"owner,omitempty"`
	// For is what the row waits for, to follow "Waiting for".
	For string `json:"for,omitempty"`
	// Deadline is when the wait ends on its own. Absent on a hold.
	Deadline *time.Time `json:"deadline,omitempty"`
	// Then is what the hive does at the deadline.
	Then string `json:"then,omitempty"`
	// Overdue is true when the deadline passed more than the sweeps' slack
	// ago and the row still waits.
	Overdue bool `json:"overdue,omitempty"`
	// retry: stuck only until workers are offered it again.
	retry bool
}

// The words a waiting chevron reads after "PR waiting" (StageTrackerSimple.Wait),
// short enough for the chevron. Where the wait ends on its own the page puts
// the time after them: "worker takes it at 16:27".
const (
	prWaitWordsHold        = "on hold"
	prWaitWordsOffered     = "offered to a worker"
	prWaitWordsOwnDraft    = "worker takes it"
	prWaitWordsHiveCloses  = "hive closes it"
	prWaitWordsHiveReruns  = "hive re-runs its CI"
	prWaitWordsCIRunning   = "CI is running again"
	prWaitWordsHiveStep    = "the hive has it"
	prWaitWordsTakeover    = "hive takes it over from "
	prWaitWordsAuthorPush  = " to push"
	prWaitWordsNextRunOf   = "'s next run"
	prWaitWordsUnowned     = "nobody has it"
	prWaitWordsStuck       = "stuck"
	prWaitWordsOwnDraftFor = "this draft to rest for its idle limit"
	// prWaitForNoTaker is the `for` of an offer past its limit that no relay
	// can be handed: the take has nobody to run it, so the row is stuck with
	// this reason instead of resting as a bare offer
	// (hivecommons/hive#27710).
	prWaitForNoTaker = "a worker to take it: no relay that can be handed lane rework is connected"
)

// prWaitForCovered is the `for` of a row whose change another open pull request
// already carries; the number follows.
const prWaitForCovered = "the pull request that already carries this change: #"

// words is what the chevron says the row waits for, and until is when that
// wait ends on its own (nil where the row names no time worth showing: an
// offer's deadline only says when it is counted, and a wait whose time has
// passed says the step that is due, never the time itself — overdue is not
// a resting state, hivecommons/hive#27710).
// Never empty: a row in no state says that nobody has it.
func (w *StageTrackerPRWait) words() (text string, until *time.Time) {
	if w == nil {
		return "", nil
	}
	owner := strings.TrimSuffix(strings.TrimSpace(w.Owner), botLoginSuffix)
	switch w.State {
	case prWaitHold:
		return prWaitWordsHold, nil
	case prWaitStuck:
		return prWaitWordsStuck, nil
	case prWaitOffered:
		if w.For == prWaitWordsOwnDraftFor {
			return prWaitWordsOwnDraft, w.Deadline
		}
		// Past its limit the offer still runs — the row is on offer now —
		// and the miss is counted (Overdue), not shown as a past promise.
		return prWaitWordsOffered, nil
	case prWaitContributorOnline, prWaitContributorOffline:
		if w.Deadline == nil {
			// No takeover is coming (adoption off): the author's push is
			// all there is to wait for.
			return nonEmpty(owner, "its author") + prWaitWordsAuthorPush, nil
		}
		if w.Overdue {
			// The takeover is due: the adoption sweep runs it, so the row
			// says that instead of resting on the time it missed.
			return prWaitWordsTakeover + nonEmpty(owner, "its author"), nil
		}
		return prWaitWordsTakeover + nonEmpty(owner, "its author"), w.Deadline
	case prWaitOutside:
		switch {
		case w.Owner != prWaitOwnerHive:
			text = nonEmpty(owner, "the bot") + prWaitWordsNextRunOf
		case w.For == noChangeWaitRerun:
			text = prWaitWordsHiveReruns
		case w.For == noChangeWaitRunning:
			text = prWaitWordsCIRunning
		case strings.HasPrefix(w.For, prWaitForCovered):
			text = "carried on in " + strings.TrimPrefix(w.For, strings.TrimSuffix(prWaitForCovered, "#"))
		case strings.HasPrefix(w.Then, "the hive closes it"):
			// The one outside wait that may show a time already past: the
			// supersession sweep owns the close, and its lateness is
			// counted (wait-deadline-in-the-past).
			return prWaitWordsHiveCloses, w.Deadline
		default:
			text = prWaitWordsHiveStep
		}
		return text, nil
	}
	return prWaitWordsUnowned, nil
}

// unowned reports the rows the consistency rule counts. A stuck row is not
// one: it says so itself.
func (w *StageTrackerPRWait) unowned() bool {
	return w != nil && w.State != prWaitHold && w.State != prWaitStuck && (w.State == "" || w.Overdue)
}

// prWaitFacts is what the classification reads besides the row.
type prWaitFacts struct {
	now time.Time
	// offered: a lane offers the row to workers now.
	offered bool
	// inFlight names the machine step that has the row (CI on a pushed
	// head, the hive's rebase), "" when none does.
	inFlight string
	// ownDraftAt is when the hive's own draft goes on offer; ownDraft is
	// false for any other row.
	ownDraft   bool
	ownDraftAt time.Time
	// offerLimit and recheck are hub.pr_wait_offer_limit and
	// hub.pr_wait_recheck.
	offerLimit, recheck time.Duration
	// clock is the adoption clock (governor.labels.stage).
	clock stageTrackerAdoptionClock
	// draftTakeoverOff: the hive takes no contributor's draft over
	// (config.Config.DraftTakeoverEnabled).
	draftTakeoverOff bool
	// withheld is why the lane does not offer the row though nothing is in
	// flight on it: its base is red, a worker left a finding, its turns are
	// spent. "" when the lane offers it or skips it.
	withheld string
	// noWorker: the lane withholds the row for a person's answer (its turns
	// are spent, or a worker left a finding), so no worker will be offered
	// this head again.
	noWorker bool
	// retryAt is when a pull request workers keep failing on is offered to
	// them again, and failing how often and how it failed (fix_attempts.go).
	retryAt time.Time
	failing string
	// copyAt is when the hive copies a head no worker may push the fix to
	// (simple_takeover.go).
	copyAt time.Time
	// reofferedAt is when the hive last put a failing head back on offer: its
	// offer limit counts from then (retryOfferedAt).
	reofferedAt time.Time
	// ownAuthor: the pull request is a person's own, or an owner's, which no
	// automatic takeover touches.
	ownAuthor bool
	// noTaker: no relay can be handed a row the lane offers. An offer past
	// its limit then has nobody to run its take, so the row is stuck with
	// prWaitForNoTaker instead of resting as a bare offer the count carries
	// (hivecommons/hive#27710).
	noTaker bool
}

// stageTrackerPRWaits reports the rows the invariant is about: a pull request
// that reads "PR in progress", asks nobody, and has nobody working on it.
func stageTrackerPRWaits(it StageTrackerItem, simple StageTrackerSimple) bool {
	return it.Kind == "pr" && simple.Stage == simpleStagePR && !simple.NeedsDecision && it.Work != nil && !it.Work.Active
}

// stageTrackerPRWaitOf puts a waiting pull request in its state. nil when the
// row is not one the invariant is about.
func stageTrackerPRWaitOf(it StageTrackerItem, simple StageTrackerSimple, f prWaitFacts) *StageTrackerPRWait {
	if !stageTrackerPRWaits(it, simple) {
		return nil
	}
	quiet := stageTrackerQuietSince(it)
	// until is a deadline counted from when the row last moved. A row that
	// does not say when that was gets none, and is counted.
	until := func(d time.Duration) *time.Time {
		if quiet.IsZero() || d <= 0 {
			return nil
		}
		at := quiet.Add(d)
		return &at
	}
	// recheckAt is the recheck deadline of a wait the hive looks at again
	// (a bot's next run, a step in flight, the no-change CI wait): recheck
	// after the row last moved, restated from the pass that reads it once
	// that time has passed. The look runs in every build pass, so the
	// promise is kept in the pass in which the time passes and the next
	// look is a full recheck away: the row never rests on a time already
	// past (hivecommons/hive#27710), the way a draft the lane withholds
	// already restates its wait.
	recheckAt := func() *time.Time {
		if quiet.IsZero() || f.recheck <= 0 {
			return nil
		}
		at := quiet.Add(f.recheck)
		if f.now.After(at) {
			at = f.now.Add(f.recheck)
		}
		return &at
	}
	author := strings.TrimPrefix(strings.TrimSpace(it.Author), "@")
	draft := slices.Contains(it.Modifiers, modDraft)
	out := &StageTrackerPRWait{}
	switch {
	case simple.Marker == simpleMarkerHold || stageTrackerOnHold(it) || it.OnHold:
		out.State, out.Owner, out.For = prWaitHold, prWaitOwnerPerson, "the hold to come off"
		return out
	case stageTrackerSupersededGracePending(it):
		// A merged pull request replaced it and the hive closes it when the
		// grace window ends (stage_tracker_waiting_for.go).
		ends := it.Superseded.GraceEndsAt
		out.State, out.Owner, out.For = prWaitOutside, prWaitOwnerHive, "the grace window before the hive closes it as replaced by a merged pull request"
		out.Deadline, out.Then = &ends, "the hive closes it, unless someone replied on it"
	case !f.copyAt.IsZero():
		out.State, out.Owner, out.For = prWaitContributorOffline, nonEmpty(author, "its author"), unwritableFor(it)
		if stageTrackerAuthorOnline(it) {
			out.State = prWaitContributorOnline
		}
		at := f.copyAt
		out.Deadline, out.Then = &at, unwritableThen
	case !f.retryAt.IsZero():
		out.State, out.Owner, out.For, out.retry = prWaitStuck, prWaitOwnerWorker, simpleHeldRetry, true
		if f.failing != "" {
			out.For = f.failing
		}
		out.Then = "it is offered to workers again at " + f.retryAt.UTC().Format("15:04") + " UTC"
	case f.offered:
		out.State, out.Owner, out.For = prWaitOffered, prWaitOwnerWorker, "a worker to take it; it is on offer now"
		out.Deadline, out.Then = until(f.offerLimit), "it is counted as work no worker took"
		// No deadline means no quiet time or no limit: such a row gets no
		// later time either, and never reads stuck below.
		if out.Deadline != nil {
			at := prWaitOfferDueAt(laterOf(quiet, f.reofferedAt), f.offerLimit, f.ownDraftAt, f.ownDraft)
			out.Deadline = &at
		}
		if f.noTaker && out.Deadline != nil && !f.now.Before(*out.Deadline) {
			// Overdue is never a resting state (hivecommons/hive#27710): the
			// offer's take has nobody to be handed to, so the row is stuck
			// with that reason instead of resting as a bare offer. The state
			// is read again on every pass: the offer returns when a relay
			// connects, and a lane worker that polls the lane can still take
			// the row.
			out.State, out.Owner, out.For = prWaitStuck, prWaitOwnerPerson, prWaitForNoTaker
			out.Deadline, out.Then = nil, "nothing: no relay is connected to be handed it; the offer returns when one connects"
		}
	case f.ownDraft && !f.now.Before(f.ownDraftAt) && f.withheld != "" && f.noWorker:
		// Overdue is not a resting state: no worker will be offered this
		// head, so the row is stuck and says why (hivecommons/hive#27710).
		out.State, out.Owner, out.For = prWaitStuck, prWaitOwnerPerson, f.withheld
		out.Then = "nothing: no worker is offered it until someone pushes to it or closes it"
	case f.ownDraft && !f.now.Before(f.ownDraftAt) && nonEmpty(f.withheld, f.inFlight) != "":
		// Its idle limit ran out and the lane still does not offer it. The
		// promise "a worker takes it at <time>" is over: say what holds it
		// and when the hive looks again (hivecommons/hive#27691,
		// hivecommons/hive#27710).
		out.State, out.Owner, out.For = prWaitOutside, prWaitOwnerHive, nonEmpty(f.withheld, f.inFlight)
		at := f.now.Add(f.recheck)
		out.Deadline, out.Then = &at, "the hive looks at it again"
	case f.ownDraft:
		out.State, out.Owner, out.For = prWaitOffered, prWaitOwnerWorker, prWaitWordsOwnDraftFor
		at := f.ownDraftAt
		out.Deadline, out.Then = &at, "it is offered to a worker to finish or close"
	case it.Actor == StageActorBot || stageTrackerBotAuthor(it.Author, it.AuthorKind):
		out.State, out.Owner = prWaitOutside, nonEmpty(author, "the bot that opened it")
		out.For = strings.TrimSuffix(out.Owner, botLoginSuffix) + "'s next run"
		out.Deadline, out.Then = recheckAt(), "the hive looks at it again"
	case f.inFlight != "":
		out.State, out.Owner, out.For = prWaitOutside, prWaitOwnerHive, f.inFlight
		out.Deadline, out.Then = recheckAt(), "the hive looks at it again"
	case it.noChangeWait == noChangeWaitRunning || it.noChangeWait == noChangeWaitRerun:
		out.State, out.Owner, out.For = prWaitOutside, prWaitOwnerHive, it.noChangeWait
		out.Deadline, out.Then = recheckAt(), "the hive looks at it again"
	case author != "" && stageTrackerTakeoverRefused(it) != "":
		// The engine refuses this fork's takeover on every pass while the
		// guard stands, so the row names the guard and promises nothing
		// (hivecommons/hive#29176).
		out.State, out.Owner = prWaitStuck, prWaitOwnerPerson
		out.For = stageTrackerTakeoverRefused(it).Words()
		out.Then = "nothing: the hive does not take it over while that stands"
	case author != "" && it.AuthorKind != authorKindHive && it.Adoption != nil && it.Adoption.BlockedBy != "" && !it.takeoverDue:
		// The engine holds the adoption on this head, and the lane offers
		// the row to no worker (an offered row never reaches this case):
		// the takeover the wait would promise will not come while the hold
		// stands, so the row is stuck with the hold's reason instead of a
		// time the engine will not keep (hivecommons/hive#27710).
		out.State, out.Owner = prWaitStuck, nonEmpty(author, "its author")
		out.For = stageTrackerAdoptionBlockedText(it.Adoption.BlockedBy, it.Adoption.Policy)
		out.Then = "nothing: the adoption hold stands until an operator adopts the pull request or its author pushes to it"
	case author != "" && it.AuthorKind != authorKindHive:
		stageTrackerPRWaitContributor(it, author, draft, quiet, f, out)
	default:
		// Nobody has it and nothing ends the wait.
	}
	if out.Deadline != nil && f.now.After(out.Deadline.Add(prWaitOverdueSlack)) {
		out.Overdue = true
	}
	return out
}

// stageTrackerPRWaitContributor fills the two contributor states: the row
// waits for its author, and the adoption clock says until when. A pull
// request the engine already runs a clock on (presence.adopt_at) keeps that
// time. A draft is not nudged, so its clock counts from when it last moved: the
// time the engine itself takes it over at (automerge.DraftAdoption).
func stageTrackerPRWaitContributor(it StageTrackerItem, author string, draft bool, quiet time.Time, f prWaitFacts, out *StageTrackerPRWait) {
	p := it.Presence
	online := p != nil && p.Kind == presenceKindClanker && p.State == presenceStateOnline
	registered := p != nil && p.Kind == presenceKindClanker && p.State != presenceStateUnknown
	out.Owner = author
	out.State, out.For = prWaitContributorOffline, author+" to push"
	if online {
		out.State, out.For = prWaitContributorOnline, author+"'s relay, which is online, to push"
	}
	if draft {
		out.For += " or mark this draft ready for review"
	}
	if !f.clock.Enabled {
		// The operator switched adoption off: the hive takes nothing over,
		// and the wait is the author's for as long as it lasts. It carries
		// no deadline and is not counted: the setting is the operator's.
		out.Then = "nothing: adoption is off (governor.labels.stage.adoption.enabled)"
		return
	}
	out.Then = "the hive takes it over: it opens its own pull request with the author's commits and sign-off, and never pushes to the author's branch"
	if p != nil && p.AdoptAt != nil {
		at := *p.AdoptAt
		out.Deadline = &at
		return
	}
	// A repository opted into the takeover timer for a person's pull request
	// (hivecommons/hive#19395): its time is the notice's, once posted.
	if pt := it.PersonTakeover; pt != nil {
		out.Deadline = pt.At
		if pt.At == nil {
			out.Then = "the hive posts a takeover notice after " + pt.After + " with no activity on work it can do, and takes it over " + pt.Grace + " later"
		}
		return
	}
	// The listing's kind reads no body, so a workflow's pull request can
	// read human here; the engine does not treat it as a person's.
	if f.ownAuthor || (it.AuthorKind == authorKindHuman && !it.workflowOpened) {
		out.Then = prWaitThenOwnAuthor
		return
	}
	if draft {
		if f.draftTakeoverOff {
			// As with adoption off: no takeover will come, so no deadline.
			out.Then = "nothing: draft takeover needs hub.pr_wait_own_draft_idle and, in detailed mode, contribute.hive_authored_rework"
			return
		}
		presence := automerge.ContributorPresence{Registered: registered, Online: online}
		if p != nil && p.LastSeen != nil {
			presence.LastSeen = *p.LastSeen
		}
		if v := automerge.DraftAdoption(nonEmpty(it.Head, "draft"), quiet, f.clock.AdoptionClock, f.now, presence, true); v.Running {
			out.Deadline = &v.At
		}
		return
	}
	wait := orDefault(f.clock.AdoptAfterUnregistered, config.DefaultAdoptAfterUnregistered)
	switch {
	case online:
		wait = f.clock.GraceOnline
	case registered:
		wait = orDefault(f.clock.AdoptAfterOffline, config.DefaultAdoptAfterOffline)
	}
	if quiet.IsZero() || wait <= 0 {
		return
	}
	at := quiet.Add(wait)
	out.Deadline = &at
}

// stageTrackerPRWaitFacts reads the lane and the configuration for one row.
func (s *Server) stageTrackerPRWaitFacts(it StageTrackerItem, now time.Time) prWaitFacts {
	f := prWaitFacts{now: now, offerLimit: config.DefaultPRWaitOfferLimit, recheck: config.DefaultPRWaitRecheck}
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return f
	}
	f.offerLimit, f.recheck = s.deps.Config.HubView().EffectivePRWaitOfferLimit(), s.deps.Config.HubView().EffectivePRWaitRecheck()
	f.clock = s.stageTrackerAdoptionClock()
	f.draftTakeoverOff = !s.deps.Config.DraftTakeoverEnabled()
	f.ownAuthor = s.stageTrackerOwnAuthored(it)
	f.noTaker = s.stageTrackerOfferNoTaker()
	f.reofferedAt = s.retryOfferedAt(it)
	if !s.simpleWorkflow() {
		if !s.hiveAuthoredLaneRow(it) || !s.simpleOwnDraft(it) {
			f.offered = s.stageTrackerPoolOffered(it)
			return f
		}
		if _, carried := s.stackCarriedHold(it.Repo, it.Number, it.Head); !carried {
			v := s.authorOwnedReworkLaneVerdict(it, "", nil, s.clankerLaneClaims())
			if v.skip {
				f.ownDraftAt, f.ownDraft = v.draftOfferAt, v.draftOfferAt.After(now)
				return f
			}
			f.ownDraftAt, f.ownDraft = s.simpleOwnDraftOfferAt(it)
			f.offered = v.admitted
			f.retryAt = v.retryAt
			inFlight := v.withheldReason == withheldReasonInFlight || v.withheldReason == withheldReasonSettledAfterPush
			f.noWorker = !v.admitted && (v.withheldReason == withheldReasonNoProgress || v.withheldReason == completionVerdictNeedsDecision)
			if !v.admitted && !v.skip && !inFlight {
				f.withheld = nonEmpty(strings.TrimSpace(v.detail), strings.TrimSpace(v.withheldReason))
			}
			if !v.admitted && !v.skip && inFlight {
				f.inFlight = v.detail
			}
		}
		return f
	}
	f.ownDraftAt, f.ownDraft = s.simpleOwnDraftOfferAt(it)
	// The same verdict the lane's claim-time re-check applies, so pr_wait
	// cannot name an offer a claim would refuse — a held duplicate
	// included (hivecommons/hive#29023).
	v := s.reworkLaneVerdictOf(it, "", nil, s.clankerLaneClaims())
	f.offered = v.admitted
	if v.takeover == takeoverPaused || it.loneAsk && now.Before(it.retryAt) {
		f.retryAt, f.failing = v.retryAt, failingSummary(s.failingAttempts(it.Repo, it.Number), now)
		if it.loneAsk {
			f.retryAt = it.retryAt
		}
	}
	if v.takeover == takeoverAuthorFirst && !it.loneAsk {
		f.copyAt = v.retryAt
	}
	if v.takeover != takeoverNone || it.loneAsk {
		// Nobody is asked: the next sweep hands it to somebody else.
		v.withheldReason, v.detail = withheldReasonInFlight, simpleHeldTakeover
		if v.takeover == takeoverCovered && !it.loneAsk {
			rec, _ := s.stageStoreOrShared().Get(stagelabels.Key(s.canonicalLaneRepo(it.Repo), it.Number))
			v.detail = prWaitForCovered + strconv.Itoa(rec.CopyOutcomeOf(it.Head).CoveredBy)
		}
	}
	inFlight := v.withheldReason == withheldReasonInFlight || v.withheldReason == withheldReasonSettledAfterPush
	f.noWorker = !v.admitted && v.withheldReason == completionVerdictNeedsDecision
	if !v.admitted && !v.skip && !inFlight {
		f.withheld = strings.TrimSpace(v.detail)
		if f.withheld == "" {
			f.withheld = strings.TrimSpace(v.withheldReason)
		}
	}
	if !v.admitted && !v.skip && inFlight && v.detail != simpleHeldFork {
		// A fork nobody here may push to is its author's to move, or the
		// adoption's: it is a contributor wait, not a step in flight.
		f.inFlight = v.detail
	}
	return f
}

// prWaitOfferDueAt is when an offer's limit runs out: the limit after the row
// last moved, or after the hive's own draft went on offer when that is later
// (it went on offer when its idle limit ran out, not when it last moved). The
// one place the offer deadline is computed: pr_wait's deadline and the lane's
// offer_past_limit mark both read it, so the board and the lane cannot name
// different times (hivecommons/hive#27710).
func prWaitOfferDueAt(quiet time.Time, limit time.Duration, ownDraftAt time.Time, ownDraft bool) time.Time {
	if ownDraft && ownDraftAt.After(quiet) {
		return ownDraftAt.Add(limit)
	}
	return quiet.Add(limit)
}

// stageTrackerOfferNoTaker reports whether no relay can be handed a row the
// lane offers (the reason is prWaitForNoTaker). With the relay hand-out
// switched off there is none either: a lane worker polling the lane can still
// take the row, so the offer stays the honest reading
// (hivecommons/hive#27710).
func (s *Server) stageTrackerOfferNoTaker() bool {
	hub := s.contributeHub
	if hub == nil || !hub.relayLaneReworkEnabled() {
		return false
	}
	return hub.laneReworkTakers() == 0
}

// stageTrackerSetPRWait sets `pr_wait` on a waiting pull request and reports
// whether the consistency rule counts the row.
func (s *Server) stageTrackerSetPRWait(it *StageTrackerItem, simple StageTrackerSimple, now time.Time) bool {
	if !stageTrackerPRWaits(*it, simple) {
		it.PRWait = nil
		return false
	}
	it.PRWait = stageTrackerPRWaitOf(*it, simple, s.stageTrackerPRWaitFacts(*it, now))
	stageTrackerSayPRWait(it)
	stageTrackerMarkPastWait(it, now)
	return it.PRWait.unowned()
}

// conflictRuleWaitDeadlinePast: a row names a time that has passed. A wait
// with a time is a promise the hive keeps or restates in the pass in which
// the time passes; this must be zero (hivecommons/hive#27691).
const conflictRuleWaitDeadlinePast = "wait-deadline-in-the-past"

// stageTrackerMarkPastWait marks a row whose wait names a time already past
// as overdue at once, without the slack the count of unowned waits allows, so
// the page says "overdue" and never shows a past time as if it were ahead.
func stageTrackerMarkPastWait(it *StageTrackerItem, now time.Time) {
	if it.Simple == nil || it.Simple.WaitUntil == nil || !now.After(*it.Simple.WaitUntil) {
		return
	}
	it.Simple.WaitOverdue = true
}

// stageTrackerWaitDeadlinePast reports a row that shows a past time.
func stageTrackerWaitDeadlinePast(it StageTrackerItem, now time.Time) bool {
	return it.Simple != nil && it.Simple.WaitUntil != nil && now.After(*it.Simple.WaitUntil)
}

// stageTrackerSayPRWait puts the wait on the Simple row itself, so the
// chevron reads "PR waiting · worker takes it at 16:27" and never a bare
// "PR waiting" (hivecommons/hive#27632). A bot's pull request that the lane
// offers to workers also stops saying, in its caption and its finisher
// reason, that the hive does not fix bot pull requests: both cannot be true,
// and the offer is the one the lane acts on.
func stageTrackerSayPRWait(it *StageTrackerItem) {
	w := it.PRWait
	if w == nil || it.Simple == nil {
		return
	}
	it.Simple.Wait, it.Simple.WaitUntil = w.words()
	it.Simple.WaitOverdue = w.Overdue
	if w.State != prWaitOffered || !(it.Actor == StageActorBot || stageTrackerBotAuthor(it.Author, it.AuthorKind)) {
		return
	}
	offer := "offered to a hive worker to fix; the bot's next run also replaces it"
	if strings.Contains(it.Caption, stageTrackerBotWaitWords) {
		it.Caption = strings.Replace(it.Caption, stageTrackerBotWaitWords, offer, 1)
	}
	if strings.Contains(it.FinisherReason, stageTrackerBotWaitWords) {
		it.FinisherReason = strings.Replace(it.FinisherReason, stageTrackerBotWaitWords, offer, 1)
	}
}

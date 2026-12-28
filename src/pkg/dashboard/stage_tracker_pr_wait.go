package dashboard

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github/automerge"
)

// A waiting pull request has an owner and a deadline (hivecommons/hive#27329).
//
// "PR waiting" is the Simple row of a pull request in progress that nobody is
// working on. With idle workers on the hive that should last minutes. It
// lasted days, because "nobody is on it" had no owner: a draft was nobody's, a
// bot's red pull request waited for a run that was never asked for, and a
// finished head waited for a person nobody had told.
//
// Every such row is therefore in exactly one of five states. Four have a
// deadline, and the fifth is a person's hold:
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
//
// conflictRulePRWaitUnowned counts the rows in none of them, and the rows
// whose deadline passed with the row still waiting. It must be zero.

// conflictRulePRWaitUnowned is the consistency rule's name in
// StageTrackerConsistency.ByRule.
const conflictRulePRWaitUnowned = "pr-waiting-without-owner-or-deadline"

// conflictRulePRWaitWordless counts the rows, an issue drawn with its pull
// request's state included, that read "PR waiting" and do not say on the row
// what they wait for. It must be zero (hivecommons/hive#27632).
const conflictRulePRWaitWordless = "pr-waiting-without-words"

// The states of StageTrackerPRWait.State.
const (
	prWaitOffered            = "offered"
	prWaitContributorOnline  = "contributor-online"
	prWaitContributorOffline = "contributor-offline"
	prWaitOutside            = "outside"
	prWaitHold               = "hold"
)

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

// The chevron's words where they are not a login.
const (
	prWaitShortWorker = "a worker"
	prWaitShortCI     = "CI"
	prWaitShortReview = "its review"
	prWaitShortRebase = "a rebase"
	prWaitShortRerun  = "a CI re-run"
	prWaitShortClose  = "the hive to close it"
	prWaitShortRest   = "its idle limit"
)

// prWaitForWorker is what a row on offer waits for.
const prWaitForWorker = "a worker to take it; it is on offer now"

// prWaitStep words a machine step that has the row (prWaitFacts.inFlight, the
// lane's own sentence) to follow "Waiting for", and for the chevron.
func prWaitStep(detail string) (forText, short string) {
	switch {
	case detail == stageTrackerAdoptHeldCI:
		return "CI on its head to finish", prWaitShortCI
	case detail == simpleHeldReview:
		return "the review of its head", prWaitShortReview
	case detail == hiveReworkHeldRebaseLoop:
		return "the hive's fixer to rebase it", prWaitShortRebase
	case detail == hiveReworkHeldRebaseMerge:
		return "a maintainer's rebase-then-merge to finish", prWaitShortRebase
	case strings.HasPrefix(detail, hiveReworkHeldResidentFixer):
		return "the hive's fixer, which is working on this head", prWaitOwnerHive
	case strings.HasPrefix(detail, stageTrackerAdoptHeldLane):
		return "the worker that holds it to push", prWaitShortWorker
	}
	return "the hive to finish a step on it (" + detail + ")", prWaitOwnerHive
}

// prWaitNoChange words the wait of a head a worker reported as needing no
// change, "" where it waits for something else.
func prWaitNoChange(wait string) (owner, forText, short string) {
	switch wait {
	case noChangeWaitRunning:
		return prWaitOwnerHive, "CI, which is running again", prWaitShortCI
	case noChangeWaitRerun:
		return prWaitOwnerHive, "the hive to re-run its CI", prWaitShortRerun
	case noChangeWaitPerson:
		return prWaitOwnerPerson, "a person to re-run or look at its CI", prWaitOwnerPerson
	}
	return "", "", ""
}

// StageTrackerPRWait is the `pr_wait` field of a pull request in progress
// that nobody works on.
type StageTrackerPRWait struct {
	// State is one of the five states, or empty when the row is in none.
	State string `json:"state,omitempty"`
	// Owner is who has the row meanwhile: a login, "a hive worker", "the
	// hive" or "a person".
	Owner string `json:"owner,omitempty"`
	// For is what the row waits for, to follow "Waiting for".
	For string `json:"for,omitempty"`
	// Short is the same in the two or three words the Simple chevron has room
	// for, to follow "PR waiting · ": "a worker", "dependabot", "CI". A
	// waiting row without it is counted (conflictRulePRWaitWordless).
	Short string `json:"short,omitempty"`
	// Deadline is when the wait ends on its own. Absent on a hold.
	Deadline *time.Time `json:"deadline,omitempty"`
	// Then is what the hive does at the deadline.
	Then string `json:"then,omitempty"`
	// Overdue is true when the deadline passed more than the sweeps' slack
	// ago and the row still waits.
	Overdue bool `json:"overdue,omitempty"`
}

// unowned reports the rows the consistency rule counts.
func (w *StageTrackerPRWait) unowned() bool {
	return w != nil && w.State != prWaitHold && (w.State == "" || w.Overdue)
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
	// (config.HubConfig.DraftTakeoverEnabled).
	draftTakeoverOff bool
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
	author := strings.TrimPrefix(strings.TrimSpace(it.Author), "@")
	draft := slices.Contains(it.Modifiers, modDraft)
	out := &StageTrackerPRWait{}
	noChangeOwner, noChangeFor, noChangeShort := prWaitNoChange(it.noChangeWait)
	switch {
	case simple.Marker == simpleMarkerHold || stageTrackerOnHold(it) || it.OnHold:
		out.State, out.Owner, out.For = prWaitHold, prWaitOwnerPerson, "the hold to come off"
		out.Short = prWaitOwnerPerson
		return out
	case stageTrackerSupersededGracePending(it):
		// A merged pull request replaced it and the hive closes it when the
		// grace window ends (stage_tracker_waiting_for.go).
		ends := it.Superseded.GraceEndsAt
		out.State, out.Owner, out.For = prWaitOutside, prWaitOwnerHive, "the grace window before the hive closes it as replaced by a merged pull request"
		out.Short = prWaitShortClose
		out.Deadline, out.Then = &ends, "the hive closes it, unless someone replied on it"
	case f.offered:
		out.State, out.Owner, out.For = prWaitOffered, prWaitOwnerWorker, prWaitForWorker
		out.Short = prWaitShortWorker
		out.Deadline, out.Then = until(f.offerLimit), "it is counted as work no worker took"
		if f.ownDraft && f.ownDraftAt.After(quiet) {
			// It went on offer when its idle limit ran out, not when it
			// last moved.
			at := f.ownDraftAt.Add(f.offerLimit)
			out.Deadline = &at
		}
	case f.ownDraft:
		out.State, out.Owner, out.For = prWaitOffered, prWaitOwnerWorker, "this draft to rest for its idle limit"
		out.Short = prWaitShortRest
		at := f.ownDraftAt
		out.Deadline, out.Then = &at, "it is offered to a worker to finish or close"
	case noChangeFor != "":
		// Before the bot's own case: a worker looked at the head and asked for
		// the re-run, whoever opened the pull request.
		out.State, out.Owner, out.For, out.Short = prWaitOutside, noChangeOwner, noChangeFor, noChangeShort
		out.Deadline, out.Then = until(f.recheck), "the hive looks at it again"
	case it.Actor == StageActorBot || stageTrackerBotAuthor(it.Author, it.AuthorKind):
		out.State, out.Owner = prWaitOutside, nonEmpty(author, "the bot that opened it")
		out.Short = strings.TrimSuffix(out.Owner, botLoginSuffix)
		out.For = out.Short + "'s next run"
		out.Deadline, out.Then = until(f.recheck), "the hive looks at it again"
	case f.inFlight != "":
		out.State, out.Owner = prWaitOutside, prWaitOwnerHive
		out.For, out.Short = prWaitStep(f.inFlight)
		out.Deadline, out.Then = until(f.recheck), "the hive looks at it again"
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
	out.Owner, out.Short = author, author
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
	if draft {
		if f.draftTakeoverOff {
			// As with adoption off: no takeover will come, so no deadline.
			out.Then = "nothing: the hive takes a draft over in the simple workflow only (hub.workflow_mode), while hub.pr_wait_own_draft_idle is on"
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
	f.offerLimit, f.recheck = s.deps.Config.Hub.EffectivePRWaitOfferLimit(), s.deps.Config.Hub.EffectivePRWaitRecheck()
	f.clock = s.stageTrackerAdoptionClock()
	f.draftTakeoverOff = !s.deps.Config.Hub.DraftTakeoverEnabled()
	if !s.simpleWorkflow() {
		// The own-draft offer is the simple workflow's lane (detailed mode
		// offers no draft), so pr_wait must not name an offer that does not
		// exist: hub.pr_wait_own_draft_idle is read in the simple workflow
		// only, and a waiting row here is classified by what detailed mode
		// actually holds it.
		f.offered = s.stageTrackerPoolOffered(it)
		return f
	}
	f.ownDraftAt, f.ownDraft = s.simpleOwnDraftOfferAt(it)
	v := s.simpleReworkLaneVerdict(it, s.clankerLaneClaims())
	f.offered = v.admitted
	inFlight := v.withheldReason == withheldReasonInFlight || v.withheldReason == withheldReasonSettledAfterPush
	if !v.admitted && !v.skip && inFlight && v.detail != simpleHeldFork {
		// A fork nobody here may push to is its author's to move, or the
		// adoption's: it is a contributor wait, not a step in flight.
		f.inFlight = v.detail
	}
	return f
}

// stageTrackerSetPRWait sets `pr_wait` on a waiting pull request and reports
// whether the consistency rule counts the row.
func (s *Server) stageTrackerSetPRWait(it *StageTrackerItem, simple StageTrackerSimple, now time.Time) bool {
	if !stageTrackerPRWaits(*it, simple) {
		it.PRWait = nil
		return false
	}
	it.PRWait = stageTrackerPRWaitOf(*it, simple, s.stageTrackerPRWaitFacts(*it, now))
	return it.PRWait.unowned()
}

// stageTrackerRidePRWait gives an issue the `pr_wait` of the pull request whose
// state it was given, so its row names the same wait. An issue whose row waits
// while its pull request asks a person, on that pull request's own row, waits
// for that decision.
func stageTrackerRidePRWait(it, pr *StageTrackerItem) {
	it.PRWait = nil
	if pr == nil || !stageTrackerReadsPRWaiting(*it) {
		return
	}
	if pr.PRWait != nil {
		wait := *pr.PRWait
		it.PRWait = &wait
		return
	}
	if pr.Simple != nil && pr.Simple.NeedsDecision {
		on := "a decision on #" + strconv.Itoa(pr.Number)
		it.PRWait = &StageTrackerPRWait{State: prWaitOutside, Owner: prWaitOwnerPerson, For: on, Short: on, Then: "nothing: the question is on that pull request's row"}
	}
}

// stageTrackerReadsPRWaiting reports a resolved row whose Simple chevron reads
// "PR waiting" (stageTrackerSimpleLabel in tracker-row-simple.js).
func stageTrackerReadsPRWaiting(it StageTrackerItem) bool {
	return it.Simple != nil && it.Simple.Stage == simpleStagePR && !it.Simple.NeedsDecision && !it.Simple.parked() && it.Work != nil && !it.Work.Active
}

// stageTrackerPRWaitWordless reports a row conflictRulePRWaitWordless counts.
func stageTrackerPRWaitWordless(it StageTrackerItem) bool {
	return stageTrackerReadsPRWaiting(it) && (it.PRWait == nil || it.PRWait.Short == "" || it.PRWait.For == "")
}

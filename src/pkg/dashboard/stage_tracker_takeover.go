package dashboard

import (
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The operator's takeover actions on a PR waiting on a contributor's
// clanker (hivecommons/hive#15038): a 072 / 071 clanker PR carries
// `takeover` — whether Adopt now and Reroute are offered (and why not), the
// online clankers a reroute can target, a pending reroute ("rerouted →
// @X") and a pending forced adoption. The unclaimed-queue release
// (hivecommons/hive#25040) rides the same gate. The SPA builds the ⋯ menu
// items, the consequence lines and the pills from it; the needs-human
// popover lists the same options when the blocker is waiting on the
// contributor.

// StageTrackerTakeover is the `takeover` field of a 072 / 071 clanker PR row.
type StageTrackerTakeover struct {
	Author       string `json:"author,omitempty"`
	AuthorOnline bool   `json:"author_online"`
	// Person is true when the PR's author is a person, not a Contributor
	// Relay (hivecommons/hive#19645): Adopt now is an explicit operator
	// action offered in the ⋯ menu only (never the row's lead), Reroute is
	// off and the engine never adopts on its own.
	Person bool `json:"person,omitempty"`
	// AdoptNow is true when "Adopt now" is offered; AdoptNowReason says why
	// not when it is not (adoption disabled, hold label).
	AdoptNow       bool   `json:"adopt_now"`
	AdoptNowReason string `json:"adopt_now_reason,omitempty"`
	// Reroute is true when at least one other clanker is online and can
	// take fix-pr work; RerouteReason is the disabled reason otherwise.
	Reroute       bool   `json:"reroute"`
	RerouteReason string `json:"reroute_reason,omitempty"`
	// Release is true when "Release to the fix queue" is offered: the
	// operator's alternative to either takeover (hivecommons/hive#25040),
	// which puts the PR in the unclaimed fix queue any relay, hive lane or
	// person may pick up. ReleaseReason is the disabled reason otherwise.
	Release       bool               `json:"release"`
	ReleaseReason string             `json:"release_reason,omitempty"`
	Clankers      []RerouteCandidate `json:"clankers,omitempty"`
	// Rerouted is the live reroute, when one is pending.
	Rerouted *StageTrackerRerouted `json:"rerouted,omitempty"`
	// ForcedBy / ForcedAt is a pending Adopt now the sweep has not run yet.
	ForcedBy string     `json:"forced_by,omitempty"`
	ForcedAt *time.Time `json:"forced_at,omitempty"`
	// FallbackAt is when a reroute's pickup window lapsed and the hive fell
	// back to Adopt now.
	FallbackAt *time.Time `json:"fallback_at,omitempty"`
	// GraceElapsed is true once the engine's own predicate
	// (automerge.AutoAdoption) says adoption is due at this head: the hive
	// adopts on its next sweep without a click, and the delegated "Let hive
	// decide" picks Adopt now. It is also true when adoption is due but
	// held (maintainer_policy ask / never, a person's admission).
	GraceElapsed bool `json:"grace_elapsed,omitempty"`
	// AutoAdoptAt is when the same predicate fires, while its clock runs.
	AutoAdoptAt *time.Time `json:"auto_adopt_at,omitempty"`
}

// StageTrackerRerouted is a pending reroute on the row.
type StageTrackerRerouted struct {
	To           string     `json:"to"`
	By           string     `json:"by,omitempty"`
	Since        *time.Time `json:"since,omitempty"`
	Reason       string     `json:"reason,omitempty"`
	TargetOnline bool       `json:"target_online"`
	// Text is the pill: "rerouted → @X".
	Text string `json:"text"`
}

// Row action ids for the takeover actions, in the context menu's
// "decide:<verb>" vocabulary.
const (
	decisionActionAdoptNow = "decide:adopt-now"
	decisionActionReroute  = "decide:reroute"
)

// decisionLabelAdoptNow is the one word every adopt offer shows — the row's
// badge, the inline lead, the ⋯ menu, the Needs-human popover and the confirm
// dialog. The static-src label constant of the same value mirrors it; the
// consequence and "hive takes the PR over" live in the option's note/hover.
const decisionLabelAdoptNow = "Adopt now"

// takeoverAdoptNowDisabledHold is the Adopt now disabled reason under a hold label.
const takeoverAdoptNowDisabledHold = "release the hold first"

// takeoverAdoptNowDisabledOff is the reason when adoption is off on this hive.
const takeoverAdoptNowDisabledOff = "adoption is disabled (governor.labels.stage.adoption.enabled)"

// takeoverAdoptNowDisabledFork is the reason on a fork head the adoption
// engine declined (fork-rehome-refused): Adopt now cannot take it over.
const takeoverAdoptNowDisabledFork = "the hive cannot push to this fork's branch, so Adopt now cannot take it over"

// takeoverAdoptNowQueued is the reason once Adopt now was pressed and the
// sweep has not landed yet: the action is spent, not offered again.
const takeoverAdoptNowQueued = "adoption already queued"

// takeoverRerouteDisabledPerson is the Reroute disabled reason on a PR a
// person wrote: there is no Contributor Relay whose work could move.
const takeoverRerouteDisabledPerson = "the author is a person, not a Contributor Relay, so there is no relay to reroute from"

// takeoverReleaseDisabledNoQueue is the Release disabled reason when the
// hive runs no contribute hub, so there is no fix queue to release to.
const takeoverReleaseDisabledNoQueue = "the fix queue is not available on this hive"

// stageTrackerRerouteCandidates returns the lookup for the online clankers a
// reroute may target, excluding the PR's author. Tests inject
// rerouteCandidates.
func (s *Server) stageTrackerRerouteCandidates() func(author string) []RerouteCandidate {
	if s == nil {
		return nil
	}
	if s.rerouteCandidates != nil {
		return s.rerouteCandidates
	}
	if s.contributeHub == nil {
		return nil
	}
	hub := s.contributeHub
	return func(author string) []RerouteCandidate { return hub.RerouteCandidates(time.Now(), author) }
}

// stageTrackerTakeover builds the `takeover` field for a PR row at 072 /
// 071, or parked at 085 because its author replied instead of pushing
// (stageTrackerAuthorRepliedPark); nil for other rows and for an adopted
// head. A person's PR gets Adopt now only (stageTrackerPersonTakeover).
func stageTrackerTakeover(it StageTrackerItem, rec stagelabels.Record, hasRec bool, presence func(string) (automerge.ContributorPresence, bool), candidates func(string) []RerouteCandidate, clock stageTrackerAdoptionClock, now time.Time) *StageTrackerTakeover {
	if it.Kind != "pr" || (it.Stage != trackerNumberReturned && it.Stage != trackerNumberNeedsAuthor && !stageTrackerAuthorRepliedPark(it)) {
		return nil
	}
	if hasRec && rec.AdoptedHead != "" && (it.Head == "" || rec.Adopted(it.Head) || rec.AdoptedInPlace()) {
		return nil
	}
	if it.AuthorKind == authorKindHuman {
		return stageTrackerPersonTakeover(it, rec, hasRec, clock, candidates != nil)
	}
	out := &StageTrackerTakeover{Author: it.Author}
	if presence != nil && it.Author != "" {
		if p, ok := presence(it.Author); ok {
			out.AuthorOnline = p.Online
		}
	}
	held := stageTrackerTakeoverAdoptNow(out, it, rec, hasRec, clock)
	offerHeld := stageTrackerAdoptOfferHeld(it)
	forkRefused := hasRec && stageTrackerForkRehomeRefused(it, rec)
	stageTrackerTakeoverRelease(out, held, offerHeld, candidates != nil)
	var cands []RerouteCandidate
	if candidates != nil {
		cands = candidates(it.Author)
	}
	out.Clankers = cands
	switch {
	case len(cands) == 0:
		out.RerouteReason = RerouteNoneOnlineReason
	case held:
		out.RerouteReason = takeoverAdoptNowDisabledHold
	case offerHeld != "":
		// While CI runs on the pushed head nothing may be taken over, by the
		// hive or by another clanker (stageTrackerAdoptOfferHeld).
		out.RerouteReason = offerHeld
	default:
		out.Reroute = true
	}
	if hasRec {
		if to := rec.Rerouted(it.Head); to != "" {
			text := "Rerouted to @" + to
			if rec.RerouteBy != "" {
				text += " by @" + rec.RerouteBy
			}
			if rec.RerouteReason != "" {
				text += " — " + rec.RerouteReason
			}
			r := &StageTrackerRerouted{To: to, By: rec.RerouteBy, Reason: rec.RerouteReason, Text: text}
			if !rec.RerouteAt.IsZero() {
				t := rec.RerouteAt
				r.Since = &t
			}
			if presence != nil {
				if p, ok := presence(to); ok {
					r.TargetOnline = p.Online
				}
			}
			// A live connection on the contribute hub is presence too.
			for _, c := range cands {
				if strings.EqualFold(c.Login, to) {
					r.TargetOnline = true
				}
			}
			out.Rerouted = r
		}
		if by, ok := rec.AdoptionForced(); ok && !forkRefused {
			// A force queued on a declined fork head is not shown as
			// pending: Adopt now cannot take that head over.
			out.ForcedBy = by
			if !rec.AdoptForcedAt.IsZero() {
				t := rec.AdoptForcedAt
				out.ForcedAt = &t
			}
		}
		if !rec.RerouteFallbackAt.IsZero() && out.Rerouted == nil {
			t := rec.RerouteFallbackAt
			out.FallbackAt = &t
		}
		if !stageTrackerAuthorRepliedPark(it) {
			// The author-replied park waits on a person: no automatic
			// adoption is coming, so no countdown and no elapsed grace;
			// Adopt now stays on offer.
			// The fallback to the nudge head mirrors stageTrackerAdoption:
			// without it a tracker payload carrying no head would miss a
			// block recorded on the nudged head and promise a countdown the
			// engine will not run.
			head := it.Head
			if head == "" {
				head = rec.TakeoverClock().Head
			}
			adoptionBlocked := rec.AdoptionBlocked(head) != ""
			v := stageTrackerAutoAdoption(it, rec, hasRec, presence, clock, now)
			if v.Running && !forkRefused && !adoptionBlocked {
				// No countdown on a declined fork head or blocked adoption:
				// the clock firing adopts nothing there.
				at := v.At
				out.AutoAdoptAt = &at
			}
			out.GraceElapsed = adoptionBlocked || (it.Adoption != nil && it.Adoption.Due) || v.Due
		}
	}
	return out
}

// stageTrackerTakeoverAdoptNow sets AdoptNow / AdoptNowReason on out from
// the hold, the offering gate, a queued Adopt now and the adoption switch;
// it reports whether the row is held.
func stageTrackerTakeoverAdoptNow(out *StageTrackerTakeover, it StageTrackerItem, rec stagelabels.Record, hasRec bool, clock stageTrackerAdoptionClock) bool {
	held := slices.Contains(it.Modifiers, modHold)
	forkRefused := hasRec && stageTrackerForkRehomeRefused(it, rec)
	_, forcedPending := rec.AdoptionForced()
	forcedPending = forcedPending && hasRec && !forkRefused
	offerHeld := stageTrackerAdoptOfferHeld(it)
	switch {
	case held:
		// The engine stops at a hold without consuming a queued Adopt now.
		out.AdoptNowReason = takeoverAdoptNowDisabledHold
	case offerHeld != "":
		// The hive's own PR, or a pushed head whose CI still runs: the row
		// shows its owner and state instead of an offering.
		out.AdoptNowReason = offerHeld
	case forkRefused:
		out.AdoptNowReason = takeoverAdoptNowDisabledFork
	case forcedPending:
		out.AdoptNowReason = takeoverAdoptNowQueued
	case !clock.Enabled:
		out.AdoptNowReason = takeoverAdoptNowDisabledOff
	default:
		out.AdoptNow = true
	}
	return held
}

// stageTrackerTakeoverRelease sets Release / ReleaseReason on out from the
// same offering gate Adopt now and Reroute share (stageTrackerAdoptOfferHeld,
// hivecommons/hive#24943): the release is the operator's alternative to
// either takeover, so it is held exactly when they are. hasQueue is false
// when the hive runs no contribute hub, so there is no fix queue to release
// to. Unlike Reroute it needs nobody online: a released item waits in the
// queue for the next free relay.
func stageTrackerTakeoverRelease(out *StageTrackerTakeover, held bool, offerHeld string, hasQueue bool) {
	switch {
	case held:
		out.ReleaseReason = takeoverAdoptNowDisabledHold
	case offerHeld != "":
		// The hive's own PR, an unsettled run, a rework its lane holds or a
		// moot PR: nothing to take over, so nothing to release either.
		out.ReleaseReason = offerHeld
	case !hasQueue:
		out.ReleaseReason = takeoverReleaseDisabledNoQueue
	default:
		out.Release = true
	}
}

// stageTrackerPersonTakeover is the takeover of a PR a person wrote that
// waits on its author (hivecommons/hive#19645): Adopt now is offered as an
// explicit, audited operator action (handleRepoItemAdoptNow; the engine's
// operator-forced path), Reroute is off since there is no relay, and no
// auto-adoption clock or grace is reported because the engine never adopts
// a person's PR on its own. The unclaimed-queue release is offered next to
// Adopt now: it is the takeover-free way to hand a person's PR to whoever
// is free (hivecommons/hive#25040).
func stageTrackerPersonTakeover(it StageTrackerItem, rec stagelabels.Record, hasRec bool, clock stageTrackerAdoptionClock, hasQueue bool) *StageTrackerTakeover {
	out := &StageTrackerTakeover{Author: it.Author, Person: true, RerouteReason: takeoverRerouteDisabledPerson}
	held := stageTrackerTakeoverAdoptNow(out, it, rec, hasRec, clock)
	stageTrackerTakeoverRelease(out, held, stageTrackerAdoptOfferHeld(it), hasQueue)
	if hasRec {
		if by, ok := rec.AdoptionForced(); ok {
			out.ForcedBy = by
			if !rec.AdoptForcedAt.IsZero() {
				t := rec.AdoptForcedAt
				out.ForcedAt = &t
			}
		}
	}
	return out
}

// stageTrackerAuthorRepliedPark reports a PR parked at 085 because its
// author answered the review in writing after the nudge instead of pushing
// (stagelabels.LaneReasonAuthorRepliedAfterNudge). The hive did not adopt
// it on its own, so the operator's takeover stays on offer there.
func stageTrackerAuthorRepliedPark(it StageTrackerItem) bool {
	base, _ := stagelabels.HumanApprovedReason(it.Reason)
	_, ok := stagelabels.ParseAuthorReplied(base)
	return it.Stage == trackerNumberNeedsDecision && ok
}

// takeoverDecisionOptions are the popover options the takeover adds to a
// waiting-on-contributor decision: Adopt now (lead), Reroute, and the
// unclaimed-queue release.
func takeoverDecisionOptions(t *StageTrackerTakeover, held bool) []StageTrackerDecisionOption {
	if t == nil {
		return nil
	}
	adoptWhy := t.AdoptNowReason
	if held && adoptWhy == "" {
		adoptWhy = "Release the hold first"
	}
	rerouteWhy := t.RerouteReason
	if held && rerouteWhy == "" {
		rerouteWhy = "Release the hold first"
	}
	releaseWhy := t.ReleaseReason
	if held && releaseWhy == "" {
		releaseWhy = "Release the hold first"
	}
	out := []StageTrackerDecisionOption{}
	if t.ForcedBy == "" {
		// Spent once pressed: the row says "Adopting… (queued)" instead.
		out = append(out, decisionOption(decisionActionAdoptNow, decisionLabelAdoptNow, t.AdoptNow && !held, adoptWhy))
	}
	// The release stays on offer with a queued Adopt now or a pending
	// reroute: taking it clears both and hands the PR to the queue instead.
	release := decisionOption(decisionActionReleaseQueue, "Release to the fix queue", t.Release && !held, releaseWhy)
	release.Consequence = "puts the PR in the unclaimed fix queue: any relay, hive lane or person may pick it up; the author keeps the PR and their commits"
	out = append(out, release)
	if t.Person {
		// No relay to reroute from on a person's PR.
		return out
	}
	return append(out, decisionOption(decisionActionReroute, "Reroute to another clanker", t.Reroute && !held, rerouteWhy))
}

// stageTrackerTakeoverCaption appends the reroute pill text to the caption.
func stageTrackerTakeoverCaption(caption string, t *StageTrackerTakeover) string {
	if t == nil || t.Rerouted == nil {
		return caption
	}
	if strings.Contains(caption, t.Rerouted.Text) {
		return caption
	}
	return caption + " — " + t.Rerouted.Text
}

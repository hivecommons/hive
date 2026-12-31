package dashboard

import (
	"slices"
	"strconv"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Who a waiting row waits for (hivecommons/hive#27304).
//
// A run of contributor drafts sat in the Simple view as "PR waiting" with no
// worker and nothing to press. A merged PR had already closed each one's
// issue, and the supersession sweep's record said "held; awaiting an operator
// decision", but the row resolved to "PR in progress, draft" and asked nobody.
// Two things are settled here: a superseded PR the hive leaves to a person
// always asks that person, with the close as its lead action; and a waiting
// PR chevron names what it waits for.

// conflictRuleOperatorWaitNoControl counts a row whose own signals say an
// operator is awaited (the sweep's hold record, a caption that says so) and
// which resolved without the decision or a hold marker. It must be zero.
const conflictRuleOperatorWaitNoControl = "awaits-operator-without-decision"

// simpleSupersededCloseLabel is the lead action of a superseded row, before
// the number of the pull request that replaced it.
const simpleSupersededCloseLabel = "Close as superseded by #"

// decisionAskedBySupersession names the supersession sweep as the asker.
const decisionAskedBySupersession = "the hive (a merged pull request already closed its issue)"

// stageTrackerSupersededGracePending reports a superseded PR the hive closes
// itself when its grace window ends: nobody is asked meanwhile.
func stageTrackerSupersededGracePending(it StageTrackerItem) bool {
	return it.Superseded != nil && !it.Superseded.GraceEndsAt.IsZero()
}

// stageTrackerSupersededAsks reports a pull request that a merged one
// replaced and that the hive leaves to a person: no grace window is counting
// down to an automatic close, it is not a bot's to replace on its next run,
// and no answer is already on its way. Draft, red or conflicting makes no
// difference: no worker is coming for a PR whose issue is closed.
func stageTrackerSupersededAsks(it StageTrackerItem) bool {
	if it.Kind != "pr" || it.Superseded == nil || it.Superseded.CloserPR <= 0 || stageTrackerSupersededGracePending(it) {
		return false
	}
	if it.Actor == StageActorBot || it.Advisory != nil {
		return false
	}
	if d := it.Decided; d != nil && (d.Effect == decidedEffectPending || d.Effect == decidedEffectDeferred) {
		return false
	}
	return true
}

// stageTrackerSupersededExtraFiles reports a superseded PR that also changes
// files the merged one did not: closing it is not the obvious answer.
func stageTrackerSupersededExtraFiles(it StageTrackerItem) bool {
	return it.Superseded != nil && it.Superseded.Reason == ghpkg.ReviewQueueSupersededExtraFilesReason
}

// stageTrackerSupersededQuestion is what the person is asked, in plain words.
func stageTrackerSupersededQuestion(it StageTrackerItem) string {
	closer := "#" + strconv.Itoa(it.Superseded.CloserPR)
	if stageTrackerSupersededExtraFiles(it) {
		q := closer + " merged and closed the issue this pull request was for, but this one also changes files " + closer + " did not"
		if files := it.Superseded.ExtraFiles; len(files) > 0 {
			q += " (" + stageTrackerFewWords(files) + ")"
		}
		return q + ". Close it, or keep it for those changes?"
	}
	return closer + " merged and closed the issue this pull request was for. Close this one as replaced by " + closer + "?"
}

// stageTrackerFewWords lists at most three names and counts the rest.
func stageTrackerFewWords(names []string) string {
	const shown = 3
	if len(names) <= shown {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:shown], ", ") + " and " + strconv.Itoa(len(names)-shown) + " more"
}

// stageTrackerSupersededActions are the Simple row's buttons for the ask.
func stageTrackerSupersededActions(it StageTrackerItem) []StageTrackerSimpleAction {
	return []StageTrackerSimpleAction{{decisionActionCloseSuperseded, simpleSupersededCloseLabel + strconv.Itoa(it.Superseded.CloserPR)}}
}

// stageTrackerApplySupersededAsk words a resolved row that asks about a
// superseded PR: the question, and the close in place of Approve.
func stageTrackerApplySupersededAsk(it StageTrackerItem, out *StageTrackerSimple) {
	if !out.NeedsDecision || !stageTrackerSupersededAsks(it) {
		return
	}
	out.Why, out.Approve = stageTrackerSupersededQuestion(it), ""
	out.Answer, out.Actions = out.Why, stageTrackerSupersededActions(it)
}

// decisionForSuperseded is the ask on a superseded PR no other case asks
// about (hivecommons/hive#27304).
func decisionForSuperseded(it StageTrackerItem, held bool) *StageTrackerDecision {
	d := &StageTrackerDecision{Question: stageTrackerSupersededQuestion(it), Since: it.StageSince, AskedBy: decisionAskedBySupersession, BlockerReason: "superseded"}
	d.Blocker = "The hive does not close this pull request on its own, so it stays open until a person decides."
	if reason := strings.TrimSpace(it.Superseded.KeepReason); reason == ghpkg.SupersessionHeldReason {
		d.Blocker = "A hold or exempt label on this pull request stops the hive from closing it, so it stays open until a person decides."
	}
	if held {
		d.Blocker += " " + decisionHeldBlocker(it.Hold)
	}
	d.Options = []StageTrackerDecisionOption{
		decisionOption(decisionActionCloseSuperseded, simpleSupersededCloseLabel+strconv.Itoa(it.Superseded.CloserPR), true, ""),
		decisionHoldOption(held),
	}
	return decisionLeadSupersededClose(it, d)
}

// decisionLeadSupersededClose makes the close the lead of a superseded PR's
// ask, whichever case built it, adding the option where the case had none.
// A PR that also carries files of its own keeps the close without the lead.
func decisionLeadSupersededClose(it StageTrackerItem, d *StageTrackerDecision) *StageTrackerDecision {
	if d == nil || !stageTrackerSupersededAsks(it) {
		return d
	}
	at := slices.IndexFunc(d.Options, func(o StageTrackerDecisionOption) bool { return o.Action == decisionActionCloseSuperseded })
	if at < 0 {
		d.Options = append(slices.Clone(d.Options), decisionOption(decisionActionCloseSuperseded, simpleSupersededCloseLabel+strconv.Itoa(it.Superseded.CloserPR), true, ""))
		at = len(d.Options) - 1
	}
	closer := "#" + strconv.Itoa(it.Superseded.CloserPR)
	d.Options[at].Enabled, d.Options[at].ReasonIfDisabled = true, ""
	d.Options[at].Consequence = "Closes this pull request with a comment that names " + closer + " and the hive/superseded label, attributed to you"
	d.Options[at].Lead = !stageTrackerSupersededExtraFiles(it)
	return d
}

// stageTrackerAwaitsOperator reports a row whose own signals say the hive
// waits for an operator on it: a superseded PR nobody else will close, or a
// caption that says an operator decision is awaited.
func stageTrackerAwaitsOperator(it StageTrackerItem) bool {
	if stageTrackerSupersededAsks(it) {
		return true
	}
	return it.Kind == "pr" && it.Advisory == nil && !stageTrackerSupersededGracePending(it) && strings.Contains(it.Caption, ghpkg.SupersessionHeldReason)
}

// stageTrackerOperatorWaitUncontrolled reports a resolved row that awaits an
// operator and shows neither the decision nor a hold marker. An issue riding
// such a pull request is not counted: the pull request's own row is.
func stageTrackerOperatorWaitUncontrolled(it StageTrackerItem, simple StageTrackerSimple) bool {
	if !stageTrackerAwaitsOperator(it) || it.Stage >= stageTrackerHumanGateTerminal || slices.Contains(it.Modifiers, "merged") {
		return false
	}
	if adjudicatorWaiting(it.Ownership) {
		// The adjudicator answers first; the row asks once its time is up.
		return false
	}
	if !simple.NeedsDecision {
		return simple.Marker == ""
	}
	return !stageTrackerOffersDecision(it.DecisionNeeded) && len(simple.Actions) == 0
}

// stageTrackerSetWaitingFor says, on every pull request row that is in
// progress with nobody on it, who or what it waits for. It runs on the
// resolved rows, before an issue takes its pull request's state and work.
func stageTrackerSetWaitingFor(items []StageTrackerItem, now time.Time) {
	// How many waiting pull requests each relay owes a push on.
	owed := map[string]int{}
	waits := func(it StageTrackerItem) bool {
		return it.Kind == "pr" && it.Simple != nil && it.Simple.Stage == simpleStagePR && !it.Simple.NeedsDecision && !it.Simple.parked() && it.Work != nil && !it.Work.Active
	}
	relay := func(it StageTrackerItem) string {
		if p := it.Presence; p != nil && p.Kind == presenceKindClanker && strings.TrimSpace(p.Login) != "" {
			return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(p.Login), "@"))
		}
		return ""
	}
	for i := range items {
		if waits(items[i]) {
			if login := relay(items[i]); login != "" {
				owed[login]++
			}
		}
	}
	for i := range items {
		it := &items[i]
		if !waits(*it) {
			continue
		}
		// Each row gets its own copy: a nested mirror may share the pointer.
		work := *it.Work
		work.WaitingFor = stageTrackerWaitingFor(*it, owed[relay(*it)]-1, now)
		it.Work = &work
	}
}

// stageTrackerWaitingFor is what a pull request with nobody on it waits for,
// to follow "Waiting for": "the author (sam) to mark this draft ready for
// review". others is how many other waiting pull requests the same relay
// owes a push on. "" when nothing recorded names it, and the row then keeps
// the general sentence.
func stageTrackerWaitingFor(it StageTrackerItem, others int, now time.Time) string {
	author := strings.TrimPrefix(strings.TrimSpace(it.Author), "@")
	draft := slices.Contains(it.Modifiers, modDraft)
	switch {
	case stageTrackerTakeoverStep(it) != "":
		return "a maintainer to " + stageTrackerTakeoverStep(it)
	case it.PRWait != nil && it.PRWait.State == prWaitStuck:
		if it.PRWait.For == prWaitForNoTaker {
			// An offer past its limit that no relay can be handed: the take
			// waits for a relay to connect, not for a push or a close
			// (hivecommons/hive#27710).
			return "a relay that can be handed lane rework to connect: none is connected now, and a lane worker that polls the lane can still take the row"
		}
		if it.PRWait.retry {
			// Between two rounds nobody owes anything (simple_takeover.go).
			return "its next round: " + it.PRWait.For + "; " + it.PRWait.Then
		}
		if reason := strings.TrimSpace(it.PRWait.For); reason != "" {
			// The lane's or the adoption hold's reason, so the hover says
			// why no worker is coming (hivecommons/hive#27710).
			return "someone to push to it or close it: " + reason
		}
		return "someone to push to it or close it: no worker is offered it again"
	case stageTrackerSupersededGracePending(it):
		ends := it.Superseded.GraceEndsAt
		when := "at its next pass"
		if ends.After(now) {
			when = "in " + stageTrackerShortDuration(ends.Sub(now))
		}
		return "the hive to close it " + when + ", unless someone replies on it: #" + strconv.Itoa(it.Superseded.CloserPR) + " merged and closed its issue"
	case it.PRWait != nil && it.PRWait.State == prWaitOffered && it.PRWait.For != prWaitWordsOwnDraftFor &&
		(it.Actor == StageActorBot || stageTrackerBotAuthor(it.Author, it.AuthorKind)):
		// The lane offers this bot's pull request to workers, so the hover
		// must not say the hive does not push to it (hivecommons/hive#27632).
		return "a hive worker to take it: it is on offer, and the bot's next run also replaces it"
	case it.Actor == StageActorBot || stageTrackerBotAuthor(it.Author, it.AuthorKind):
		who := "the bot that opened it"
		if author != "" {
			who = strings.TrimSuffix(author, botLoginSuffix)
		}
		return who + "'s next run: the hive does not push to a bot's pull request"
	case it.Presence != nil && it.Presence.Kind == presenceKindClanker && strings.TrimSpace(it.Presence.Login) != "":
		return stageTrackerWaitingForRelay(it, others, now)
	case draft && it.AuthorKind == authorKindHive:
		return "a hive worker to finish this draft and mark it ready for review"
	case draft && author != "":
		return "the author (" + author + ") to mark this draft ready for review"
	case draft:
		return "its author to mark this draft ready for review"
	}
	return ""
}

// stageTrackerWaitingForRelay names a contributor's relay, whether it is
// connected, and what else it has to do first.
func stageTrackerWaitingForRelay(it StageTrackerItem, others int, now time.Time) string {
	p := it.Presence
	login := strings.TrimPrefix(strings.TrimSpace(p.Login), "@")
	var facts []string
	switch p.State {
	case presenceStateOnline:
		facts = append(facts, "online")
	case presenceStateOffline:
		gone := "offline"
		if p.LastSeen != nil && !p.LastSeen.IsZero() && now.After(*p.LastSeen) {
			gone += ", last seen " + stageTrackerShortDuration(now.Sub(*p.LastSeen)) + " ago"
		}
		facts = append(facts, gone)
	default:
		facts = append(facts, "not seen yet")
	}
	switch {
	case others == 1:
		facts = append(facts, "1 other pull request also waits for it")
	case others > 1:
		facts = append(facts, strconv.Itoa(others)+" other pull requests also wait for it")
	}
	out := login + "'s relay (" + strings.Join(facts, ", ") + ")"
	if slices.Contains(it.Modifiers, modDraft) {
		out += " to finish this draft and mark it ready for review"
	}
	if p.Next == presenceNextAdopt && p.AdoptAt != nil && p.AdoptAt.After(now) {
		out += "; the hive takes it over in " + stageTrackerShortDuration(p.AdoptAt.Sub(now)) + " if nothing is pushed"
	}
	return out
}

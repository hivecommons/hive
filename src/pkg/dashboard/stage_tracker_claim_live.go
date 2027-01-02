package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
)

// "Claimed" says somebody is working on the issue (hivecommons/hive#27807).
//
// A claim alone does not show that: hivecommons/hive#26111 read "Claimed" with
// a relay's avatar seconds after the relay was handed the issue, before any
// worker had looked at it. Nor does a connected session: hivecommons/hive#27827
// read the same for half an hour in which its worker showed nothing. The
// chevron reads plain "Claimed" for a claim with something to show; the others
// say which state they are in, and the hover gives the facts behind it.

// The states of a claim with nothing to show (StageTrackerSimple.Claim).
const (
	// simpleClaimWaiting: handed out, and no worker has shown up on it yet.
	simpleClaimWaiting = "waiting"
	// simpleClaimStarting: its worker's session is alive and has shown no
	// comment, commit or pull request yet.
	simpleClaimStarting = "starting"
	// simpleClaimQuiet: the same, for longer than quiet_after_fraction of the
	// no-evidence window.
	simpleClaimQuiet = "quiet"
	// simpleClaimStalled: its holder's relay renewed the claim and then lost
	// its heartbeat — no live connection works the item any more, so it is
	// neither waiting (no worker ever showed up) nor quiet (a quiet relay
	// still heartbeats). The claim's own expiry and the liveness reaper take
	// it back (hivecommons/hive#29473).
	simpleClaimStalled = "stalled"
	// simpleClaimReleasing: its no-evidence window is over with nothing to
	// show, so the hive is taking it back.
	simpleClaimReleasing = "releasing"
)

// stageTrackerClaimShown is "" when the row may read plain "Claimed", else
// which of the states above it is in.
func stageTrackerClaimShown(it StageTrackerItem) string {
	w := it.Work
	if w == nil {
		return simpleClaimWaiting
	}
	if p := w.Claim; p != nil {
		switch {
		case p.State == claimProgressQuiet:
			return simpleClaimReleasing
		case p.State == claimProgressStalled:
			// The holder's relay is gone, so neither the reporting nor the
			// heartbeat the states below read is there to place it.
			return simpleClaimStalled
		case p.State == claimProgressWorking, p.person:
			// A person has no session: claiming it was their own act, and
			// they have the window to show more.
			return ""
		// A paused or parked hold (p.parked) has a holder behind it — its
		// connection holds the item on purpose, and the pause sweep renews
		// the claim while the relay is frozen — so it places like a
		// reporting one and never as waiting, whose words say no worker ever
		// took it (hivecommons/hive#29473).
		case (p.reporting || w.heartbeat || p.parked) && p.silent:
			return simpleClaimQuiet
		case p.reporting || w.heartbeat || p.parked:
			return simpleClaimStarting
		}
		return simpleClaimWaiting
	}
	switch {
	case w.heartbeat || w.listed:
		return ""
	case w.Active && w.Kind == workKindPerson:
		return ""
	case w.Active && w.LastProgressAt != nil && (w.Since == nil || w.LastProgressAt.After(*w.Since)):
		return ""
	}
	return simpleClaimWaiting
}

// stageTrackerSettleClaimed keeps plain "Claimed" for a claim with something
// to show. It runs last, over the resolved row, in every mode of the one
// rule. A row on hold, blocked or
// being checked says that instead.
func stageTrackerSettleClaimed(it *StageTrackerItem, now time.Time) {
	row := it.Simple
	if row == nil || it.Kind != "issue" || row.Stage != simpleStageClaimed {
		return
	}
	if row.Outcome != nil && row.Outcome.State == string(askpolicy.StateStuck) {
		// Stuck means no step is left: nobody is on it.
		row.Stage = simpleStageActionable
		return
	}
	if row.parked() || row.Checking {
		// A row the hive is still checking says only that: how live the
		// claim is, is one of the facts being read (hivecommons/hive#27710).
		return
	}
	row.Claim = stageTrackerClaimShown(*it)
	facts := stageTrackerClaimFactsLine(*it, now)
	switch row.Claim {
	case simpleClaimWaiting:
		row.sayClaim("Handed to " + stageTrackerClaimHolder(*it) + "; no worker has started on it yet." + facts)
	case simpleClaimStalled:
		row.sayClaim("Held by " + stageTrackerClaimHolder(*it) + "; its relay renewed the claim and then lost its heartbeat, so no live connection works the item." + facts)
	case simpleClaimReleasing:
		row.Stage = simpleStageActionable
		row.sayClaim("The claim of " + stageTrackerClaimHolder(*it) + " showed no work in time; the hive is taking it back." + facts)
	default:
		if facts != "" {
			row.sayClaim("Held by " + stageTrackerClaimHolder(*it) + "." + facts)
		}
	}
}

// claimReleaseClock is how the hover writes the time a claim ends.
const claimReleaseClock = "15:04 UTC"

// stageTrackerClaimFactsLine says when the holder last showed anything and when
// the hive takes the claim back, "" for a claim the hive keeps no such record
// of.
func stageTrackerClaimFactsLine(it StageTrackerItem, now time.Time) string {
	if it.Work == nil || it.Work.Claim == nil {
		return ""
	}
	p := it.Work.Claim
	seen := "none yet"
	switch {
	case p.LastSignAt != nil:
		seen = stageTrackerShortDuration(now.Sub(*p.LastSignAt)) + " ago"
	case p.hasPR:
		seen = "a branch or pull request"
	}
	line := " Last visible output: " + seen + "."
	switch {
	case p.State == claimProgressQuiet:
		// Its time is up: the sentence before this one says so.
	case p.State == claimProgressStalled:
		// No live connection works the item, and the clock the row otherwise
		// names may already have passed: the claim's own expiry and the
		// liveness reaper end it, not the no-evidence rule's next pass.
		line += " The claim's own expiry and the liveness reaper take it back."
	case p.ReleaseAt != nil:
		line += " The hive takes it back at " + p.ReleaseAt.UTC().Format(claimReleaseClock) + " unless more appears."
	case p.hasPR:
		line += " The hive does not take it back while that stands."
	default:
		line += " The hive sets no time to take it back."
	}
	return line
}

// sayClaim is the hover's line. A row that asks keeps the words of its ask.
func (s *StageTrackerSimple) sayClaim(line string) {
	if s.NeedsDecision {
		return
	}
	s.Why, s.WhyFull = line, ""
	if s.Outcome != nil {
		outcome := *s.Outcome
		outcome.Line = line
		s.Outcome = &outcome
	}
}

// stageTrackerClaimHolder names the holder without an at-mention.
func stageTrackerClaimHolder(it StageTrackerItem) string {
	if c := it.Claimant; c != nil {
		if who := nonEmpty(c.Login, c.Agent); who != "" {
			return strings.TrimPrefix(who, "@")
		}
	}
	if w := it.Work; w != nil && w.Login != "" {
		return strings.TrimPrefix(w.Login, "@")
	}
	return "a worker"
}

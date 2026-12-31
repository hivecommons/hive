package dashboard

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github/automerge"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The 072 adoption state on a tracker row (hivecommons/hive#14524: PR
// #14524 sat at stage/072 for 26h, nudged twice, its author's clanker gone,
// while every cycle logged "author maintains the repository; not
// adopting" and nothing in the UI said so). A nudged contributor PR
// carries `adoption`: whether the engine found adoption due, what holds it
// (`blocked_by`), since when the author has been nudged, how many nudges
// went out, and the author's live hub presence — read through the same
// presence source the contributor-offline adoption itself consults
// (automerge.ContributorPresenceSource, the contribute hub). When the hold
// is the owner's to lift, `action` names the row action that lifts it
// under the context menu's own id vocabulary ("decide:adopt").

// StageTrackerAdoption is the `adoption` field of a 072 row.
type StageTrackerAdoption struct {
	// Author is the PR author the row waits on (the nested PR's, not the
	// issue's, when the row is an issue carrying its covering PR).
	Author string `json:"author,omitempty"`
	// Due is true once the adoption engine judged adoption due at the
	// current head and held it (BlockedBy says why).
	Due bool `json:"due"`
	// BlockedBy is the hold reason ("author-is-maintainer"), "" when the
	// engine holds nothing.
	BlockedBy string `json:"blocked_by,omitempty"`
	// Since is when the author was first nudged at this head, or when a draft,
	// whose author is not nudged, last moved.
	Since *time.Time `json:"since,omitempty"`
	// Nudges counts the nudges sent for the head.
	Nudges int `json:"nudges"`
	// AuthorOnline / AuthorRegistered are the author's live hub presence;
	// AuthorLastSeen the freshest heartbeat (zero when never seen).
	AuthorOnline     bool       `json:"author_online"`
	AuthorRegistered bool       `json:"author_registered"`
	AuthorLastSeen   *time.Time `json:"author_last_seen,omitempty"`
	// AuthorMaintainer is true when the hold reason is the author's
	// repository role.
	AuthorMaintainer bool `json:"author_maintainer,omitempty"`
	// Policy is the live governor.labels.stage.adoption.maintainer_policy.
	Policy string `json:"policy,omitempty"`
	// Action is the row action that lifts the hold ("decide:adopt"), ""
	// when nothing is the owner's to decide.
	Action string `json:"action,omitempty"`
	// ReleaseAction is the row action that releases the item to the
	// unclaimed fix queue instead ("decide:release-queue",
	// hivecommons/hive#25040): the operator's alternative to a takeover.
	// Set wherever Action is, under the same offering gate, so the two are
	// never both hidden or both shown on a row where neither applies.
	ReleaseAction string `json:"release_action,omitempty"`
	// QueuedBy is the operator whose Adopt now is waiting for the sweep:
	// the row is in its acted state ("Adopting… (queued by @x)") and no
	// blocker or adopt action is shown.
	QueuedBy string `json:"queued_by,omitempty"`
	// AutoAdoptAt is when the engine's predicate (automerge.AutoAdoption)
	// adopts this head on its own, while its clock runs and nothing holds
	// it, or when an unanswered maintainer_policy: ask question ends in the
	// adoption; AutoDue is true once it has fired (the next sweep adopts).
	AutoAdoptAt *time.Time `json:"auto_adopt_at,omitempty"`
	AutoDue     bool       `json:"auto_due,omitempty"`
	// AuthorClanker is true when the row's author is a clanker identity.
	// PoolOffered is true when the author-owned row is actually offered to the
	// shared clanker lane: stage 072, the owner has no live relay here or is a
	// clanker identity, the head is pushable, and it is outside the lane's
	// hold and settlement gates. It is computed by the server
	// (stageTrackerPoolOffered), the same verdict the lane applies, and read by
	// Text, so the caption cannot promise a pickup a claim would refuse.
	AuthorClanker bool `json:"author_clanker,omitempty"`
	PoolOffered   bool `json:"pool_offered,omitempty"`
	// LaneNoProgress says why the shared lane stopped offering the row's
	// current head: its clanker turns on that head ended without a push, or a
	// worker reported it cannot push to the branch (hivecommons/hive#25999).
	// Empty while the lane still offers the head. Text carries it too.
	LaneNoProgress string `json:"lane_no_progress,omitempty"`
	// Pill is the short wording of a released row, which says who holds the
	// pull request and until when; ReleaseAt is that time when it is known
	// (stage_tracker_release.go).
	Pill      string     `json:"pill,omitempty"`
	ReleaseAt *time.Time `json:"release_at,omitempty"`
	// Text is the plain-words pill/tooltip: "waiting on @hanthor
	// (maintainer, offline 26h) — adopt?".
	Text string `json:"text"`
}

// BlockerReason is the hold reason, or "policy" when the engine recorded none.
func (a StageTrackerAdoption) BlockerReason() string {
	if a.BlockedBy != "" {
		return a.BlockedBy
	}
	return "policy"
}

// decisionActionAdopt is the row action id for the owner's Adopt, in the
// context menu's "decide:<verb>" vocabulary (POST …/decision adopt).
const decisionActionAdopt = "decide:adopt"

// stageTrackerPresence returns the live presence lookup the tracker uses
// for 072 rows: the contribute hub when the server has one. Tests inject
// presenceLookup.
func (s *Server) stageTrackerPresence() func(login string) (automerge.ContributorPresence, bool) {
	if s == nil {
		return nil
	}
	if s.presenceLookup != nil {
		return s.presenceLookup
	}
	if s.contributeHub == nil {
		return nil
	}
	hub := s.contributeHub
	return func(login string) (automerge.ContributorPresence, bool) {
		return hub.Presence(context.Background(), login), true
	}
}

// stageTrackerMaintainerPolicy is the live maintainer policy ("adopt" when
// the config is unreadable).
func (s *Server) stageTrackerMaintainerPolicy() string {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return config.DefaultAdoptionMaintainerPolicy
	}
	return s.deps.Config.Governor.Labels.Stage.Adoption.EffectiveMaintainerPolicy()
}

// stageTrackerAdoption builds the `adoption` field for a PR row at
// stage/072 from its stage record and the author's live presence; nil
// when the row was never nudged at its current head (nothing to adopt
// yet) or is already adopted.
func stageTrackerAdoption(it StageTrackerItem, rec stagelabels.Record, hasRec bool, presence func(login string) (automerge.ContributorPresence, bool), policy string, clock stageTrackerAdoptionClock, now time.Time, poolOffered bool) *StageTrackerAdoption {
	if it.Kind != "pr" || !hasRec {
		return nil
	}
	if by := rec.AdoptionBlocked(it.Head); stagelabels.AdoptBlockedOwnersPR(by) {
		if by == stagelabels.AdoptBlockedReleasedToWorkers && !stageTrackerAuthorOwnedLaneStage(it.Stage) {
			// Released means the rework lane carries it, and only a returned
			// pull request has rework: nothing to say on a head in review.
			return nil
		}
		// A person's PR was asked to be adopted and refused: say so on the
		// row even though no nudge clock ever ran (hivecommons/hive#15202).
		out := &StageTrackerAdoption{Author: it.Author, Policy: policy, Due: true, BlockedBy: by, Nudges: rec.NudgeCount}
		if !rec.AdoptBlockedAt.IsZero() {
			since := rec.AdoptBlockedAt
			out.Since = &since
		}
		// The decision question built from this payload says whether the
		// author is online (hivecommons/hive#25445): read it, never leave it
		// false by default.
		stageTrackerAdoptionFillPresence(out, it.Author, presence)
		out.AuthorClanker = it.AuthorKind == authorKindClanker
		out.PoolOffered = poolOffered
		out.Text = stageTrackerAdoptionText(it.Author, *out, now)
		return out
	}
	if rec.AdoptedHead != "" && (it.Head == "" || rec.Adopted(it.Head) || rec.AdoptedInPlace()) {
		return nil
	}
	_, forced := rec.AdoptionForced()
	forkRefused := stageTrackerForkRehomeRefused(it, rec)
	if by, ok := rec.AdoptionForced(); ok && !forkRefused && !slices.Contains(it.Modifiers, modHold) {
		// An operator pressed Adopt now and the sweep has not landed yet:
		// the row reads as acted on, whatever held adoption before. Not on
		// a fork head the engine declined: Adopt now cannot take that one
		// over either, so the row keeps saying why instead of "Adopting…".
		out := &StageTrackerAdoption{Author: it.Author, Policy: policy, Due: true, QueuedBy: by, Nudges: rec.NudgeCount}
		if !rec.AdoptForcedAt.IsZero() {
			since := rec.AdoptForcedAt
			out.Since = &since
		}
		// An adoption the shared lane can carry is not "waiting for the hive
		// to pick it up": the lane names the pickup.
		out.AuthorClanker = it.AuthorKind == authorKindClanker
		out.PoolOffered = poolOffered
		out.Text = stageTrackerAdoptionText(it.Author, *out, now)
		return out
	}
	started := rec.TakeoverClock()
	if !started.Started || started.Since.IsZero() {
		return nil
	}
	if it.Head != "" && started.Head != "" && started.Head != it.Head {
		// The head moved since the clock started: the 072 clock restarts on the
		// next sweep; nothing to say about adoption yet.
		return nil
	}
	since := started.Since
	out := &StageTrackerAdoption{Author: it.Author, Since: &since, Nudges: rec.NudgeCount, Policy: policy}
	if presence != nil && it.Author != "" {
		if p, ok := presence(it.Author); ok {
			out.AuthorOnline, out.AuthorRegistered = p.Online, p.Registered
			if !p.LastSeen.IsZero() {
				t := p.LastSeen
				out.AuthorLastSeen = &t
			}
		}
	}
	// The nudge-clock branch is the common one for an author-owned 072 row,
	// and the lane offers it just the same: the two fields are set on every
	// branch a 072 row can reach, so the board and the lane cannot disagree
	// (hivecommons/hive#25844 review).
	out.AuthorClanker = it.AuthorKind == authorKindClanker
	out.PoolOffered = poolOffered
	head := it.Head
	if head == "" {
		head = rec.TakeoverClock().Head
	}
	if by := rec.AdoptionBlocked(head); by != "" {
		out.Due, out.BlockedBy = true, by
		out.AuthorMaintainer = by == stagelabels.AdoptBlockedAuthorMaintainer
		if by == stagelabels.AdoptBlockedAuthorMaintainer && policy == config.AdoptionMaintainerPolicyAsk {
			out.Action = decisionActionAdopt
			out.ReleaseAction = decisionActionReleaseQueue
			// Unanswered, the question ends in the takeover it asked about.
			var p automerge.ContributorPresence
			hasPresence := false
			if presence != nil && it.Author != "" {
				p, hasPresence = presence(it.Author)
			}
			if at, ok := automerge.AskTakeoverAt(rec, head, clock.AdoptionClock, p, hasPresence); ok && clock.Enabled {
				out.AutoAdoptAt, out.AutoDue = &at, !now.Before(at)
			}
		}
	} else if forkRefused {
		// The engine declined this fork head: it cannot push to the fork's
		// branch, so neither the adoption clock nor Adopt now adopts it in
		// place. It stays with its author until escalateUnadoptableFork
		// supersedes it onto hive/adopt-<n> (every guard holding) or hands
		// it to a person after the 072 dwell.
		out.Due, out.BlockedBy = true, stagelabels.AdoptBlockedForkRehomeRefused
	} else if v := stageTrackerAutoAdoption(it, rec, hasRec, presence, clock, now); v.Running {
		at := v.At
		out.AutoAdoptAt, out.AutoDue = &at, v.Due
	}
	out.Text = stageTrackerAdoptionText(it.Author, *out, now)
	if forkRefused && forced {
		out.Text += "; the queued Adopt now cannot take it over"
	}
	return out
}

// stageTrackerAdoptionFillPresence copies the author's live presence onto a:
// online, registered and the freshest heartbeat. A nil lookup, an empty
// author or an unknown login leaves a unchanged (hivecommons/hive#25445).
func stageTrackerAdoptionFillPresence(a *StageTrackerAdoption, author string, presence func(login string) (automerge.ContributorPresence, bool)) {
	if a == nil || presence == nil || author == "" {
		return
	}
	p, ok := presence(author)
	if !ok {
		return
	}
	a.AuthorOnline, a.AuthorRegistered = p.Online, p.Registered
	if !p.LastSeen.IsZero() {
		t := p.LastSeen
		a.AuthorLastSeen = &t
	}
}

// stageTrackerForkRehomeRefused reports whether the adoption engine declined
// the row's current head as a fork PR it cannot push to
// (stagelabels.Record.ForkRehomeRefused). The head is the row's, else the
// nudged one, as stageTrackerAdoption reads it.
func stageTrackerForkRehomeRefused(it StageTrackerItem, rec stagelabels.Record) bool {
	head := it.Head
	if head == "" {
		head = rec.TakeoverClock().Head
	}
	return rec.ForkRehomeRefused(head)
}

// stageTrackerWorkflowPathHeld reports whether the hive's recorded evidence
// refuses a supersede of this head because it edits a fenced file: the hive
// never publishes that upstream. Read from the record's carried diff
// fence, else a reason lineage that named the path.
func stageTrackerWorkflowPathHeld(reason string, rec stagelabels.Record, hasRec bool) bool {
	if hasRec && rec.AdoptDiffFence == stageengineprstage.ContributorLaneReasonWorkflowPath {
		return true
	}
	return strings.Contains(strings.ToLower(reason), stageengineprstage.ContributorLaneReasonWorkflowPath)
}

// stageTrackerAdoptParkStages are the PR stages where an adoptable item must
// offer Adopt, not only stage 074. They are the parks a dead author lane can
// strand: the repair parks (070 fixing, 071 needs-author, 072
// returned-to-contributor), the adopted park (074) and the decision park
// (085). Stage 070 belongs here because a hive-authored or misattributed PR
// whose fixing lane never comes back is as stuck as a nudged contributor PR
// (hivecommons/hive#24247, #24311). The predicate is computed once
// (stageTrackerAdoptable) and every park offers the same adopt action.
var stageTrackerAdoptParkStages = []int{
	stagelabels.Fixing.Number(),
	stagelabels.NeedsAuthor.Number(),
	stagelabels.ReturnedToContributor.Number(),
	stagelabels.AdoptedByHive.Number(),
	stagelabels.NeedsDecision.Number(),
}

func stageTrackerAdoptParkStage(stage int) bool {
	return slices.Contains(stageTrackerAdoptParkStages, stage)
}

// stageTrackerAdoptable reports whether a parked PR can be adopted by the
// stage-074 machinery: adoption is on, the maintainer policy is adopt, the
// head is one the hive can push (same-repo, or a fork whose author allowed
// maintainer edits) and the head is not already adopted. The option is the
// operator's forced Adopt, which the engine honours even for a person's PR,
// and an operator-forced adoption of an editable fork supersedes it into a
// hive copy, so a recorded fork-rehome-refused (the engine declining the
// in-place push on an earlier pass) does not hide the operator's choice. A
// fork without maintainer edits stays excluded: the engine cannot take that
// head over. Held rows are excluded by the caller's option gate.
func stageTrackerAdoptable(it StageTrackerItem, rec stagelabels.Record, hasRec bool, clock stageTrackerAdoptionClock, policy string) bool {
	if it.Kind != "pr" || !clock.Enabled || policy != config.AdoptionMaintainerPolicyAdopt {
		return false
	}
	if stageTrackerAdoptOfferHeld(it) != "" {
		// The hive's own PR, or a pushed head whose CI still runs: there is
		// nothing for the adopt machinery to take over.
		return false
	}
	if it.FromFork && !it.MaintainerCanModify {
		return false
	}
	if hasRec && rec.AdoptedHead != "" && (it.Head == "" || rec.Adopted(it.Head) || rec.AdoptedInPlace()) {
		return false
	}
	return true
}

// stageTrackerAdoptLane is the row author's live clanker presence: live (a
// registered clanker seen online) and known. known is false when the hive has
// no presence source (a dashboard that cannot see the hub), so the caller
// offers nothing rather than guessing.
func stageTrackerAdoptLane(it StageTrackerItem, presence func(string) (automerge.ContributorPresence, bool)) (live, known bool) {
	if presence == nil || strings.TrimSpace(it.Author) == "" {
		return false, false
	}
	p, ok := presence(it.Author)
	if !ok {
		// No relay profile in this hive: another hive (or a departed relay)
		// posted the PR, so nothing is live on the lane.
		return false, true
	}
	return p.Registered && p.Online, true
}

// stageTrackerAuthorOwnedLaneStages are the rework stages whose author-owned
// rows the shared clanker lane carries. Only 072
// returned-to-contributor: the stage ladder gives 071 needs-author to the
// human author with a single exit (the author pushes) and no adoption or
// takeover exit, while 072's owner is the clanker with a sanctioned "hive
// adopts" backstop. Pooling 071 would rewrite that lane, which is a maintainer
// decision this fix does not need to make (hivecommons/hive#25844 review).
var stageTrackerAuthorOwnedLaneStages = []int{
	stagelabels.ReturnedToContributor.Number(),
}

// stageTrackerAuthorOwnedLaneStage reports whether stage is one the shared
// lane carries an author-owned row for.
func stageTrackerAuthorOwnedLaneStage(stage int) bool {
	return slices.Contains(stageTrackerAuthorOwnedLaneStages, stage)
}

// stageTrackerAuthorOwnedLaneOfferable reports whether an author-owned rework
// row is offered to the shared clanker lane. The owner's own clanker keeps the
// item while it is live; with no live lane here (no registered relay online),
// or when the owner IS a clanker identity, the item is offered to any free
// clanker. Liveness is stageTrackerAdoptLane's reading - the one presence
// definition the board already uses - never a new notion.
func stageTrackerAuthorOwnedLaneOfferable(it StageTrackerItem, presence func(string) (automerge.ContributorPresence, bool)) bool {
	live, known := stageTrackerAdoptLane(it, presence)
	if !known {
		// No presence source at all (a hub-less server), or no author to
		// look up: nothing is offered on a guess. A KNOWN absence (a
		// registered relay offline, or no relay profile here) is not live.
		return false
	}
	if it.AuthorKind == authorKindClanker {
		return true
	}
	return !live
}

// stageTrackerAuthorOwnedOwnerWorking reports whether a live, non-clanker owner
// is holding an author-owned rework row itself: the one case the shared lane
// withholds it for (reason withheldReasonOwnerWorking).
func stageTrackerAuthorOwnedOwnerWorking(it StageTrackerItem, presence func(string) (automerge.ContributorPresence, bool)) bool {
	if it.AuthorKind == authorKindClanker {
		return false
	}
	live, _ := stageTrackerAdoptLane(it, presence)
	return live
}

// The reasons the adopt offering is held (stageTrackerAdoptOfferHeld): the
// row's work is not take-over-able at all, whatever its lane's liveness.
const (
	// stageTrackerAdoptHeldSelf: the PR is one of the hive's own (the App
	// bot, an agent lane, or a posting identity such as the configured
	// ai_author). The adoption engine refuses to re-home its own branch
	// (refuseSelfAuthoredSupersede, AdoptBlockedSelfAuthored "PR is
	// self-authored"), so an Adopt offer would ask the operator to hand the
	// hive its own PR (hivecommons/hive#24899).
	stageTrackerAdoptHeldSelf = "the hive's own PR: its own lanes carry it, so there is nothing to take over"
	// stageTrackerAdoptHeldCI: a head whose CI has not settled, whether a
	// pushed head whose CI or re-review is still running
	// (stageTrackerPushPending), checks running with none failing yet
	// (ciChecking), or a shard already failed while others still report
	// (ciUnsettled). An item is ready to be taken over only once the run
	// settles red or the review fails; while checks run, its own lane holds
	// it and neither the hive, another clanker, nor a person may take it
	// (hivecommons/hive#24915, #24917, #24922).
	stageTrackerAdoptHeldCI = "CI is still running on the head: its own lane holds it until the run settles red or the review fails"
	// stageTrackerAdoptHeldLane: the author's lane holds the rework — queued
	// in its fix queue, claimed by its relay, or a new head already up for
	// re-review. Requested with no evidence (sent, nobody has acted) is the
	// one rework state that stays adoptable once the run settles
	// (hivecommons/hive#24959).
	stageTrackerAdoptHeldLane = "its lane holds the rework (queued, claimed or a new head up): nothing may take it over mid-work"
	// stageTrackerAdoptHeldMoot: a closing issue of the PR is closed as not
	// planned, so the PR may be moot; the row points at closing it rather
	// than adopting it (hivecommons/hive#24931).
	stageTrackerAdoptHeldMoot = "its issue is closed as not planned: close the PR instead of adopting it"
)

// stageTrackerAdoptOfferHeld is the offering gate every Adopt / Adopt now
// surface shares (the row's Adopt affordance, the takeover's Adopt now and
// Reroute, and the decision park's adopt option through
// stageTrackerAdoptable). Adopt means the hive takes a PR over from a party
// that is not the hive, and only once the item is ready: the hive's own PR
// (any of its posting identities) is never adoptable, a PR whose closing
// issue was closed as not planned is cleanup rather than a takeover, a head
// whose CI has not settled is not ready, and a rework its lane holds
// (queued, claimed or pushed) is in progress. It returns the hold reason in
// plain words, "" when the row may offer. Rows merely in CI or in review
// (050/060) never reach an offering surface: the parks are where offerings
// happen, and a pushed park row is the one this gate catches.
func stageTrackerAdoptOfferHeld(it StageTrackerItem) string {
	if it.linkedIssueNotPlanned {
		return stageTrackerAdoptHeldMoot
	}
	if it.AuthorKind == authorKindHive || it.hiveAuthored {
		return stageTrackerAdoptHeldSelf
	}
	if stageTrackerPushPending(it) || it.ciChecking || it.ciUnsettled {
		return stageTrackerAdoptHeldCI
	}
	if stageTrackerReworkHeld(it) {
		return stageTrackerAdoptHeldLane
	}
	return ""
}

// stageTrackerReworkHeld reports whether the author's lane holds the
// rework: the fix waits in its queue (evidence queued), its relay took the
// task (in_progress / claim) or a new head is up that the hive has not
// answered yet (pushed, awaiting CI or the re-review). "Requested with no
// evidence" — sent, nobody has acted — leaves the item take-over-able once
// the run settles, and so does a pushed head the hive has already answered:
// one the engine evaluated and returned to its author (Rework.Reasked), or
// one the row says the author owes the next move on (Rework.OwedBy). That
// push is spent, the rework is owed again, and a hold on it would keep the
// row from every lane for as long as nobody pushes
// (hivecommons/hive#25960, #25969). A head the hive's rebase loop still
// has in hand stays held; a loop that gave up does not hold.
func stageTrackerReworkHeld(it StageTrackerItem) bool {
	r := it.Rework
	if r == nil {
		return false
	}
	if r.State == reworkStateInProgress {
		return true
	}
	if r.State == reworkStatePushed {
		if stageTrackerRebaseInHand(it) {
			// The hive is rebasing the pushed head: a second writer on the
			// branch would race that rebase. A loop that gave up
			// (Rebase.Exhausted) holds nothing.
			return true
		}
		// A push the engine has not answered yet is work in flight, unless
		// the row already says the author owes the next move on that head
		// (red CI, findings, a conflict nobody is rebasing): then the push
		// is spent whether or not the stage record re-entered on it
		// (hivecommons/hive#25969). OwedBy is filled once the row's CI and
		// review activity are known, so the surfaces that read the finished
		// row (the shared lane) see it; an earlier read holds as before.
		if r.awaitsHive() && r.OwedBy != reworkOwedByAuthor {
			return true
		}
	}
	switch r.Evidence {
	case reworkEvidenceQueued, reworkEvidenceClaim:
		return true
	}
	return false
}

// stageTrackerAdoptRowOffer is the row's own Adopt affordance (the activity
// monitor's `decide:adopt` action, which reads item.adoption). An item at an
// adopt park offers it when the adoptable machinery can take the head over
// and the author's lane is not live: a dead lane cannot progress the item on
// its own, so taking it over is the maintainer's. A live lane keeps waiting
// on its own, and a person's PR has no clanker lane to be offline, so it is
// left to the decision park's explicit Adopt now (hivecommons/hive#24311).
// nil when no offer is due.
func stageTrackerAdoptRowOffer(it StageTrackerItem, rec stagelabels.Record, hasRec bool, presence func(string) (automerge.ContributorPresence, bool), clock stageTrackerAdoptionClock, policy string, now time.Time) *StageTrackerAdoption {
	if it.AuthorKind == authorKindHuman || !stageTrackerAdoptParkStage(it.Stage) {
		return nil
	}
	if stageTrackerAdoptOfferHeld(it) != "" {
		// The hive's own PR, a moot PR, an unsettled run or a rework its
		// lane holds: nothing to take over; the row keeps showing its owner
		// and state.
		return nil
	}
	if slices.Contains(it.Modifiers, modHold) {
		// A hold is released before anything is taken over.
		return nil
	}
	if !stageTrackerAdoptable(it, rec, hasRec, clock, policy) {
		return nil
	}
	live, known := stageTrackerAdoptLane(it, presence)
	if !known || live {
		return nil
	}
	out := &StageTrackerAdoption{Author: it.Author, Due: true, Action: decisionActionAdopt, ReleaseAction: decisionActionReleaseQueue, Policy: policy}
	if it.StageSince != nil {
		t := *it.StageSince
		out.Since = &t
	}
	if p, ok := presence(it.Author); ok {
		out.AuthorRegistered, out.AuthorOnline = p.Registered, p.Online
		if !p.LastSeen.IsZero() {
			t := p.LastSeen
			out.AuthorLastSeen = &t
		}
	}
	gone := stageTrackerAdoptionOfflineFor(*out, now)
	who := "the author"
	if it.Author != "" {
		who = "@" + it.Author
	}
	out.Text = "waiting on " + who + " (lane offline" + gone + ") — adopt?"
	return out
}

// stageTrackerAdoptionText is the plain-words pill/tooltip for a 072 row:
//
//	waiting on @hanthor (maintainer, offline 26h) — adopt?
//	waiting on @hanthor (offline 40m, 2 nudges) — adoption due in a moment
//	waiting on @hanthor (online, 1 nudge)
func stageTrackerAdoptionText(author string, a StageTrackerAdoption, now time.Time) string {
	who := "the author"
	if author != "" {
		who = "@" + author
	}
	if a.BlockedBy == stagelabels.AdoptBlockedReleasedToWorkers {
		_, text := stageTrackerReleaseWords(StageTrackerItem{Author: author}, a, "", now)
		return text
	}
	if a.BlockedBy == stagelabels.AdoptBlockedAuthorPerson {
		// An offered item must not read as waiting on a person: the shared
		// clanker lane carries it, so the caption says so.
		if a.PoolOffered {
			return poolOfferedAdoptionText(who)
		}
		return "waiting on " + who + " to push — a person's pull request; no worker takes it over unless a maintainer presses Adopt now"
	}
	if a.QueuedBy == stagelabels.AdoptForcedByPersonTimer {
		if a.PoolOffered {
			return "released — the shared clanker lane will take the rework"
		}
		return "Adopting… (queued by this repository's takeover timer; the hive opens its copy on the next stage pass)"
	}
	if a.QueuedBy == stagelabels.AdoptForcedByAbandoned {
		return "Adopting… (no worker can push to this fork's branch; the hive opens its copy on the next stage pass)"
	}
	if a.QueuedBy == stagelabels.AdoptForcedByUnwritable {
		return "Adopting… (no worker may push the fix to this branch; the hive opens its copy on the next stage pass)"
	}
	if a.QueuedBy == stagelabels.AdoptForcedByGraceElapsed {
		return "Adopting… (adoption grace elapsed; the hive opens its copy on the pass now running)"
	}
	if a.QueuedBy != "" {
		if a.PoolOffered {
			return "released — the shared clanker lane will take the rework (adoption queued by @" + a.QueuedBy + ")"
		}
		return "Adopting… (queued by @" + a.QueuedBy + "; the hive opens its copy on the next stage pass)"
	}
	if a.PoolOffered && a.BlockedBy == "" {
		// The row is the shared lane's work, so it must not read as waiting on
		// its owner: an offered row names the pickup, with the nudge count
		// kept so the history stays visible (hivecommons/hive#25844 review).
		text := poolOfferedAdoptionText(who)
		if a.Nudges > 0 {
			text += " (" + plural(a.Nudges, "nudge") + ")"
		}
		return text
	}
	var facts []string
	if a.AuthorMaintainer {
		facts = append(facts, "maintainer")
	}
	if a.AuthorOnline {
		facts = append(facts, "online")
	} else {
		facts = append(facts, "offline"+stageTrackerAdoptionOfflineFor(a, now))
	}
	if a.Nudges > 0 && !(a.Due && a.BlockedBy != "") {
		facts = append(facts, plural(a.Nudges, "nudge"))
	}
	text := "waiting on " + who + " (" + strings.Join(facts, ", ") + ")"
	blockedText := stageTrackerAdoptionBlockedText(a.BlockedBy, a.Policy)
	switch {
	case a.BlockedBy == stagelabels.AdoptBlockedAuthorMaintainer && a.Policy == config.AdoptionMaintainerPolicyAsk:
		text += " — adopt?"
		if a.AutoAdoptAt != nil {
			text += " " + stageTrackerAskTakeoverText(*a.AutoAdoptAt, now)
		}
	case a.BlockedBy == stagelabels.AdoptBlockedAuthorMaintainer:
		text += " — maintainer-owned: automatic adoption is disabled by maintainer_policy=never"
	case a.BlockedBy == stagelabels.AdoptBlockedForkRehomeRefused:
		text += ": " + blockedText
	case blockedText != "":
		text += " — " + blockedText
	case a.AutoDue:
		text += " — hive adopts it on the next sweep" + stageTrackerAdoptionNeverHedge(a, " unless")
	case a.AutoAdoptAt != nil && a.AutoAdoptAt.After(now):
		text += " — hive adopts it in " + stageTrackerShortDuration(max(a.AutoAdoptAt.Sub(now), time.Minute)) + " unless a new head lands" + stageTrackerAdoptionNeverHedge(a, " or")
	}
	return text
}

// stageTrackerAskTakeoverText says what an unanswered maintainer_policy: ask
// question ends in, and when.
func stageTrackerAskTakeoverText(at, now time.Time) string {
	if !at.After(now) {
		return "With no answer, the hive adopts it on the next sweep"
	}
	return "With no answer, the hive adopts it in " + stageTrackerShortDuration(max(at.Sub(now), time.Minute))
}

// poolOfferedAdoptionText is the wording of a row the shared worker lane offers.
func poolOfferedAdoptionText(who string) string {
	return "released — any worker may take it, " + who + "'s own included"
}

// stageTrackerAdoptionBlockedText is the one plain-words wording for an
// adoption block, shared by the Activity monitor's adoption pill
// (stageTrackerAdoptionText) and the Rework queue's blocked row. Keeping the
// wording here means a new AdoptBlocked* reason is described in one place
// and the two views cannot disagree.
func stageTrackerAdoptionBlockedText(blockedBy, policy string) string {
	switch blockedBy {
	case stagelabels.AdoptBlockedAuthorPerson:
		return "author is a person"
	case stagelabels.AdoptBlockedReleasedToWorkers:
		return "the shared worker lane carries the rework, so the hive opens no copy"
	case stagelabels.AdoptBlockedAuthorMaintainer:
		if policy == config.AdoptionMaintainerPolicyNever {
			return "author maintains this repository (maintainer_policy=never)"
		}
		return "author maintains this repository"
	case stagelabels.AdoptBlockedForkRehomeRefused:
		return "the hive cannot push to this fork's branch, so it will not adopt it; an idle head the hive can move is taken over onto its own branch, otherwise it stays with its author"
	case stagelabels.AdoptBlockedHumanClaim:
		return "an owner or maintainer has claimed the issue: the hive will not adopt this PR unless they release the claim"
	case stagelabels.AdoptBlockedOperatorAdmission:
		return "contributor-managed: operator approval recorded for this head; existing review/CI requirements still apply"
	case stagelabels.AdoptBlockedCoveredByOpenPR:
		return "another open PR (a person's or the hive's) already covers the issue: the hive will not adopt this one"
	case stagelabels.AdoptBlockedSelfAuthored:
		return "PR is self-authored"
	case stagelabels.AdoptBlockedSupersedeConflict:
		return "supersede conflicts with base"
	case stagelabels.AdoptBlockedTakeoverGuarded:
		return "the hive did not take it over: a security flag, a hold, a new commit or the adoption policy came in between"
	}
	if blockedBy != "" {
		return "adoption blocked: " + blockedBy
	}
	return ""
}

// stageTrackerAdoptionNeedsDecision reports whether a blocked adoption at a
// 071 / 072 row is one the operator must settle. Only these blocks leave the
// PR without another path: an author-person or maintainer hold ends in an
// explicit Adopt / Adopt now (maintainer_policy=never asks nobody), and a
// fork rehome refusal ends in a reroute or a decision to leave the PR. The
// other blocks already settled the wait elsewhere: a person admitted the
// head (operator-admission), a claim owns
// the issue (human-claim), another open PR covers it (covered-by-open-pr),
// or the adoption request was consumed (self-authored / supersede conflict).
// For those the tracker has no adoption decision to ask about, so the Rework
// queue must not call them "Waiting on operator" (a separate decision on the
// row, such as needs-human, still counts).
func stageTrackerAdoptionNeedsDecision(blockedBy, policy string) bool {
	switch blockedBy {
	case stagelabels.AdoptBlockedAuthorPerson, stagelabels.AdoptBlockedForkRehomeRefused:
		return true
	case stagelabels.AdoptBlockedAuthorMaintainer:
		// ask leaves the call to a person (Adopt); never is the policy's
		// own word and asks nobody.
		return policy == config.AdoptionMaintainerPolicyAsk
	}
	return false
}

// stageTrackerAdoptionNeverHedge qualifies the auto-adopt countdown under
// maintainer_policy: never and ask. The engine has not read the author's repository
// permission yet (it only does so once due), so a maintainer's head never
// reaches the promised moment at all and the row cannot promise adoption for
// every author the way it does under adopt (hivecommons/hive#15692). lead is
// the conjunction that joins the clause to the text before it.
func stageTrackerAdoptionNeverHedge(a StageTrackerAdoption, lead string) string {
	switch a.Policy {
	case config.AdoptionMaintainerPolicyNever:
		return lead + " the author maintains this repository"
	case config.AdoptionMaintainerPolicyAsk:
		// ask reads the permission at the same due moment and then asks
		// the maintainer instead of adopting (hivecommons/hive#15742).
		return lead + " the author maintains this repository, then it asks"
	}
	return ""
}

// stageTrackerAdoptionOfflineFor renders " 26h" for the time the author's
// hive has been gone: since its last heartbeat when one is known and later
// than the first nudge, else since the first nudge.
func stageTrackerAdoptionOfflineFor(a StageTrackerAdoption, now time.Time) string {
	var from time.Time
	if a.Since != nil {
		from = *a.Since
	}
	if a.AuthorLastSeen != nil && a.AuthorLastSeen.After(from) {
		from = *a.AuthorLastSeen
	}
	if from.IsZero() || !now.After(from) {
		return ""
	}
	d := now.Sub(from)
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf(" %dd", int(d/(24*time.Hour)))
	case d >= time.Hour:
		return fmt.Sprintf(" %dh", int(d/time.Hour))
	default:
		return fmt.Sprintf(" %dm", max(1, int(d/time.Minute)))
	}
}

// stageTrackerAdoptionCaption folds the adoption line into the 072 caption:
// "Returned to @hanthor — waiting on @hanthor (maintainer, offline 26h) —
// adopt?" replaces the bare "@hanthor must act (2 nudges sent)".
func stageTrackerAdoptionCaption(caption string, a *StageTrackerAdoption) string {
	if a == nil || a.Text == "" {
		return caption
	}
	// Only the trailing "— @x must act (N nudges sent)" clause is replaced;
	// the reason clause before it ("review swarm requested changes") stays.
	head := caption
	if i := strings.LastIndex(caption, " — "); i >= 0 && strings.Contains(caption[i:], " must act") {
		head = caption[:i]
	}
	return head + " — " + a.Text
}

// stageTrackerSupersedesIndex maps each superseding PR's store key to the
// closed original it replaced (hivecommons/hive#15135). The original's
// record carries SupersededBy; the tracker never renders that record as a
// row (addPR drops it, and a closed PR has no open item), so the live
// PR's chip is the one trace the tracker keeps. When several originals
// name the same superseder the lowest-numbered one is kept.
func stageTrackerSupersedesIndex(store *stagelabels.Store, baseURL string) map[string]StageTrackerSupersedes {
	out := map[string]StageTrackerSupersedes{}
	if store == nil {
		return out
	}
	for _, key := range store.Keys() {
		rec, ok := store.Get(key)
		if !ok || !rec.Superseded() {
			continue
		}
		repo, numText, found := strings.Cut(key, "#")
		number, err := strconv.Atoi(numText)
		if !found || err != nil || number <= 0 || repo == "" {
			continue
		}
		by := stagelabels.Key(repo, rec.SupersededBy)
		if prev, dup := out[by]; dup && prev.Number <= number {
			continue
		}
		sup := StageTrackerSupersedes{Number: number, URL: overviewItemURL("", repo, number, "pr", baseURL), Open: rec.SupersededOpen}
		if !rec.SupersededAt.IsZero() {
			t := rec.SupersededAt
			sup.ClosedAt = &t
		}
		out[by] = sup
	}
	return out
}

// stageTrackerLinkedPRFinished reports whether a PR state the caches
// resolved (stageTrackerPRStateResolver) means the PR is no longer open
// work: closed unmerged or merged. Unknown ("") is not finished.
func stageTrackerLinkedPRFinished(state string) bool {
	return state == blockedOnPRStateClosed || state == blockedOnPRStateMerged
}

package dashboard

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/review"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The post-decision state machine (hivecommons/hive#15126). The owner
// pressed "Let hive decide" on three 090 rows; the hive recorded
// adopt-supersede. The row then showed, all at once, a green ✓, a spinner
// "Hive is deciding…", the striped "Ready for human merge · untrusted
// author" pill and a toast — and later two sub-rows per issue once the
// hive's copy opened. Nothing on the row said which state it was in.
//
// The tracker now projects a recorded decision onto the row:
//
//	deciding   — the job runs: the row's pill reads "Hive deciding…"
//	            (SPA pending caption); no badge.
//	decided    — the ledger has the verdict (last_operator_action.verdict)
//	            and its effect has not landed yet: the row LEAVES 090 for
//	            the merge gate (080) with `decided{...}` naming the verdict,
//	            the sub-step ("Adopted · hive rebases & merges next pass")
//	            and when the next pass is due; the ✓ badge is the decision
//	            badge, never a merge celebration.
//	landed     — the effect shows (the item moved stage, or the hive's copy
//	            exists): `decided.effect: landed`, no projection; the
//	            adoption pair is explicit (adopted_from on the copy,
//	            adopted_by on the original).
//	timed-out  — past decisions.delegate.effect_timeout with no effect:
//	            back to the real stage with `decided.effect: timed-out`;
//	            the #15063 no-effect path offers the options.

// StageTrackerDecided is the `decided` field of a row with a recorded
// decision.
type StageTrackerDecided struct {
	// CurrentBlocker is a finished-snapshot blocker that outranks a recorded
	// operator approval. Head binds that explanation to the displayed PR.
	CurrentBlocker string `json:"current_blocker,omitempty"`
	Head           string `json:"head,omitempty"`
	// Action is the ledger action (let-hive-decide, approve, queue-merge,
	// merge-now); Verdict the delegate's verdict for let-hive-decide
	// (adopt-supersede, approve, …), else the action's own verb.
	Action  string `json:"action"`
	Verdict string `json:"verdict"`
	Rule    string `json:"rule,omitempty"`
	// Actor is who pressed the button; At when the decision was recorded.
	Actor string    `json:"actor,omitempty"`
	At    time.Time `json:"at"`
	// Effect is pending | landed | timed-out | none (a decision that keeps
	// the park expects nothing to happen).
	Effect string `json:"effect"`
	// StageBefore is the stage the row really wears while Effect is
	// pending (the projection moved it to Stage).
	StageBefore int `json:"stage_before,omitempty"`
	// Stage is the stage the projection moves the row onto while Effect
	// is pending (0 = the real stage stays).
	Stage int `json:"stage,omitempty"`
	stage stagelabels.Stage
	// Word is the pill's lead word ("Adopted", "Approved"); Text the full
	// sub-step ("Adopted · hive rebases & merges next pass"); Title the
	// badge tooltip ("Hive decided 17:51 — adopted (supersede); next:
	// adoption pass in 4m").
	Word  string `json:"word"`
	Text  string `json:"text"`
	Title string `json:"title"`
	// Acting is the in-flight caption the SPA shows while the effect is
	// pending ("Adopting · opening hive copy…"), never a verb from another
	// decision.
	Acting string `json:"acting,omitempty"`
	// NextAt is when the pass that carries the effect out is due.
	NextAt *time.Time `json:"next_at,omitempty"`
	// EffectTimeoutSeconds is the window Effect is judged against.
	EffectTimeoutSeconds int64 `json:"effect_timeout_s,omitempty"`
	// SupersededBy is the hive's copy once an adoption landed.
	SupersededBy int `json:"superseded_by,omitempty"`
	// HumanMerges marks an approval on a repo whose auto-merge is off: a
	// person merges the PR, so the row waits on a person, not the hive.
	HumanMerges bool `json:"human_merges,omitempty"`
	// Asked names the author lane a direction was dispatched to ("the author
	// agent", "@x's clanker", "the hive's fixer"); "" when no lane carries a
	// direction on this item. AskedAt is when the direction was recorded and
	// WaitingSeconds how long it has waited (deferred/adoptable only).
	Asked          string     `json:"asked,omitempty"`
	AskedAt        *time.Time `json:"asked_at,omitempty"`
	WaitingSeconds int64      `json:"waiting_seconds,omitempty"`
	// NewCommit is true when a commit landed after the ask; Adoptable is true
	// once the author-silence window elapsed with no new commit.
	NewCommit bool `json:"new_commit,omitempty"`
	Adoptable bool `json:"adoptable,omitempty"`
}

// StageTrackerAdoptedFrom is the `adopted_from` field of the hive's copy
// in an adoption pair: the original PR and the owner's decision that led
// here, so the copy's chip reads "↳ adopted from #15029 · you approved
// 17:51".
type StageTrackerAdoptedFrom struct {
	Number int    `json:"number"`
	URL    string `json:"url,omitempty"`
	Author string `json:"author,omitempty"`
	// DecidedBy / DecidedAt / DecidedAction are the original's recorded
	// operator action when one led to the adoption.
	DecidedBy     string     `json:"decided_by,omitempty"`
	DecidedAt     *time.Time `json:"decided_at,omitempty"`
	DecidedAction string     `json:"decided_action,omitempty"`
	Verdict       string     `json:"verdict,omitempty"`
	// State is the original's state: "open" (still open; closes when the
	// copy merges) or "closed" (closed as superseded). The chip's hover
	// says which, since the original is not listed as a row of its own
	// (hivecommons/hive#15526).
	State string `json:"state,omitempty"`
	Text  string `json:"text"`
}

const (
	decidedEffectPending  = "pending"
	decidedEffectLanded   = "landed"
	decidedEffectTimedOut = "timed-out"
	decidedEffectNone     = "none"
	// decidedEffectDeferred is a recorded "ask the author to fix CI" that has
	// not produced a new commit yet: the item is explicitly waiting on the
	// author lane, who was told and when (hivecommons/hive#24094 / #24152).
	decidedEffectDeferred = "deferred"
	// decidedEffectAdoptable is the same ask past
	// decisions.delegate.author_silence_timeout with no new commit: the row
	// offers "adopt due to no response" instead of waiting on the author.
	decidedEffectAdoptable = "adoptable"
)

// stageTrackerQueuedForMergeWord is the one chevron word for every
// "nothing left but the merge itself" state (hivecommons/hive#16653): a
// recorded approval reads the same as 080 and a merge-train seat, with a
// short qualifier after the dot saying why it has not merged yet. The
// SPA's STAGE_TRACKER_QUEUED_FOR_MERGE_WORD mirrors it.
const stageTrackerQueuedForMergeWord = "Queued for merge"

// decidedVerb is the pill / caption vocabulary per verdict.
type decidedVerb struct {
	Word   string
	Text   string
	Acting string
	Plain  string
	// Stage is the stage the row is projected onto while the effect is
	// pending (None keeps the real stage).
	Stage stagelabels.Stage
}

var decidedVerbs = map[string]decidedVerb{
	string(delegatedecision.VerdictAdoptSupersede):  {Word: "Adopted", Text: "Adopted · hive rebases & merges next pass", Acting: "Adopting · opening hive copy…", Plain: "adopted (supersede)", Stage: stagelabels.AwaitingMergeAdmission},
	string(delegatedecision.VerdictApprove):         {Word: stageTrackerQueuedForMergeWord, Text: stageTrackerQueuedForMergeWord + " · next pass", Acting: "Approving…", Plain: "approved", Stage: stagelabels.AwaitingMergeAdmission},
	string(delegatedecision.VerdictDirection):       {Word: "Sent back", Text: "Sent back · waiting for a new commit", Acting: "Sending back…", Plain: "direction given", Stage: stagelabels.None},
	string(delegatedecision.VerdictCloseDuplicate):  {Word: "Closing", Text: "Closing · duplicate, leaves the tracker next refresh", Acting: "Closing…", Plain: "closed as duplicate", Stage: stagelabels.None},
	string(delegatedecision.VerdictCloseSuperseded): {Word: "Closing", Text: "Closing · superseded, leaves the tracker next refresh", Acting: "Closing…", Plain: "closed as superseded", Stage: stagelabels.None},
	string(delegatedecision.VerdictNotNow):          {Word: "Closing", Text: "Closing · declined for now, leaves the tracker next refresh", Acting: "Closing…", Plain: "declined for now", Stage: stagelabels.None},
	string(delegatedecision.VerdictClose):           {Word: "Closing", Text: "Closing · advisory resolved, leaves the tracker next refresh", Acting: "Closing…", Plain: "closed as completed", Stage: stagelabels.None},
	operatorActionQueueMerge:                        {Word: stageTrackerQueuedForMergeWord, Text: stageTrackerQueuedForMergeWord + " · after CI", Acting: "Recording approval…", Plain: "queued for merge — hive merges it on its next pass once CI is green", Stage: stagelabels.AwaitingMergeAdmission},
	operatorActionMergeNow:                          {Word: "Merging", Text: "Merging · now as maintainer", Acting: "Merging…", Plain: "merged now as maintainer", Stage: stagelabels.MergeQueue},
}

// stageTrackerDecidedVerdict names the verdict a recorded action stands
// for: the delegate's verdict for let-hive-decide, the action itself for a
// direct approve / queue-merge / merge-now. "" when the action records no
// decision the row can project.
func stageTrackerDecidedVerdict(a *StageTrackerOperatorAction) string {
	if a == nil {
		return ""
	}
	// A stall settles the ledger entry as no-effect (or no-op on a repeat
	// click); the recorded decision still exists and must keep its row
	// projection, or the row falls back to "Needs human · decision" and the
	// owner cannot tell the action did anything (hivecommons/hive#24094).
	switch a.Outcome {
	case operatorActionOutcomeApplied, operatorActionOutcomeNoEffect, operatorActionOutcomeNoOp:
	default:
		return ""
	}
	switch a.Action {
	case operatorActionLetHiveDecide:
		return a.Verdict
	case operatorActionApprove, operatorActionQueueMerge, operatorActionMergeNow:
		return a.Action
	}
	return ""
}

// stageTrackerDecided derives the decision projection for a PR row from
// its newest recorded action, or nil when none is a decision, on a repo
// the hive merges.
func stageTrackerDecided(it StageTrackerItem, sweep automerge.SweepState, now time.Time, timeout time.Duration) *StageTrackerDecided {
	return stageTrackerDecidedWith(it, sweep, now, timeout, false, config.DefaultDelegateDecisionAuthorSilenceTimeout)
}

// stageTrackerDecidedWith is stageTrackerDecided with whether a person
// merges the row's PR: its repo's auto-merge is off
// (config.RepoAutoMergeEnabled, the switch the merge sweep and the
// tracker's 000-new auto-merge-off caption read). A recorded approval
// there projects onto 090 Ready for human merge — "a person merges it" —
// rather than 080 "Queued for merge · next pass", and never times out:
// no hive pass is coming, so its absence is not a stall.
func stageTrackerDecidedWith(it StageTrackerItem, sweep automerge.SweepState, now time.Time, timeout time.Duration, humanMerges bool, silence time.Duration) *StageTrackerDecided {
	a := it.LastOperatorAction
	verdict := stageTrackerDecidedVerdict(a)
	if verdict == "" {
		return nil
	}
	d := &StageTrackerDecided{Action: a.Action, Verdict: verdict, Rule: a.Rule, Actor: a.Actor, At: a.At, EffectTimeoutSeconds: int64(timeout / time.Second)}
	verb, known := decidedVerbs[verdict]
	if !known {
		// A decision that keeps the park (recommend-only, owner-only,
		// refused): nothing is expected to change.
		d.Effect = decidedEffectNone
		d.Word, d.Text = "Decided", "Hive decided: "+delegatedecision.VerdictPlain(delegatedecision.Verdict(verdict))+" — still yours to decide"
		d.Title = stageTrackerDecidedTitle(d, delegatedecision.VerdictPlain(delegatedecision.Verdict(verdict)), "", now)
		return d
	}
	d.Word, d.Text, d.Acting = verb.Word, verb.Text, verb.Acting
	approval := verdict == string(delegatedecision.VerdictApprove) || verdict == operatorActionQueueMerge || verdict == operatorActionMergeNow
	if approval && a.HeadSHA != "" && a.HeadSHA != it.Head {
		d.Effect, d.Word, d.Acting = decidedEffectNone, "Earlier approval recorded", ""
		d.Text = "Operator approval recorded on a previous head; current checks and reviews still apply"
		if it.Head == "" {
			d.Text = "Operator approval recorded; current head unavailable, so current approval cannot be established"
		}
		d.Title = d.Text
		return d
	}
	if blocker := stageTrackerApprovalReviewBlocker(it); approval && blocker != "" {
		d.Effect, d.Word, d.Acting = decidedEffectNone, "Review changes requested", ""
		d.CurrentBlocker, d.Head = blocker, it.Head
		d.Text = d.CurrentBlocker + " · operator approval recorded separately, not review approval or merge readiness"
		d.Title = d.Text
		return d
	}
	if parked := stageTrackerParkLabelOn(it); approval && parked != "" {
		// The click is recorded, but the park label is still on GitHub, so
		// the PR is not merge-eligible: do not call it queued.
		d.Effect, d.Word, d.Acting = decidedEffectNone, "Approval recorded", ""
		d.Text = "Approval recorded · " + parked + " not lifted yet, not queued for merge — approve again to retry"
		d.Title = d.Text
		return d
	}
	if verdict == string(delegatedecision.VerdictDirection) {
		return stageTrackerDecidedDirection(it, d, a, now, silence)
	}
	moved := a.StageAt != 0 && it.Stage != a.StageAt
	personNext := ""
	switch {
	case it.AdoptedBy > 0 && verdict == string(delegatedecision.VerdictAdoptSupersede):
		d.Effect, d.SupersededBy = decidedEffectLanded, it.AdoptedBy
		d.Text = stageTrackerSupersededNote(it.AdoptedBy, false)
	case moved || a.State == operatorActionStateAddressed:
		d.Effect = decidedEffectLanded
	case humanMerges && verdict == string(delegatedecision.VerdictApprove):
		// Approved, and only a person's merge is left: the row leaves the
		// park for 090 with the same sentence as the auto-merge-off gate,
		// no "Approving…" spinner, no next pass and no timeout.
		d.Effect, d.Word, d.Acting, d.HumanMerges = decidedEffectPending, "Approved", "", true
		d.Text = "Approved · " + stageTrackerAutoMergeOffGateText
		d.StageBefore, d.Stage, d.stage = it.Stage, stagelabels.ReadyForHumanMerge.Number(), stagelabels.ReadyForHumanMerge
		personNext = "a person merges it (auto-merge is off for this repo)"
	case !a.At.IsZero() && now.Sub(a.At) >= timeout:
		d.Effect = decidedEffectTimedOut
		d.Text = d.Word + " · no effect after " + formatETA(timeout) + " — options in the row menu"
	default:
		d.Effect = decidedEffectPending
		target := verb.Stage
		// Decision wins over a stale park label: a row still wearing 085
		// after a recorded direction becomes a native 070 repair request,
		// not evidence of coding or an unanswered ask (hivecommons/hive#15096 N13).
		if target == stagelabels.None && verdict == string(delegatedecision.VerdictDirection) && it.Stage == stagelabels.NeedsDecision.Number() {
			target = stagelabels.Fixing
			d.Text = "Fix requested · awaiting repair of " + stageTrackerReviewerPossessive(it) + " review"
		}
		if target != stagelabels.None {
			d.StageBefore, d.Stage, d.stage = it.Stage, target.Number(), target
		}
		if !sweep.NextFloorAt.IsZero() && sweep.NextFloorAt.After(now) {
			t := sweep.NextFloorAt
			d.NextAt = &t
		}
	}
	next := personNext
	if d.NextAt != nil {
		pass := "next pass"
		if verdict == string(delegatedecision.VerdictAdoptSupersede) {
			pass = "adoption pass"
		}
		next = pass + " in " + formatETA(d.NextAt.Sub(now))
	}
	d.Title = stageTrackerDecidedTitle(d, verb.Plain, next, now)
	return d
}

// stageTrackerDirectionAsked names the lane a recorded direction was sent to
// and whether any agent carries it. A person's PR has no lane: the direction
// has nowhere to go (the same rule as delegatedecision.DirectionCarrier).
func stageTrackerDirectionAsked(it StageTrackerItem) (string, bool) {
	if it.AdoptedBy > 0 || it.Stage == stagelabels.AdoptedByHive.Number() {
		return "the hive's fixer", true
	}
	switch it.AuthorKind {
	case authorKindClanker:
		if a := strings.TrimSpace(it.Author); a != "" {
			return "@" + a + "'s clanker", true
		}
		return "the author's clanker", true
	case authorKindHuman:
		return "", false
	}
	return "the author agent", true
}

// stageTrackerAdoptionCannotTake reports a fork head the adoption engine
// declined (fork-rehome-refused): neither the adoption clock nor Adopt now
// takes it over (stageTrackerAdoption), so "adopt due to no response" is
// not an option on that row.
func stageTrackerAdoptionCannotTake(it StageTrackerItem) bool {
	if it.Adoption != nil && it.Adoption.BlockedBy == stagelabels.AdoptBlockedForkRehomeRefused {
		return true
	}
	return strings.HasSuffix(strings.TrimSpace(it.Reason), ":"+stagelabels.AdoptBlockedForkRehomeRefused)
}

// stageTrackerDecidedDirection projects a recorded "ask the author to fix CI"
// direction: deferred while the author lane has not pushed a new commit, and
// adoptable once the author-silence window elapses. A new commit means the ask
// was carried out. The row names who was asked, when, and how long it waited,
// instead of falling back to "Needs human · decision" (hivecommons/hive#24094).
func stageTrackerDecidedDirection(it StageTrackerItem, d *StageTrackerDecided, a *StageTrackerOperatorAction, now time.Time, silence time.Duration) *StageTrackerDecided {
	asked, reached := stageTrackerDirectionAsked(it)
	d.Asked = asked
	var waited time.Duration
	if !a.At.IsZero() {
		at := a.At
		d.AskedAt = &at
		waited = now.Sub(a.At)
		if waited < 0 {
			waited = 0
		}
		d.WaitingSeconds = int64(waited / time.Second)
	}
	d.NewCommit = a.HeadSHA != "" && strings.TrimSpace(it.Head) != "" && !strings.EqualFold(a.HeadSHA, strings.TrimSpace(it.Head))
	when := stageTrackerHHMM(a.At)
	switch {
	case d.NewCommit:
		d.Effect = decidedEffectLanded
		d.Word = "Sent back"
		d.Text = "A new commit landed since the ask · checks re-run on it"
	case !reached:
		d.Effect = decidedEffectDeferred
		d.Word = "Asked author"
		d.Text = "Asked at " + when + " · waiting " + formatSinceWords(waited) + " · no author lane carries it"
	case silence > 0 && waited >= silence && stageTrackerAdoptionCannotTake(it):
		// The ask is spent and adoption cannot take this fork head: the
		// row keeps its park and its question instead of offering an
		// adoption that never runs.
		d.Effect = decidedEffectTimedOut
		d.Word, d.Acting = "Asked author", ""
		d.Text = "Asked " + asked + " at " + when + " · no new commit after " + formatSinceWords(waited) + " · the hive cannot adopt this fork head, still yours to decide"
		d.Title = d.Text
		return d
	case silence > 0 && waited >= silence:
		d.Effect = decidedEffectAdoptable
		d.Word = "Adoptable"
		d.Adoptable = true
		d.Text = "Author silent " + formatSinceWords(waited) + " · adopt due to no response"
	default:
		d.Effect = decidedEffectDeferred
		d.Word = "Asked author"
		d.Text = "Asked " + asked + " at " + when + " · waiting " + formatSinceWords(waited)
	}
	// A row still wearing 085 keeps its question if left there; project it to
	// 070 Fixing so the chevron matches the deferred state.
	if it.Stage == stagelabels.NeedsDecision.Number() {
		d.StageBefore, d.Stage, d.stage = it.Stage, stagelabels.Fixing.Number(), stagelabels.Fixing
	}
	next := ""
	if !reached {
		next = "no agent carries a direction on this PR; push the change yourself if the pull request is yours, else leave a changes-requested review"
	}
	d.Title = stageTrackerDecidedTitle(d, "direction given", next, now)
	return d
}

// stageTrackerHHMM renders a decision time as the row's clock ("00:29 UTC"),
// or a plain placeholder when it was not recorded.
func stageTrackerHHMM(t time.Time) string {
	if t.IsZero() {
		return "an unknown time"
	}
	return t.UTC().Format("15:04") + " UTC"
}

// stageTrackerParkLabelOn returns the needs-decision park label a PR row
// still wears (the snapshot's labels), or "".
func stageTrackerParkLabelOn(it StageTrackerItem) string {
	if it.Kind != "pr" {
		return ""
	}
	for _, l := range it.Labels {
		name := strings.TrimSpace(l)
		if strings.EqualFold(name, stagelabels.NeedsDecision.Label()) || strings.EqualFold(name, ghpkg.PRNeedsDecisionStageLabel) {
			return name
		}
	}
	return ""
}

func stageTrackerApprovalReviewBlocker(it StageTrackerItem) string {
	stage := stageByNumber(it.Stage)
	if it.Kind != "pr" || (stage != stagelabels.Fixing && stage != stagelabels.NeedsAuthor && stage != stagelabels.ReturnedToContributor &&
		stage != stagelabels.NeedsDecision && stage != stagelabels.ReadyForHumanMerge) {
		return ""
	}
	if it.Push != nil && it.Push.State == pushStatePushed {
		return ""
	}
	if !strings.Contains(it.Reason, stageengineprstage.ContributorLaneReasonChangesRequested) &&
		!strings.Contains(it.Reason, stagelabels.LaneReasonChangesRequested) {
		return ""
	}
	why := "Review changes requested on the current head"
	if it.Head == "" {
		why = "Review changes requested; evaluated head unavailable"
	}
	actor := it.Author
	if it.Rework != nil && it.Rework.Actor != "" {
		actor = it.Rework.Actor
	}
	if actor != "" {
		why += " · waiting on @" + actor
		if it.AuthorKind == authorKindClanker {
			why += "'s contributor agent"
		}
		why += " to address the review"
	}
	return why
}

// stageTrackerDecidedTitle is the badge tooltip: "Hive decided 17:51 —
// adopted (supersede); next: adoption pass in 4m" (you · Let hive decide ·
// hive chose adopt-supersede).
func stageTrackerDecidedTitle(d *StageTrackerDecided, plain, next string, now time.Time) string {
	who := "hive"
	if d.Action != operatorActionLetHiveDecide {
		who = "you"
	}
	title := who + " decided " + d.At.UTC().Format("15:04") + " UTC — " + plain
	if d.Action == operatorActionLetHiveDecide {
		// Leads with what was chosen and what hive decided, never with the
		// ask the decision already answered (hivecommons/hive#15096 N13).
		title = "You chose Let hive decide · hive decided: " + plain
		if d.Rule != "" {
			title += " (" + delegatedecision.RulePlain(d.Rule) + ")"
		}
		title += " · " + d.At.UTC().Format("15:04") + " UTC · hive chose " + d.Verdict
	}
	switch d.Effect {
	case decidedEffectPending:
		if next != "" {
			title += "; next: " + next
		}
	case decidedEffectLanded:
		if d.SupersededBy > 0 {
			title += "; hive's copy is #" + strconv.Itoa(d.SupersededBy)
		} else {
			title += "; in effect"
		}
	case decidedEffectTimedOut:
		title += "; not in effect after " + formatETA(time.Duration(d.EffectTimeoutSeconds)*time.Second) + " — see the row menu"
	case decidedEffectDeferred, decidedEffectAdoptable:
		title += "; " + d.Text
	case decidedEffectNone:
		title += "; nothing changes by itself"
	}
	return title
}

// coverReason is the issue lane's reason for riding a PR (stageengine
// derive_issue.go).
func coverReason(pr int, stage stagelabels.Stage) string {
	return "open PR #" + strconv.Itoa(pr) + " covers it (PR at " + stage.String() + ")"
}

// stageTrackerProjectDecided moves a row whose decision is pending onto
// the stage the decision leads to, so the chevron, pill and counts read
// the decided state instead of the 090 it still wears on GitHub.
func stageTrackerProjectDecided(it *StageTrackerItem, d *StageTrackerDecided, sweep automerge.SweepState, now time.Time) {
	if it == nil || d == nil {
		return
	}
	if d.Effect == decidedEffectDeferred || d.Effect == decidedEffectAdoptable {
		stageTrackerProjectDeferred(it, d)
		return
	}
	if d.Effect != decidedEffectPending {
		return
	}
	stage := d.stage
	if stage == stagelabels.None {
		return
	}
	it.Stage, it.StageSlug, it.StageLabel = stage.Number(), stage.Slug(), stage.Label()
	t := d.At
	it.StageSince = &t
	it.HumanMergeReason, it.HumanMergeReasonText, it.ManualMerge, it.HumanApprover = "", "", false, ""
	it.TrustedAuthorMerges = ""
	it.DecisionNeeded = nil
	it.Modifiers = slices.DeleteFunc(it.Modifiers, func(m string) bool { return m == modNeedsHuman || m == modNeedsDecision || m == modStalled })
	it.Caption, it.Actor = d.Text, StageActorHive
	if it.Kind == "pr" {
		it.Reason = ""
		if stage == stagelabels.Fixing {
			it.MergeGate = nil
			stageTrackerApplyCodeActivity(it, review.DispatchState{}, nil, now)
			it.Caption = it.CodeActivity.Caption
		} else {
			it.MergeGate = stageTrackerMergeGate(it.Repo, it.Number, stage, stagelabels.Record{}, false, sweep, now)
		}
	} else {
		it.Reason = coverReason(it.LinkedPR, stage)
		it.Mirrored = true
	}
}

// stageTrackerProjectDeferred renders the deferred / adoptable state of a
// recorded direction: the caption says who was asked, when and how long it has
// waited, and (past the author-silence window) the row offers adoption. It
// clears the stale Needs human / Needs decision pills so the row no longer
// reads as an unanswered decision.
func stageTrackerProjectDeferred(it *StageTrackerItem, d *StageTrackerDecided) {
	it.Caption, it.Actor = d.Text, StageActorHive
	it.DecisionNeeded = nil
	it.HumanMergeReason, it.HumanMergeReasonText, it.ManualMerge, it.HumanApprover = "", "", false, ""
	it.Modifiers = slices.DeleteFunc(it.Modifiers, func(m string) bool { return m == modNeedsHuman || m == modNeedsDecision || m == modStalled })
	if it.Kind == "pr" && d.stage != stagelabels.None {
		it.Stage, it.StageSlug, it.StageLabel = d.stage.Number(), d.stage.Slug(), d.stage.Label()
		t := d.At
		it.StageSince = &t
		if d.stage == stagelabels.Fixing {
			// The row left the decision park: do not keep the stale merge
			// gate from 085 beside the deferred caption.
			it.MergeGate = nil
		}
	}
	if d.Adoptable && it.Adoption == nil {
		t := d.At
		it.Adoption = &StageTrackerAdoption{Author: it.Author, Due: true, Action: decisionActionAdopt, Since: &t,
			Text: "author silent " + formatSinceWords(time.Duration(d.WaitingSeconds)*time.Second) + " · adopt?"}
	}
}

// stageTrackerHumanMerges reports a repo whose auto-merge is off
// (config.RepoAutoMergeEnabled), as the build path's 000-new caption reads
// it; false without a config, the projection before this check.
func (s *Server) stageTrackerHumanMerges(repo string) bool {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return false
	}
	return !s.deps.Config.RepoAutoMergeEnabled(repo)
}

// applyDecidedProjection stamps `decided` on every PR with a recorded
// decision, projects pending ones onto their decided stage, carries the
// projection to the issue rows riding those PRs, and makes adoption pairs
// explicit (adopted_from on the hive's copy). Runs after
// applyOperatorActions and before the linked-PR mirror.
func (s *Server) applyDecidedProjection(items []StageTrackerItem, now time.Time) {
	sweep := s.stageTrackerSweepState()
	timeout := s.delegatedEffectTimeout()
	store := s.stageStoreOrShared()
	prs := map[string]*StageTrackerItem{}
	for i := range items {
		it := &items[i]
		if it.Kind != "pr" {
			continue
		}
		prs[it.Repo+"#"+strconv.Itoa(it.Number)] = it
		if it.Decided = stageTrackerDecidedWith(*it, sweep, now, timeout, s.stageTrackerHumanMerges(it.Repo), s.delegatedAuthorSilenceTimeout()); it.Decided != nil {
			stageTrackerProjectDecided(it, it.Decided, sweep, now)
		}
	}
	for i := range items {
		it := &items[i]
		if it.Kind != "issue" {
			continue
		}
		// An issue riding a decided PR follows it; one riding the original
		// of a landed adoption follows the hive's copy.
		if it.LinkedPR == 0 && len(it.LinkedPRs) == 1 {
			it.LinkedPR = it.LinkedPRs[0].Number
		}
		pr := prs[it.Repo+"#"+strconv.Itoa(it.LinkedPR)]
		if pr == nil {
			s.stageTrackerClosedOriginal(it, prs, store)
			stageTrackerListClosedOriginals(it, prs)
			continue
		}
		stageTrackerListClosedOriginals(it, prs)
		if copy := prs[it.Repo+"#"+strconv.Itoa(pr.AdoptedBy)]; pr.AdoptedBy > 0 && copy != nil {
			stageTrackerFollowAdoption(it, pr, copy)
			continue
		}
		if pr.Decided != nil && (pr.Decided.Effect == decidedEffectPending || pr.Decided.Effect == decidedEffectDeferred || pr.Decided.Effect == decidedEffectAdoptable) && it.Mirrored {
			it.Decided = pr.Decided
			stageTrackerProjectDecided(it, it.Decided, sweep, now)
			it.MergeGate = pr.MergeGate
		}
	}
	// Adoption pairs: the copy names its original and the decision that
	// led to it.
	for _, orig := range prs {
		if orig.AdoptedBy <= 0 {
			continue
		}
		copy := prs[orig.Repo+"#"+strconv.Itoa(orig.AdoptedBy)]
		if copy == nil {
			continue
		}
		copy.AdoptedFrom = stageTrackerAdoptedFrom(orig, now)
	}
}

// stageTrackerFollowAdoption re-points an issue row from the adopted
// original onto the hive's copy: the issue's pill follows the PR that will
// merge, and the original is listed as superseded.
func stageTrackerFollowAdoption(issue, orig, copy *StageTrackerItem) {
	issue.LinkedPR = copy.Number
	issue.Stage, issue.StageSlug, issue.StageLabel = copy.Stage, copy.StageSlug, copy.StageLabel
	issue.StageSince = copy.StageSince
	issue.Reason = coverReason(copy.Number, stagelabels.Stage(copy.Stage))
	issue.Caption, issue.Actor = copy.Caption, copy.Actor
	issue.MergeGate = copy.MergeGate
	issue.HumanMergeReason, issue.HumanMergeReasonText, issue.ManualMerge, issue.HumanApprover = "", "", false, ""
	issue.DecisionNeeded = nil
	issue.Mirrored = true
	issue.Modifiers = slices.DeleteFunc(issue.Modifiers, func(m string) bool { return m == modNeedsHuman || m == modNeedsDecision })
	if orig.Decided != nil {
		issue.Decided = orig.Decided
	}
}

// stageTrackerAdoptedFrom builds the copy's adopted_from from the original
// PR and its recorded decision.
func stageTrackerAdoptedFrom(orig *StageTrackerItem, now time.Time) *StageTrackerAdoptedFrom {
	af := &StageTrackerAdoptedFrom{Number: orig.Number, URL: orig.URL, Author: orig.Author, State: lineageFromStateOpen}
	text := "↳ adopted from #" + strconv.Itoa(orig.Number)
	if a := orig.LastOperatorAction; a != nil && stageTrackerDecidedVerdict(a) != "" {
		t := a.At
		af.DecidedBy, af.DecidedAt, af.DecidedAction, af.Verdict = a.Actor, &t, a.Action, stageTrackerDecidedVerdict(a)
		what := "you approved"
		if a.Action == operatorActionLetHiveDecide {
			what = "you let hive decide"
		}
		text += " · " + what + " " + a.At.UTC().Format("15:04") + " UTC"
	}
	af.Text = text
	return af
}

// stageTrackerClosedOriginal handles an issue whose covering PR is gone
// from the open-PR projection because it was closed as an adopted original
// (the operator closed #15029 once #15123 was open; close-first adoption
// makes this the normal case). The issue follows the hive's copy and lists
// the original as one closed line, never as a bare number.
func (s *Server) stageTrackerClosedOriginal(issue *StageTrackerItem, prs map[string]*StageTrackerItem, store *stagelabels.Store) {
	if issue.LinkedPR <= 0 || store == nil {
		return
	}
	rec, ok := store.Get(stagelabels.Key(issue.Repo, issue.LinkedPR))
	if !ok {
		return
	}
	copyNumber := rec.SupersededBy
	if copyNumber <= 0 {
		copyNumber = rec.AdoptedBy
	}
	copy := prs[issue.Repo+"#"+strconv.Itoa(copyNumber)]
	if copy == nil {
		return
	}
	orig := StageTrackerLinkedPR{Number: issue.LinkedPR, State: "closed", SupersededBy: copy.Number, Title: copy.Title,
		Caption: stageTrackerSupersededNote(copy.Number, true)}
	if a := s.stageTrackerLatestDecision(issue.Repo, issue.LinkedPR); a != nil {
		orig.LastOperatorAction = a
		copy.AdoptedFrom = stageTrackerAdoptedFrom(&StageTrackerItem{Number: issue.LinkedPR, LastOperatorAction: a}, time.Time{})
	} else if copy.AdoptedFrom == nil {
		copy.AdoptedFrom = &StageTrackerAdoptedFrom{Number: issue.LinkedPR, Text: "↳ adopted from #" + strconv.Itoa(issue.LinkedPR)}
	}
	copy.AdoptedFrom.State = lineageFromStateClosed
	stageTrackerFollowAdoption(issue, &StageTrackerItem{Number: issue.LinkedPR}, copy)
	issue.LinkedPRs = slices.DeleteFunc(issue.LinkedPRs, func(lp StageTrackerLinkedPR) bool { return lp.Number == orig.Number })
	issue.LinkedPRs = append(issue.LinkedPRs, orig)
}

// stageTrackerSupersededNote is the muted sub-row's trailing note for an
// adopted original (owner, hivecommons/hive#15511: one short line,
// "superseded · hive adopted → #15574"; "superseded · closed · hive adopted
// → #15574" once the close landed — the "re-authored with sign-off" part
// lives in the hover).
func stageTrackerSupersededNote(copy int, closed bool) string {
	if closed {
		return "superseded · closed · hive adopted → #" + strconv.Itoa(copy)
	}
	return "superseded · hive adopted → #" + strconv.Itoa(copy)
}

// stageTrackerListClosedOriginals lists, under an issue, the closed
// original of every hive copy the issue carries (the copy's lineage names
// it: from_number, from_state closed), as a muted "superseded · closed ·
// hive adopted → #M" line. Closed PRs are not in the open-PR projection, so
// without this the original vanished the moment the close-first close
// landed; the owner wants it visible in that muted form while its
// superseder is open (hivecommons/hive#15511). A copy that merged or closed
// is not listed, so its original goes with it.
func stageTrackerListClosedOriginals(issue *StageTrackerItem, prs map[string]*StageTrackerItem) {
	for _, lp := range slices.Clone(issue.LinkedPRs) {
		copy := prs[issue.Repo+"#"+strconv.Itoa(lp.Number)]
		if copy == nil || copy.Lineage == nil || copy.Lineage.Kind != lineageAdopted || copy.Lineage.FromState != lineageFromStateClosed || copy.Lineage.FromNumber <= 0 {
			continue
		}
		n := copy.Lineage.FromNumber
		if n == issue.LinkedPR || prs[issue.Repo+"#"+strconv.Itoa(n)] != nil {
			continue
		}
		closed := StageTrackerLinkedPR{Number: n, URL: copy.Lineage.FromURL, State: "closed", SupersededBy: copy.Number,
			Title: copy.Title, Author: copy.Lineage.FromAuthor, AuthorKind: copy.Lineage.FromAuthorKind, Caption: stageTrackerSupersededNote(copy.Number, true)}
		// The claims index may still list the original as open for a while
		// after the close: that bare entry becomes the muted line.
		if k := slices.IndexFunc(issue.LinkedPRs, func(x StageTrackerLinkedPR) bool { return x.Number == n }); k >= 0 {
			if issue.LinkedPRs[k].URL != "" {
				closed.URL = issue.LinkedPRs[k].URL
			}
			issue.LinkedPRs[k] = closed
			continue
		}
		issue.LinkedPRs = append(issue.LinkedPRs, closed)
	}
}

// stageTrackerLatestDecision reads the ledger for the newest decision
// recorded on repo#number, or nil.
func (s *Server) stageTrackerLatestDecision(repo string, number int) *StageTrackerOperatorAction {
	st := s.operatorActions()
	if st == nil {
		return nil
	}
	acts := st.List(repo, number)
	for i := len(acts); i > 0; i-- {
		a := stageTrackerOperatorAction(acts[:i], 0, nil, nil, time.Now(), operatorActionStuckAfter())
		if stageTrackerDecidedVerdict(a) != "" {
			// The original is closed: the decision is in effect.
			a.State = operatorActionStateAddressed
			return a
		}
	}
	return nil
}

// stageTrackerReviewerPossessive names the reviewer whose request the hive
// is addressing ("@hanthor's") when the row's decision question or caption
// carries a login, else "the".
func stageTrackerReviewerPossessive(it StageTrackerItem) string {
	texts := []string{it.Caption, it.Reason}
	if it.DecisionNeeded != nil {
		texts = append([]string{it.DecisionNeeded.Question, it.DecisionNeeded.Blocker}, texts...)
	}
	for _, t := range texts {
		if m := stageTrackerLoginRE.FindString(t); m != "" {
			return m + "'s"
		}
	}
	return "the"
}

var stageTrackerLoginRE = regexp.MustCompile(`@[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})`)

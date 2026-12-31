package dashboard

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// Remediation evidence kinds on the wire. A red review or CI result is a
// request for remediation, never proof that anybody is remediating; the
// PR in progress chevron reads "Remediating" only on one of these.
const (
	// remediationKindKick: a hive agent holds a fix kick for this head (fix
	// dispatch record, or the agent's current action is on the PR since the
	// red signal), or the claim ledger names a hive agent since then.
	remediationKindKick = "kick"
	// remediationKindClaim: a contributor's clanker took the fix task
	// (relay claim) or a clanker claim landed on the PR since the signal.
	remediationKindClaim = "claim"
	// remediationKindPush: a new head landed after the red signal.
	remediationKindPush = "push"
	// remediationKindComment is reserved for an author's acknowledging
	// comment; the tracker has no per-comment attribution yet, so no
	// derivation emits it (a bare updated_at bump is not evidence).
	remediationKindComment = "comment"
)

// Code activity states the remediation derivation adds.
const (
	// codeStateUnassigned: red review / CI on the current head and no
	// pickup evidence — the truthful waiting word.
	codeStateUnassigned = "unassigned"
	// codeStateRemediating: pickup evidence exists (kick / claim).
	codeStateRemediating = "remediating"
	// codeStateFixPushed: a head landed after the red signal; CI and the
	// re-review for it are the open work.
	codeStateFixPushed = "fix_pushed"
	// codeStateHiveFixing: the code-activity derivation's word for a hive
	// fix dispatch whose agent was observed editing the head
	// (stageTrackerApplyCodeActivity). The remediation derivation leaves it
	// standing.
	codeStateHiveFixing = "fixing"
)

// Remediation evidence sources more than one reader keys on.
const (
	// remediationSourceFixDispatch: a hive fix dispatch record for this head,
	// inside its pending-fix TTL.
	remediationSourceFixDispatch = "fix-dispatch"
	// remediationSourceAgentNow: a working hive agent whose current action is
	// on this PR.
	remediationSourceAgentNow = "agent-now"
	// remediationSourceReworkCommit: the author's pushed head on a rework
	// request (remediationFromRework).
	remediationSourceReworkCommit = "rework-commit"
)

// remediationLiveHiveKick reports a hive fix kick the tracker itself observed
// running: a fix dispatch record or a working agent's current action on the
// PR. Unlike a claim ledger row or a kick history entry, both sources lapse
// when the work stops, so they are a holder by construction. The board's
// holder test and the fixing lane's ownership test
// (stageTrackerFixingOtherOwner) share it, so the two cannot drift.
func remediationLiveHiveKick(ev *StageTrackerRemediation) bool {
	return ev != nil && ev.Kind == remediationKindKick &&
		(ev.Source == remediationSourceFixDispatch || ev.Source == remediationSourceAgentNow)
}

// StageTrackerRemediation is the evidence that somebody picked a red PR up:
// who, what kind of evidence, when it started and which record it rests on.
type StageTrackerRemediation struct {
	Actor  string     `json:"actor"`
	Kind   string     `json:"kind"`
	Since  *time.Time `json:"since,omitempty"`
	Source string     `json:"source"`
	// Head is the pushed head on push evidence.
	Head string `json:"head,omitempty"`
}

// stageTrackerRunHolder is the live runner the status payload reports holding
// repo#number. status.ClankerAgents is the SAME roster the left menu renders
// (relay sockets plus presence heartbeats), so a board chip built from it can
// only name a worker the panel also lists. It is evidence for a display word,
// never a claim and never authority.
type stageTrackerRunHolder struct {
	Login     string
	Role      string
	Kind      string
	State     string
	Transport string
	Instance  string
}

// stageTrackerRunHolderFor finds the live runner reporting repo#number, or
// nil when nobody does. A reviewer holding the same PR for review is a runner
// on the item but not on its fix, and the roster sorts role-ascending, so a
// reviewer row can sort ahead of the fixer's row on the same PR. The scan
// therefore keeps going past a non-remediating match and returns the first
// row remediating() accepts — the fix holder — falling back to the first
// match only when no row reports the fix, so a live fixer is never masked
// into "unclaimed" by a reviewer on the same item.
func stageTrackerRunHolderFor(status *StatusPayload, repo string, number int) *stageTrackerRunHolder {
	if status == nil || number <= 0 || strings.TrimSpace(repo) == "" {
		return nil
	}
	var first *stageTrackerRunHolder
	for _, a := range status.ClankerAgents {
		for _, it := range a.Items {
			if it.Number != number || !strings.EqualFold(strings.TrimSpace(it.Repo), strings.TrimSpace(repo)) || onlyReads(it.Kind) {
				continue
			}
			holder := &stageTrackerRunHolder{
				Login: a.Login, Role: a.Role, Kind: it.Kind, State: it.State,
				Transport: a.Transport, Instance: a.Instance,
			}
			if first == nil {
				first = holder
			}
			if holder.remediating() {
				return holder
			}
		}
	}
	return first
}

// remediating reports whether the holder's reported work is the fix itself:
// a fix-pr task, or an item the runner itself calls "remediating". A review
// row on the same PR is not the fix.
func (h *stageTrackerRunHolder) remediating() bool {
	if h == nil {
		return false
	}
	return strings.EqualFold(h.State, codeStateRemediating) || strings.EqualFold(h.Kind, taskKindFixPR)
}

// name is the holder as the board names it, e.g. "@alice's guide clanker".
// The role is what the left menu groups by, so the two surfaces name the same
// worker, not just the same person.
func (h *stageTrackerRunHolder) name() string {
	if h == nil || h.Login == "" {
		return ""
	}
	if role := strings.TrimSpace(h.Role); role != "" {
		return "@" + h.Login + "'s " + role + " clanker"
	}
	return "@" + h.Login + "'s clanker"
}

// stageTrackerRedSince reports when the current head's latest red signal
// (review changes requested, CI failing) began. A 07x row with no red
// activity recorded on its head is red since it entered the stage.
func stageTrackerRedSince(it *StageTrackerItem) (time.Time, string, bool) {
	var since time.Time
	word := ""
	if a := it.CIActivity; a != nil && strings.EqualFold(a.Head, it.Head) && a.State == "failing" {
		word = "CI failing"
		if a.Since != nil {
			since = *a.Since
		}
	}
	if a := it.ReviewActivity; a != nil && strings.EqualFold(a.Head, it.Head) && a.State == "changes_requested" {
		word = "Changes requested"
		if a.Since != nil && a.Since.After(since) {
			since = *a.Since
		}
	}
	if word != "" {
		return since, word, true
	}
	if it.Stage == trackerNumberFixing || it.Stage == trackerNumberNeedsAuthor || it.Stage == trackerNumberReturned {
		if it.StageSince != nil {
			since = *it.StageSince
		}
		return since, stageTrackerFixRequestedWord, true
	}
	return time.Time{}, "", false
}

// stageTrackerFixRequestedWord is the red word for a 07x row whose current
// head has no review / CI verdict recorded yet.
const stageTrackerFixRequestedWord = "Fix requested"

// PR in progress chevron words for a red PR nobody has picked up. They
// name the PR's lifecycle state — who owes the next head — never the CI
// or review verdict, which is the CI / Review chevron's information and
// stays in the detail (hivecommons/hive#16643).
const (
	// prProgressNeedsRemediationWord is the truthful word for a red PR no
	// live runner reports holding: the findings are real, the pickup is not.
	// It never implies a worker is on the row, and the caption appends
	// "unclaimed" so the board and the left menu agree that nobody holds it.
	prProgressNeedsRemediationWord = "Needs remediation"
	prProgressFixOwedWord          = "fix owed"
	prProgressUnclaimedSuffix      = " · unclaimed"
)

// stageTrackerRemediationEvidence is the one place pickup evidence is read.
// Each source is independent; the most recent evidence wins so a kick that
// follows a push (the agent iterating) reads as remediating again. On a
// deferred head (deferred) an agent's comment is the deferral or a note
// about it, never pickup.
// laneClaim is the role-work lane's live claim on the item
// (stageTrackerLaneClaim), which the tracker build passes in; nil when no lane
// holds it. Keeping the lane claim here is what makes the board and the lane
// agree: a PR a scanner claimed from GET /api/contribute/role-work reads
// "Remediating · @login's clanker" instead of "Unassigned", so the board never
// advertises claimed work as free.
func stageTrackerRemediationEvidence(it *StageTrackerItem, dispatch review.DispatchState, status *StatusPayload, laneClaim *StageTrackerRemediation, redSince, now time.Time, deferred bool) *StageTrackerRemediation {
	var best *StageTrackerRemediation
	consider := func(c *StageTrackerRemediation) {
		if c == nil || c.Actor == "" {
			return
		}
		if c.Since != nil && c.Since.After(now) {
			t := now
			c.Since = &t
		}
		if best == nil || (c.Since != nil && (best.Since == nil || c.Since.After(*best.Since))) {
			best = c
		}
	}
	consider(remediationFromFixDispatch(it, dispatch, status, now))
	consider(remediationFromAgentNow(it, status, redSince, now, deferred))
	consider(remediationFromClaimant(it, redSince))
	consider(laneClaim)
	consider(remediationFromRework(it))
	consider(remediationFromPush(it, redSince))
	return best
}

// stageTrackerLaneClaim is the role-work lane's live claim on repo#number, as
// pickup evidence for the board: kind claim, source
// stageTrackerLaneClaimSource, actor the holder's login (a farm worker's
// "login#instance" holder names the login). Nil when no lane holds the item.
// The claim store is in-memory and tiny, so this costs the tracker build no
// I/O; the tracker's own TTL-cached body may lag a claim by up to that TTL,
// which is the same lag every other evidence source has.
func (s *Server) stageTrackerLaneClaim(repo string, number int) *StageTrackerRemediation {
	claims := s.clankerLaneClaims()
	if claims == nil {
		return nil
	}
	claim, held := claims.LiveFixClaim(repo, number)
	if !held {
		return nil
	}
	login := strings.TrimSpace(claim.Holder)
	if i := strings.Index(login, "#"); i >= 0 {
		login = login[:i]
	}
	if login == "" {
		return nil
	}
	var since *time.Time
	if !claim.ClaimedAt.IsZero() {
		since = timePtr(claim.ClaimedAt)
	}
	return &StageTrackerRemediation{
		Actor:  "@" + login + "'s clanker",
		Kind:   remediationKindClaim,
		Since:  since,
		Source: stageTrackerLaneClaimSource,
	}
}

func remediationFromFixDispatch(it *StageTrackerItem, dispatch review.DispatchState, status *StatusPayload, now time.Time) *StageTrackerRemediation {
	qualify := stageTrackerRepoQualifier(status)
	for _, fix := range dispatch.Fixes {
		if fix.Agent == "" || !trackerHeadMatches(it.Repo, it.Number, it.Head, qualify(fix.Repo), fix.Number, fix.HeadSHA) ||
			fix.Dispatched.IsZero() || fix.Dispatched.After(now) || now.Sub(fix.Dispatched) > review.DefaultPendingFixTTL {
			continue
		}
		return &StageTrackerRemediation{Actor: fix.Agent, Kind: remediationKindKick, Since: timePtr(fix.Dispatched), Source: remediationSourceFixDispatch}
	}
	return nil
}

// remediationFromAgentNow: a working hive agent whose current action is on
// this PR and landed after the red signal. Review actions are the review
// swarm's, not a fix; on a deferred head (deferred) neither is a comment or
// a label, which the deferring run itself posts.
func remediationFromAgentNow(it *StageTrackerItem, status *StatusPayload, redSince, now time.Time, deferred bool) *StageTrackerRemediation {
	if status == nil {
		return nil
	}
	qualify := stageTrackerRepoQualifier(status)
	for _, worker := range status.Agents {
		action := worker.LastAction
		if worker.Busy != "working" || worker.Paused || action == nil || !action.Current || !agentCausedAuditActions[action.Action] ||
			action.Action == github.AuditActionPRReviewed || action.Action == github.AuditActionAgentReviewRequested ||
			(deferred && (action.Action == github.AuditActionAgentCommentCreated || action.Action == github.AuditActionAgentLabelApplied)) ||
			action.Number != it.Number || !strings.EqualFold(qualify(action.Repo), it.Repo) {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, action.At)
		if err != nil || at.After(now) || at.Before(redSince) {
			continue
		}
		return &StageTrackerRemediation{Actor: worker.Name, Kind: remediationKindKick, Since: &at, Source: remediationSourceAgentNow}
	}
	return nil
}

// remediationFromClaimant: a claim-ledger / claim-comment claim that landed
// after the red signal. Authorship (source author) is not pickup.
func remediationFromClaimant(it *StageTrackerItem, redSince time.Time) *StageTrackerRemediation {
	c := it.Claimant
	if c == nil || c.Since == nil || c.Since.Before(redSince) {
		return nil
	}
	switch {
	case c.Kind == claimantKindHiveAgent && (c.Source == claimantSourceClaimLedger || c.Source == claimantSourceKickHistory) && c.Agent != "":
		return &StageTrackerRemediation{Actor: c.Agent, Kind: remediationKindKick, Since: c.Since, Source: c.Source}
	case c.Kind == claimantKindClanker && (c.Source == claimantSourceClaimLedger || c.Source == claimantSourceClaimComment) && c.Login != "":
		return &StageTrackerRemediation{Actor: "@" + c.Login + "'s clanker", Kind: remediationKindClaim, Since: c.Since, Source: c.Source}
	}
	return nil
}

// remediationFromRework: the contributor relay holds the fix task
// (in_progress) or the author's head landed (pushed).
func remediationFromRework(it *StageTrackerItem) *StageTrackerRemediation {
	r := it.Rework
	if r == nil || r.Actor == "" {
		return nil
	}
	switch r.State {
	case reworkStateInProgress:
		return &StageTrackerRemediation{Actor: "@" + r.Actor + "'s clanker", Kind: remediationKindClaim, Since: r.Since, Source: "contributor-fix-relay"}
	case reworkStatePushed:
		return &StageTrackerRemediation{Actor: "@" + r.Actor, Kind: remediationKindPush, Since: r.Since, Source: remediationSourceReworkCommit, Head: r.Head}
	}
	return nil
}

// remediationFromPush: the recorded push is newer than the red signal. A
// push the red review was given on is the reviewed head, not a fix.
func remediationFromPush(it *StageTrackerItem, redSince time.Time) *StageTrackerRemediation {
	p := it.Push
	if p == nil || p.State != pushStatePushed || p.Since == nil || !p.Since.After(redSince) {
		return nil
	}
	actor := p.Login
	if actor == "" {
		actor = it.Author
	}
	if actor == "" {
		actor = "author"
	}
	head := p.Sha
	if head == "" {
		head = it.Head
	}
	return &StageTrackerRemediation{Actor: "@" + actor, Kind: remediationKindPush, Since: p.Since, Source: "recorded-push", Head: head}
}

// stageTrackerNextRemediator names who is expected to pick a red PR up when
// nobody has: the configured fixer for hive-owned PRs, the author otherwise.
func stageTrackerNextRemediator(it *StageTrackerItem, fixer string) string {
	hiveOwned := it.AuthorKind == authorKindHive || (it.Claimant != nil && it.Claimant.Kind == claimantKindHiveAgent)
	if it.Stage == trackerNumberNeedsAuthor || it.Stage == trackerNumberReturned {
		hiveOwned = false
	}
	if hiveOwned {
		if fixer == "" {
			fixer = review.DefaultFixerAgent
		}
		return fixer
	}
	if it.Author != "" {
		return "@" + it.Author
	}
	return "author"
}

// stageTrackerFixerAgent is the configured fix agent (review.fixer_agent),
// falling back to the dispatcher's default.
func stageTrackerFixerAgent(cfg *config.Config) string {
	if cfg != nil && strings.TrimSpace(cfg.Review.FixerAgent) != "" {
		return strings.TrimSpace(cfg.Review.FixerAgent)
	}
	return review.DefaultFixerAgent
}

func stageTrackerShortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func stageTrackerShortAge(since *time.Time, now time.Time) string {
	if since == nil || since.After(now) {
		return ""
	}
	d := now.Sub(*since).Round(time.Minute)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// stageTrackerApplyRemediation runs after stageTrackerApplyCodeActivity: on
// a PR whose current head is red (or that sits in a 07x fix stage) it
// replaces the code activity with the evidence-based remediation word and
// records the evidence on the item. Observed code work (fixing) and a
// same-head CI retry keep their own, more specific words. A hive deferral
// of the head (it.Deferral, set by the caller) reads Deferred unless pickup
// evidence is newer than it; it.Deferral survives only on a Deferred row.
func stageTrackerApplyRemediation(it *StageTrackerItem, dispatch review.DispatchState, status *StatusPayload, fixer string, now time.Time) {
	stageTrackerApplyRemediationWithLane(it, dispatch, status, fixer, nil, now)
}

// stageTrackerApplyRemediationWithLane is stageTrackerApplyRemediation with
// the role-work lane's live claim on the item (nil when none): a claim a
// scanner took from the lane is pickup evidence, so the board's chevron reads
// Remediating the moment the item is claimed.
func stageTrackerApplyRemediationWithLane(it *StageTrackerItem, dispatch review.DispatchState, status *StatusPayload, fixer string, laneClaim *StageTrackerRemediation, now time.Time) {
	it.Remediation = nil
	deferral := it.Deferral
	it.Deferral = nil
	if deferral != nil && !strings.EqualFold(deferral.Head, it.Head) {
		deferral = nil
	}
	if it.Kind != "pr" || it.Head == "" || it.Superseded != nil || it.Stage == trackerNumberNeedsDecision || it.Stage >= trackerNumberAwaitingMerge {
		return
	}
	stageTrackerAdoptHumanDecision(it)
	redSince, redWord, red := stageTrackerRedSince(it)
	if !red {
		return
	}
	out := it.CodeActivity
	if out == nil {
		out = trackerUnknownActivity(it.Head, "Code activity unknown")
	}
	// A 07x row whose head carries no red verdict yet and a push marker: the
	// push IS the new head (stageTrackerPushFor binds it to the current
	// head). Its native word stands; the push is the evidence — unless the
	// hive deferred that head after it landed.
	if redWord == stageTrackerFixRequestedWord && out.State == "pushed" && it.Push != nil {
		if push := remediationFromPush(it, time.Time{}); deferral == nil || stageTrackerPickupAfter(push, deferral) {
			it.Remediation = push
			return
		}
	}
	ev := stageTrackerRemediationEvidence(it, dispatch, status, laneClaim, redSince, now, deferral != nil)
	it.Remediation = ev
	if out.State == codeStateHiveFixing && out.Active {
		return
	}
	if out.State == "waiting_ci" && out.Source == "recorded-ci-retry" {
		return
	}
	// 074: the hive adopted the repair; the stage word stands.
	if out.State == "adopted" {
		return
	}
	redAt := ""
	if !redSince.IsZero() {
		redAt = " at " + redSince.UTC().Format(time.RFC3339)
	}
	// A holder is a LIVE runner reporting the item in the roster the left menu
	// renders, or a hive fix kick the tracker itself observed running (a fix
	// dispatch record, or a working agent's current action on the PR). A claim
	// ledger entry, a claim comment or a fix-queue in-flight flag is evidence
	// that somebody ONCE picked the item up; it is not proof that anybody
	// holds it now, which is exactly the gap the operator reported.
	holder := stageTrackerRunHolderFor(status, it.Repo, it.Number)
	liveHiveKick := remediationLiveHiveKick(ev)
	// The role-work lane's own claim is live by construction —
	// LiveFixClaim prunes expired claims, so a TTL-current claim IS a
	// holder even before the worker's relay socket or presence heartbeat
	// names the item (#25807). The once-picked-up sources #25842 guarded
	// against (claim ledger, claim comment, fix-queue in-flight) are
	// unaffected: they never carry this source.
	liveLaneClaim := ev != nil && ev.Source == stageTrackerLaneClaimSource
	held := (holder != nil && holder.remediating()) || liveHiveKick || liveLaneClaim
	switch {
	case deferral != nil && !stageTrackerPickupAfter(ev, deferral):
		// The hive decided this head: its deferral and successors are the
		// PR's state, not an absence of pickup (hivecommons/hive#17347).
		out = stageTrackerDeferredActivity(it, deferral, redWord, redSince)
		it.Remediation, it.Deferral = nil, deferral
		it.DisplayColumn = trackerNumberPRInProgress
	case ev != nil && ev.Kind == remediationKindPush && stageTrackerPushFailedCI(it, ev):
		// CI finished red on the pushed head: the push is spent and the fix is
		// owed again. Not "CI pending", and not the reviewer's turn
		// (hivecommons/hive#26488).
		out = &StageTrackerActivity{Head: it.Head, State: codeStateUnassigned, Source: codeSourceCIFailedOnPush, Since: it.CIActivity.Since}
		out.Caption = stageTrackerCIFailedWord(it) + " · fix owed by " + stageTrackerWorkerOf(it)
		out.Detail = ev.Actor + " pushed " + stageTrackerShortSHA(ev.Head) + ", and CI finished on it without success. The PR needs another fix before a review."
		it.Remediation = nil
		it.DisplayColumn = trackerNumberPRInProgress
	case ev != nil && ev.Kind == remediationKindPush:
		out = &StageTrackerActivity{Head: it.Head, State: codeStateFixPushed, Actor: ev.Actor, Source: ev.Source, Since: ev.Since}
		out.Caption = "Fix pushed " + stageTrackerShortSHA(ev.Head) + " · re-review pending"
		if a := it.CIActivity; a != nil && strings.EqualFold(a.Head, it.Head) && (a.State == "queued" || a.State == "running" || (a.State == "unknown" && !stageTrackerCIConcluded(a))) {
			out.Caption = "Fix pushed " + stageTrackerShortSHA(ev.Head) + " · CI pending"
		}
		out.Detail = ev.Actor + " pushed " + stageTrackerShortSHA(ev.Head) + " after the " + strings.ToLower(redWord) + " signal" + redAt +
			"; CI and the re-review on the new head decide whether it stands (evidence: push, " + ev.Source + ")."
		it.DisplayColumn = trackerNumberReviewPending
	case ev != nil && !held:
		// Pickup evidence with no live holder: a claim or kick was recorded
		// (a claim ledger row, a claim comment, a fix-queue task left
		// in-flight), but no relay socket or presence heartbeat reports
		// holding the item. Say so plainly instead of implying a worker: the
		// board and the left menu then agree that nobody is on it.
		next := stageTrackerNextRemediator(it, fixer)
		out = &StageTrackerActivity{Head: it.Head, State: codeStateUnassigned, Actor: ev.Actor, Source: "no-live-holder", Since: timePtr(redSince)}
		if redSince.IsZero() {
			out.Since = nil
		}
		out.Caption = prProgressNeedsRemediationWord + prProgressUnclaimedSuffix + " · next: " + next
		what := map[string]string{remediationKindKick: "a hive fix kick", remediationKindClaim: "a clanker claim", remediationKindComment: "an acknowledgment"}[ev.Kind]
		out.Detail = redWord + redAt + "; " + what + " was recorded (evidence: " + ev.Kind + ", " + ev.Source
		if ev.Since != nil {
			out.Detail += ", since " + ev.Since.UTC().Format(time.RFC3339)
		}
		out.Detail += "), but no live relay or presence heartbeat reports holding this item now. It reads Remediating again when a runner announces it, a hive fix kick starts or " + next + " pushes."
		it.DisplayColumn = trackerNumberPRInProgress
	case ev != nil:
		out = &StageTrackerActivity{Head: it.Head, State: codeStateRemediating, Actor: ev.Actor, Source: ev.Source, Since: ev.Since, ObservedAt: timePtr(now), Active: true}
		// Name the live holder when there is one, in the same words the left
		// menu groups by ("@login's <role> clanker"), so a board chip and a
		// panel row cannot describe the same claim differently.
		out.Caption = stageTrackerRemediatingWord + " · " + ev.Actor
		if holder != nil && holder.remediating() {
			out.Caption = stageTrackerRemediatingWord + " · " + holder.name()
		}
		if age := stageTrackerShortAge(ev.Since, now); age != "" {
			out.Caption += " · " + age
		}
		if it.CodeActivity != nil && it.CodeActivity.State == "waiting_ci" {
			out.Caption += " · waiting for CI"
		}
		what := map[string]string{remediationKindKick: "a hive fix kick is running", remediationKindClaim: "a contributor clanker claimed the fix", remediationKindComment: "the author acknowledged"}[ev.Kind]
		out.Detail = redWord + redAt + "; " + what + " (evidence: " + ev.Kind + ", " + ev.Source
		if ev.Since != nil {
			out.Detail += ", since " + ev.Since.UTC().Format(time.RFC3339)
		}
		if holder != nil && holder.remediating() {
			heldBy := holder.name()
			if holder.Instance != "" {
				heldBy += " (" + holder.Instance + ")"
			}
			out.Detail += "; held now by " + heldBy + " in the live worker roster"
		}
		out.Detail += ")."
		it.DisplayColumn = trackerNumberPRInProgress
	case out.State == "waiting_owner":
		// The PR in progress chevron speaks the PR's own lifecycle; the red
		// word (CI failing / changes requested) is the CI or Review
		// chevron's and rides only in the detail (hivecommons/hive#16643).
		out.Caption = strings.Replace(out.Caption, " · not observed coding", " · "+prProgressFixOwedWord, 1)
		if holder != nil && holder.remediating() {
			out.Caption += " · " + holder.name()
		} else {
			out.Caption += prProgressUnclaimedSuffix
		}
		out.Detail = redWord + redAt + "; no push, claim or fix kick seen since. A new head from @" + it.Author + ", a clanker claim or a hive adoption would move it."
		it.DisplayColumn = trackerNumberPRInProgress
	default:
		next := stageTrackerNextRemediator(it, fixer)
		out = &StageTrackerActivity{Head: it.Head, State: codeStateUnassigned, Source: "no-pickup-evidence", Since: timePtr(redSince)}
		if redSince.IsZero() {
			out.Since = nil
		}
		out.Caption = prProgressNeedsRemediationWord + prProgressUnclaimedSuffix
		// The 2026-12-20 role-work incident: "Unassigned" beside a non-empty
		// role-work lane read as available work. A covering PR names the
		// issues it holds back ("covers #152, #25245 +1"), so the operator
		// can tell the work behind it is not on offer. An issue the ladder
		// withholds never reaches this caption — remediation runs on PR rows
		// only (stageTrackerApplyWithheld marks issue rows) — its row wears
		// the "not handed out" pill instead.
		if covers := stageTrackerCoveredIssueWord(it); covers != "" {
			out.Caption += " · " + covers
		}
		if r := it.Rework; r != nil && r.Evidence == reworkEvidenceQueued && r.Actor != "" {
			out.Caption += fmt.Sprintf(" · fixer queued, %d ahead", r.Ahead)
			next = "@" + r.Actor + "'s clanker"
		}
		out.Caption += " · next: " + next
		out.Detail = redWord + redAt + "; no fix kick, claim or new head seen since. It switches to Remediating when a hive fix kick for this head runs, a clanker claims it or " + next + " pushes."
		if it.CodeActivity != nil && it.CodeActivity.Blocker != "" {
			out.Blocker = it.CodeActivity.Blocker
		}
		it.DisplayColumn = trackerNumberPRInProgress
	}
	it.CodeActivity = out
	if it.Stage == trackerNumberFixing && it.Superseded == nil &&
		(it.Caption == "" || strings.HasPrefix(it.Caption, "Waiting for fixer") || strings.HasPrefix(it.Caption, "New head pushed") ||
			strings.HasPrefix(it.Caption, stageTrackerRemediatingWord) || strings.HasPrefix(it.Caption, prProgressNeedsRemediationWord) ||
			strings.HasPrefix(it.Caption, "Fixing") || strings.HasPrefix(it.Caption, prProgressDeferredWord)) {
		it.Caption = out.Caption
	}
}

// stageTrackerPickupAfter reports whether pickup evidence landed after the
// deferral: a later kick, claim or push for the same head outranks it.
// Undated evidence does not.
func stageTrackerPickupAfter(ev *StageTrackerRemediation, d *StageTrackerDeferral) bool {
	if ev == nil || ev.Since == nil {
		return false
	}
	return d.Since == nil || ev.Since.After(*d.Since)
}

// stageTrackerAdoptHumanDecision: a review verdict that asked for a human
// decision stops reading "awaiting human decision" once the row is back in
// PR in progress with the hive on it — adopted (074) or in a fix stage —
// and nobody is actually parked on a person. The findings are then changes
// the hive is addressing; the decision question rides in the detail.
func stageTrackerAdoptHumanDecision(it *StageTrackerItem) {
	a := it.ReviewActivity
	if a == nil || a.State != "human_decision" || !strings.EqualFold(a.Head, it.Head) {
		return
	}
	if it.NeedsHuman || it.OnHold || it.Hold != nil || it.Stage == trackerNumberNeedsDecision {
		return
	}
	switch it.Stage {
	case trackerNumberAdopted, trackerNumberFixing, trackerNumberNeedsAuthor, trackerNumberReturned:
	default:
		return
	}
	who := "the hive adopted the repair"
	if it.Stage != trackerNumberAdopted {
		who = "the row is under repair"
	}
	a.State, a.Caption, a.Active = "changes_requested", "Review findings · changes requested", false
	a.Source += reviewSourceAdoptedDecision
	detail := "The review swarm asked for a human decision; " + who + ", so its findings are the changes to make."
	if a.Blocker != "" {
		detail += " Question: " + a.Blocker
	}
	a.Detail = strings.TrimSpace(detail + " " + a.Detail)
}

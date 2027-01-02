package dashboard

import (
	"strings"
	"time"
)

// The live-holder presentation rule (hivecommons/hive#25460 and the
// operator's 2026-12-21 report on #25820, #25866, #25896, #25842, #25815).
//
// A 070/072 row used to describe the PR's AUTHOR, not the item's holder:
// the chevron read "Waiting for @author · not observed coding" (or
// "Deferred"), the 072 adoption line read "waiting on @author … — adopt?"
// / "author-owned …", and the row still offered "Adopt now — hive takes it
// over". Meanwhile role-work reported claimed_by=… and worker-presence
// listed the item with state=working. The operator saw a stalled row while
// a live worker was remediating it, and the adopt pill invited a takeover
// that would have fought that worker.
//
// The rule is one sentence: while the lane or a presence heartbeat reports a
// live holder for this item, the row renders as being worked — the state word
// is Remediating, the caption names no author-owned wait, and no takeover
// affordance is offered. The author-owned / waiting wording applies only when
// there is genuinely no live holder. Presentation only: nothing here changes
// what the lane offers, claims, withholds or the stage number.
//
// This is deliberately NOT confidence_score: that field is mergeability, not
// coverage, and says nothing about who is working the item.

// stageTrackerRemediatingWord is the one state word for an item being
// worked. The existing Remediating vocabulary is reused verbatim (the
// 070 activity chip and the stage short word already say it) instead of
// introducing a second spelling or a per-role variant.
const stageTrackerRemediatingWord = "Remediating"

// Sources of a live holder, in the order the presentation prefers them: an
// explicit claim beats a heartbeat, and a heartbeat beats the display roster.
const (
	stageTrackerLiveHolderClaimSource    = "role-work-claim"
	stageTrackerLiveHolderPresenceSource = "worker-presence"
	stageTrackerLiveHolderRosterSource   = "live-roster"
)

// StageTrackerLiveHolder is the live worker that holds an item right now,
// as the role-work lane or the worker-presence registry reports it. It is
// display evidence only, never a claim and never authority.
type StageTrackerLiveHolder struct {
	Login    string     `json:"login"`
	Role     string     `json:"role,omitempty"`
	Instance string     `json:"instance,omitempty"`
	Kind     string     `json:"kind,omitempty"`
	State    string     `json:"state,omitempty"`
	Source   string     `json:"source"`
	Since    *time.Time `json:"since,omitempty"`
}

// Name is the holder in the words the left menu groups by:
// "@alice's scanner clanker". A login-only holder reads "@alice's clanker".
func (h *StageTrackerLiveHolder) Name() string {
	if h == nil || strings.TrimSpace(h.Login) == "" {
		return ""
	}
	login := "@" + strings.TrimSpace(h.Login)
	if role := strings.TrimSpace(h.Role); role != "" {
		return login + "'s " + role + " clanker"
	}
	return login + "'s clanker"
}

// stageTrackerLiveHolderStage reports whether the row is at a stage the
// live-holder rule speaks for: 070 fixing or 072 returned to contributor.
// Other stages have their own holder words (a review claim, a sentinel
// pill) and are left alone.
func stageTrackerLiveHolderStage(stage int) bool {
	return stage == trackerNumberFixing || stage == trackerNumberReturned
}

// stageTrackerLiveHolderOn finds the live holder for repo#number, or nil
// when nobody legitimately holds it. It reads the same evidence the
// role-work lane and the worker-presence endpoint expose:
//
//  1. a live role-work claim (any role, any instance) — the explicit claim
//     the lane lists as claimed_by;
//  2. a worker-presence record with this item and a non-terminal state —
//     the heartbeat the presence endpoint lists;
//  3. the live roster the left menu renders (status.ClankerAgents), which
//     folds relay sockets and presence heartbeats together.
//
// An expired claim is pruned by the store; an expired presence record is
// pruned by List. A terminal presence state ("done", "released", …) is not
// a holder. When the holder's presence expires or the claim is released,
// this returns nil and the row's own wording comes back.
func (s *Server) stageTrackerLiveHolderOn(repo string, number int, status *StatusPayload) *StageTrackerLiveHolder {
	if s == nil || number <= 0 || strings.TrimSpace(repo) == "" {
		return nil
	}
	if claim, ok := s.clankerLaneClaims().liveClaimForItem(repo, number); ok {
		login, instance := splitLaneClaimHolder(claim.Holder)
		if login != "" {
			since := claim.ClaimedAt
			if since.IsZero() {
				since = claim.RenewedAt
			}
			out := &StageTrackerLiveHolder{
				Login: login, Role: claim.Role, Instance: instance,
				Source: stageTrackerLiveHolderClaimSource,
			}
			if !since.IsZero() {
				out.Since = &since
			}
			return out
		}
	}
	if rec, item, ok := s.workerPresence().holderFor(repo, number); ok {
		since := rec.Since
		out := &StageTrackerLiveHolder{
			Login: rec.Login, Role: rec.Role, Instance: rec.Instance,
			Kind: item.Kind, State: item.State,
			Source: stageTrackerLiveHolderPresenceSource,
		}
		if !since.IsZero() {
			out.Since = &since
		}
		return out
	}
	if h := stageTrackerLiveRosterHolderFor(status, repo, number); h != nil {
		return h
	}
	return nil
}

// stageTrackerLiveRosterHolderFor reads the live roster the left menu renders
// (status.ClankerAgents: relay sockets plus presence heartbeats) for the one
// item. It is the same display evidence, folded into one list, so a relay
// socket that has not heartbeated through the presence endpoint still names
// its holder. Terminal states are not holders.
func stageTrackerLiveRosterHolderFor(status *StatusPayload, repo string, number int) *StageTrackerLiveHolder {
	if status == nil || number <= 0 || strings.TrimSpace(repo) == "" {
		return nil
	}
	want := normalizeClankerLaneRepo(repo)
	for _, a := range status.ClankerAgents {
		if a.NotAuthorized {
			continue
		}
		for _, item := range a.Items {
			if item.Number != number || !laneRepoMatches(item.Repo, want) || onlyReads(item.Kind) {
				continue
			}
			if externalWorkerPresenceTerminalStates[strings.ToLower(strings.TrimSpace(item.State))] {
				continue
			}
			out := &StageTrackerLiveHolder{
				Login: a.Login, Role: a.Role, Instance: a.Instance,
				Kind: item.Kind, State: item.State,
				Source: stageTrackerLiveHolderRosterSource,
			}
			if at, err := time.Parse(time.RFC3339, nonEmpty(item.ClaimedAt, item.Since)); err == nil {
				out.Since = &at
			}
			return out
		}
	}
	return nil
}

// splitLaneClaimHolder splits the lane's "login#instance" holder into the
// login the row names and the worker instance the hover carries. A holder
// without an instance is the login itself.
func splitLaneClaimHolder(holder string) (login, instance string) {
	holder = strings.TrimSpace(holder)
	if holder == "" {
		return "", ""
	}
	if i := strings.Index(holder, "#"); i >= 0 {
		return strings.TrimSpace(holder[:i]), strings.TrimSpace(holder[i+1:])
	}
	return holder, ""
}

// stageTrackerApplyLiveHolderPresentation is the one presentation pass for
// the live-holder rule. It runs after the activity/remediation and reauthor
// passes (so their author-owned words cannot win) and before the human
// counts, so a held clanker-authored row is not counted as waiting on a
// person; a held human-authored row keeps its Needs-human count (the pass
// clears Adoption and Presence but not AuthorKind), which is the
// conservative direction — the ask stays visible.
//
// For every 070/072 PR with a live holder it:
//   - sets the chevron/caption state word to Remediating, naming the holder
//     (role and instance) in the detail/tooltip;
//   - names the holder, not the PR's author, as the row's stage actor and
//     claimant, so the chevron's face is the worker's
//     (stageTrackerApplyLiveHolderIdentity);
//   - clears the author-owned wait: presence, rework, deferral, decision
//     and adoption text;
//   - withdraws the takeover affordances (adoption, takeover, adoptable and
//     any adopt option in the decision park), so no "Adopt now" pill is
//     rendered while the item is being worked.
//
// A row with no live holder is left exactly as it was: the author-owned /
// waiting wording is the truthful one there.
func (s *Server) stageTrackerApplyLiveHolderPresentation(items []StageTrackerItem, status *StatusPayload, now time.Time) {
	for i := range items {
		it := &items[i]
		if it.Kind != "pr" || !stageTrackerLiveHolderStage(it.Stage) {
			continue
		}
		holder := s.stageTrackerLiveHolderOn(it.Repo, it.Number, status)
		if holder == nil {
			continue
		}
		it.LiveHolder = holder
		it.Caption = stageTrackerRemediatingWord
		it.Actor = holder.Login
		it.DisplayColumn = trackerNumberPRInProgress
		// The chevron's 070/072 detour reads code_activity.caption, so the
		// same one word drives it. The holder and its role/instance ride
		// the detail (the chevron's tooltip), never the state word.
		it.CodeActivity = &StageTrackerActivity{
			Head:       it.Head,
			State:      codeStateRemediating,
			Caption:    stageTrackerRemediatingWord,
			Detail:     stageTrackerLiveHolderDetail(holder),
			Actor:      holder.Login,
			Source:     stageTrackerLiveHolderActivitySource(holder),
			Since:      holder.Since,
			ObservedAt: timePtr(now),
			Active:     true,
		}
		stageTrackerApplyLiveHolderIdentity(it, holder)
		it.Remediation = nil
		it.Deferral = nil
		// The author-owned wait is over while the item is worked.
		it.Presence = nil
		it.Rework = nil
		it.WaitingOnYou = false
		it.WaitKind = ""
		// No takeover while a live worker holds it. Clearing the payload
		// facts is what makes the SPA's own predicates return false —
		// stageTrackerAdoptOffered reads item.adoption, and
		// stageTrackerTakeoverActions returns nothing without item.takeover
		// (both tracker-words.js) — so no second predicate is added here.
		it.Adoption = nil
		it.Takeover = nil
		it.Adoptable = false
		it.AdoptFenced = false
		it.AdoptionQueued = false
		it.DecisionNeeded = stageTrackerDecisionWithoutAdopt(it.DecisionNeeded)
	}
}

// stageTrackerLiveHolderWhySuffix follows the holder's name in the actor's
// why sentence: "@alice's scanner clanker is remediating it".
const stageTrackerLiveHolderWhySuffix = " is remediating it"

// stageTrackerApplyLiveHolderIdentity makes the two fields the chevron draws
// its face and holder name from describe the live holder instead of the PR's
// author (hivecommons/hive#25986: pluk PR 642, authored by one login and
// remediated by a scanner under another, wore the author's avatar on its
// Remediating chevron):
//
//   - stage_actor, the chevron's actor icon and "Next move" hover, becomes
//     the holder: kind clanker (a live holder is always a worker acting for
//     a contributor login), the holder's login, and a why that names it in
//     the words Name() uses;
//   - claimant, the " · @login's clanker" holder name after the chevron word,
//     becomes the holder too, but only when it is absent or is the
//     PR-author fallback (claimantSourceAuthor). A recorded claim (claim
//     ledger, claim comment, assignee, kick history) is somebody's real
//     claim and is never overwritten here.
//
// The ask outlives the face: a held row can still need a person (the pass
// clears Adoption and Presence but not AuthorKind, so NeedsHuman keeps its
// conservative reading), and stageTrackerHumanAttention reads the ask's
// owner and specific reason from a human stage_actor. When the actor being
// replaced is a person, it is stashed on the item (heldHumanActor) so the
// ask keeps its owner instead of degrading to an ownerless generic one
// while the chevron wears the worker.
//
// The row's author field is untouched, so the face beside the PR number
// stays the author's. A holder with no login names nobody: both fields are
// left as the earlier passes derived them. Runs before
// stageTrackerResolveLinkedPRs and stageTrackerResolveActors, so a nested
// PR sub-row and an issue riding its covering PR inherit the same identity.
func stageTrackerApplyLiveHolderIdentity(it *StageTrackerItem, holder *StageTrackerLiveHolder) {
	if it == nil || holder == nil {
		return
	}
	login := strings.TrimSpace(holder.Login)
	if login == "" {
		return
	}
	since := it.StageSince
	if holder.Since != nil && !holder.Since.IsZero() {
		since = holder.Since
	}
	// Stash the person the actor named before the holder takes the face:
	// human_attention keeps asking them by name (see the comment above).
	if it.StageActor != nil && it.StageActor.Kind == StageActorHuman {
		it.heldHumanActor = it.StageActor
	}
	it.StageActor = &StageTrackerActor{
		Kind:  StageActorClanker,
		Login: login,
		Since: since,
		Why:   holder.Name() + stageTrackerLiveHolderWhySuffix,
	}
	if it.Claimant == nil || it.Claimant.Source == claimantSourceAuthor {
		it.Claimant = &StageTrackerClaimant{
			Kind:   claimantKindClanker,
			Login:  login,
			Since:  since,
			Source: holder.Source,
		}
	}
}

// stageTrackerLiveHolderActivitySource keeps the activity's source in the
// tracker's existing vocabulary, extended with the evidence name, so the
// tooltip can say where the live holder was read from.
func stageTrackerLiveHolderActivitySource(h *StageTrackerLiveHolder) string {
	if h == nil {
		return "live-holder"
	}
	return "live-holder+" + h.Source
}

// stageTrackerLiveHolderDetail is the hover sentence: the one word plus the
// holder's identity, role, instance and evidence. It never repeats an
// author-owned or waiting phrasing.
func stageTrackerLiveHolderDetail(h *StageTrackerLiveHolder) string {
	if h == nil {
		return ""
	}
	parts := []string{"Live holder: " + h.Name()}
	if role := strings.TrimSpace(h.Role); role != "" {
		parts = append(parts, "role "+role)
	}
	if instance := strings.TrimSpace(h.Instance); instance != "" {
		parts = append(parts, "instance "+instance)
	}
	if h.Since != nil && !h.Since.IsZero() {
		parts = append(parts, "holding since "+h.Since.UTC().Format(time.RFC3339))
	}
	return strings.Join(parts, ", ") + " (evidence: " + h.Source + ")."
}

// stageTrackerDecisionWithoutAdopt drops the adopt / adopt-now options from
// a decision park while a live holder works the item: the rest of the
// decision (if any) stands, and the park disappears when adoption was its
// only question. This is presentation only; the decision endpoint is
// unchanged.
func stageTrackerDecisionWithoutAdopt(d *StageTrackerDecision) *StageTrackerDecision {
	if d == nil {
		return nil
	}
	kept := make([]StageTrackerDecisionOption, 0, len(d.Options))
	for _, opt := range d.Options {
		if opt.Action == decisionActionAdopt || opt.Action == decisionActionAdoptNow {
			continue
		}
		kept = append(kept, opt)
	}
	if len(kept) == len(d.Options) {
		return d
	}
	if len(kept) == 0 {
		return nil
	}
	out := *d
	out.Options = kept
	return &out
}

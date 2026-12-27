package automerge

import (
	"context"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A contributor's draft nobody moves is taken over like any other pull request
// its author left (hivecommons/hive#27329). The sweep gave a draft no stage,
// and adoption acts on stage 072 only, so a draft whose author's relay went
// away waited for good while the tracker showed a takeover deadline.
//
// When DraftAdoption is due the draft is staged at 072 under
// stagelabels.LaneReasonDraftIdle and goes through adoptContributorPR in the
// same pass, with every guard a non-draft has. Two things differ: the author
// is not nudged first (the draft was theirs to finish and nothing is asked for),
// and the draft is never adopted in place. The hive's copy opens as a draft
// too, because the work is unfinished and must not reach the merge lanes; the
// worker lane then offers it as the hive's own stale draft.

// draftTakeover reports whether the sweep stages this draft for adoption, and
// whether its author's relay is online. Once started on a head it holds until
// the head moves or the draft is marked ready: the hive's own label and
// comment move GitHub's update time and must not restart the clock.
func (c *Engine) draftTakeover(ctx context.Context, obs stageObservation, pass *stageengine.PRPassFacts, prev stagelabels.Record, policy StageLabelPolicy, now time.Time) (due, online bool) {
	if !obs.Draft || obs.Reason != approveUnholdReasonDraft || obs.Merged || obs.HeadSHA == "" {
		return false, false
	}
	if prev.DraftTakeoverHead != "" && prev.AdoptedBy > 0 {
		// The copy is open: the record stays until it is settled.
		return true, false
	}
	if !policy.Adoption || !policy.DraftTakeover || obs.AuthorKind != authorkind.Clanker || pass.AuthorIsApp || personAuthored(obs, policy) {
		return false, false
	}
	if pass.SentinelAlert || c.isHeld(obs.Labels) || adoptionBlocked(obs.Labels) != "" || hasLabelFold(obs.Labels, stageengine.NeedsHumanLabel) {
		return false, false
	}
	if prev.DraftTakeoverHead == obs.HeadSHA {
		return true, false
	}
	presence, hasPresence := c.contributorPresence(ctx, obs.Author, obs.Owner+"/"+obs.Repo)
	v := DraftAdoption(obs.HeadSHA, draftMovedAt(obs), policy.AdoptionClock(), now, presence, hasPresence)
	return v.Due, hasPresence && presence.Registered && presence.Online
}

// draftMovedAt is when the draft last moved. Zero, which starts no clock, when
// GitHub reported neither time.
func draftMovedAt(obs stageObservation) time.Time {
	if obs.UpdatedAt.After(obs.OpenedAt) {
		return obs.UpdatedAt
	}
	return obs.OpenedAt
}

package dashboard

import (
	"context"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// Base-only rework of a merge-train member waiting its turn
// (hivecommons/hive#26263).
//
// A pull request that is behind, or in conflict with a sibling that merged
// first, used to be offered as rework the moment it left the train: a worker
// rebased it, and the next sibling merge made the rebased head stale again.
// The train owns that repair — it updates or rebases a member when the
// member reaches the front — so every rework hand-out in this package (the
// role-work lanes' fix items, the author-owned rework rows) asks the train
// first and withholds the member with the merge_train reason instead of
// offering it. A member with a problem of its own (a failing check, reviewer
// changes requested) is still offered, and a conflicting pull request in no
// train is offered exactly as before.

// stageTrackerTrainWait reads a tracker row's standing as a merge-train
// member waiting its turn behind a front: a seat (merge_train, state
// queued-behind or admitted), or an ejection on this head for a conflict
// with the base (left_train, the engine's merge-train:ejected:conflicting
// token — the view only writes it for the row's current head). The front
// the train is rebasing does not wait, and neither does a row no train ever
// seated.
func stageTrackerTrainWait(it StageTrackerItem) (prstage.TrainWait, bool) {
	if it.MergeTrain != nil {
		switch it.MergeTrain.State {
		case MergeGateStateQueuedBehind, prstage.MergeTrainStateAdmitted:
			return prstage.TrainWait{Front: it.MergeTrain.Front, Position: it.MergeTrain.Position, Size: it.MergeTrain.Size}, true
		}
	}
	if it.LeftTrain != nil && it.LeftTrain.Reason == stageTrackerEjectionReasonPrefix+prstage.TrainEjectConflicting {
		return prstage.TrainWait{Ejected: true}, true
	}
	// Rows the decoration passes have not rewritten carry the raw lane
	// reason; a seated member's reason still encodes its slot.
	return prstage.WaitingTrainMember(it.Reason, it.Head, "", "")
}

// stageTrackerBaseOnlyRework reports whether a tracker row is parked for its
// base alone — behind or conflicting — with no failing check of its own: a
// base-only reason and a clean CI activity reading. Such a row's rework is
// the train's while it waits; a row with a red check or a reviewer's change
// request carries a different reason and is offered as today.
func stageTrackerBaseOnlyRework(it StageTrackerItem) bool {
	if !prstage.BaseOnlyReworkReason(it.Reason) {
		return false
	}
	if a := it.CIActivity; a != nil && (a.ChecksFailed > 0 || len(a.ChecksFailing) > 0) {
		return false
	}
	return true
}

// fixItemBaseOnlyRework reports whether a fix-queue item's cause is the
// pull request's base alone: a base-only signature (the nudge reason the
// item was enqueued under), no failing check and no reviewer change
// request. Items with their own problem stay in the lane.
func fixItemBaseOnlyRework(it fixqueue.Item) bool {
	return !it.HumanChangesRequested && it.Cause.Check == "" && prstage.BaseOnlyReworkReason(it.Cause.Signature)
}

// mergeTrainWithholdEnabled reads auto_merge.merge_train.withhold_rework
// (default on). A server without a config keeps the default.
func (s *Server) mergeTrainWithholdEnabled() bool {
	return s == nil || s.deps == nil || s.deps.Config == nil ||
		s.deps.Config.AutoMerge.MergeTrain.WithholdsRework()
}

// mergeTrainWithheldRow builds the lane's withheld row for a waiting
// merge-train member: the merge_train reason, the train's sentence as the
// one-scan phrase, and the ladder's filtered key and prose for the same
// refusal.
func mergeTrainWithheldRow(repo string, number int, title, url string, wait prstage.TrainWait) clankerRoleWorkWithheld {
	return clankerRoleWorkWithheld{
		Repo:     repo,
		Number:   number,
		Title:    title,
		URL:      url,
		Reason:   withheldReasonMergeTrain,
		Filtered: withheldFilteredKey(withheldReasonMergeTrain),
		Short:    wait.Sentence(),
		Detail:   withheldReasonLabel(withheldReasonMergeTrain),
	}
}

// clankerLaneTrackerRows indexes the memoised stage-tracker rows by the lane
// item key (authorOwnedLaneItemKey), for the fix lane's per-item lookups.
// A tracker the server cannot read offers nothing: an empty index keeps
// today's behaviour rather than guessing.
func (s *Server) clankerLaneTrackerRows(ctx context.Context) map[string]StageTrackerItem {
	rows := map[string]StageTrackerItem{}
	if s == nil {
		return rows
	}
	items, ok := s.contributeTrackerItems(ctx)
	if !ok {
		return rows
	}
	for _, it := range items {
		if it.Kind != "pr" {
			continue
		}
		rows[authorOwnedLaneItemKey(s.canonicalLaneRepo(it.Repo), it.Number)] = it
	}
	return rows
}

// stageTrackerRowOverlapsOpenPR reports whether a tracker row's pull request
// shares its files with a pull request already in flight: a merge-train seat
// or the overlap hint (a row short of the merge queue whose files overlap
// another open pull request's). The lane demotes such rework below
// independent work in its offer order (hivecommons/hive#26263, rule 3): a
// worker handed it would edit the files of a pull request the train is
// already carrying.
func stageTrackerRowOverlapsOpenPR(it StageTrackerItem) bool {
	return it.Overlap != nil || it.MergeTrain != nil
}

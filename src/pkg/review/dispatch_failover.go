package review

// ReleaseUndelivered removes the pending rows belonging to review and fix
// kicks a provider gate withheld before native delivery. Other planned rows
// stay pending without becoming confirmed: the native dispatch pass may still
// deliver them, and its usual ConfirmDelivered persist remains authoritative.
//
// The reviewer and CI-maintainer role-work lanes read the persisted dispatch
// state. Releasing the withheld rows before offering the work lets those lanes
// take it immediately instead of waiting for the native pending TTL while a
// provider outage makes no native verdict possible
// (hivecommons/hive#29504).
func ReleaseUndelivered(state DispatchState, withheld []DispatchKick) DispatchState {
	droppedReviews := map[string]bool{}
	droppedFixes := map[string]bool{}
	for _, k := range withheld {
		if k.Kind == "review" {
			for _, perspective := range kickPerspectives(k) {
				one := k
				one.Perspective = perspective
				droppedReviews[dispatchKickKey(one)] = true
			}
			continue
		}
		if k.Kind == "fix" {
			droppedFixes[dispatchKickKey(k)] = true
		}
	}
	pending := make([]PendingReview, 0, len(state.Pending))
	for _, row := range state.Pending {
		k := DispatchKick{Kind: "review", Agent: row.Agent, Repo: row.Repo, Number: row.Number, HeadSHA: row.HeadSHA, Perspective: row.Perspective}
		if !droppedReviews[dispatchKickKey(k)] {
			pending = append(pending, row)
		}
	}
	state.Pending = pending
	fixes := make([]PendingFix, 0, len(state.Fixes))
	for _, row := range state.Fixes {
		k := DispatchKick{Kind: "fix", Agent: row.Agent, Repo: row.Repo, Number: row.Number, HeadSHA: row.HeadSHA}
		if !droppedFixes[dispatchKickKey(k)] {
			fixes = append(fixes, row)
		}
	}
	state.Fixes = fixes
	return state
}

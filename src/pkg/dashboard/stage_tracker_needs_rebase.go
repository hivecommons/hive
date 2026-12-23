package dashboard

import (
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/github"
)

// The "needs rebase" pill is true or absent (hivecommons/hive#26485).
//
// Prow's needs-rebase plugin puts the label on and takes it off; the hive
// writes neither. The label can therefore outlive the conflict on the row's
// copy of the pull request, while GitHub's merge state, read for the head it
// is served with, already says the branch merges.

// mergeableStateBehind is GitHub's merge state for a branch its base has
// moved past where the base requires branches to be up to date.
const mergeableStateBehind = "behind"

// stageTrackerNeedsRebaseLabelStale reports a needs-rebase label GitHub's
// merge state for the current head contradicts. While GitHub has no answer
// (it recomputes every open PR after each merge to the base) the label is the
// only evidence and stands, the rule prConflictsWithBase applies.
func stageTrackerNeedsRebaseLabelStale(pr github.PullRequest) bool {
	return labelSet(pr.Labels)[modNeedsRebase] && !prConflictsWithBase(pr) &&
		!strings.EqualFold(strings.TrimSpace(pr.MergeableState), mergeableStateBehind)
}

// stageTrackerLiveLabels is the label set the row's pills are derived from:
// pr's labels without a stale needs-rebase, and whether one was left out.
func stageTrackerLiveLabels(pr github.PullRequest) (labels []string, rebaseStale bool) {
	if !stageTrackerNeedsRebaseLabelStale(pr) {
		return pr.Labels, false
	}
	return slices.DeleteFunc(slices.Clone(pr.Labels), func(l string) bool {
		return strings.EqualFold(strings.TrimSpace(l), modNeedsRebase)
	}), true
}

// stageTrackerRebaseLabelOutdated reports a row whose needs-rebase label was
// found stale. A merge-train member lists the label as stale too, but because
// the train is repairing a real conflict, so it does not count here.
func stageTrackerRebaseLabelOutdated(it StageTrackerItem) bool {
	return it.MergeTrain == nil && slices.Contains(it.StaleLabels, modNeedsRebase)
}

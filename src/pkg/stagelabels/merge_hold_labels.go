package stagelabels

import (
	"slices"
	"strings"
)

// This file is the single owner of the merge-hold label vocabulary
// (hivecommons/hive#28607). Callers asking "does this label stop a merge?"
// use these helpers instead of re-spelling the label names.

// MergeHoldLabels are the person-placed hold spellings: a pull request or
// issue carrying one is parked until the label is removed. They are matched
// as substrings by the GitHub client. This is the set behind
// github.HasHoldLabel; it is distinct from DecisionHoldLabels, which gates
// human hand-off routing.
var MergeHoldLabels = []string{"hold", "on-hold", "hold/review"}

// DoNotMergeLabel is the prow-style never-merge label. Its `do-not-merge/<why>`
// children carry the same meaning.
const DoNotMergeLabel = "do-not-merge"

// IsDoNotMerge reports `do-not-merge` and every `do-not-merge/<why>`,
// case-insensitively and ignoring surrounding space.
func IsDoNotMerge(label string) bool {
	l := strings.ToLower(strings.TrimSpace(label))
	return l == DoNotMergeLabel || strings.HasPrefix(l, DoNotMergeLabel+"/")
}

// ApprovalLabels are the prow-style approval labels: one of them queues or
// admits a merge. contributortrust's protected labels read the same list.
var ApprovalLabels = []string{"lgtm", "approved", "approve"}

// HumanMergePathLabel marks a pull request only a person merges.
const HumanMergePathLabel = "needs-owner-merge"

// HiveHoldLabelPrefix is the prefix of the per-hive dashboard hold label.
const HiveHoldLabelPrefix = "hive-pause/"

// IsMergeControl reports whether label admits, blocks or steers a merge: an
// approval, a hold, the do-not-merge family, a human gate or the merge method.
// It is fixed: no workflow can declare its way past it, so the workflow
// compiler and the follow-up executor both refuse these labels
// (hivecommons/hive#29564). Matching is case-insensitive and ignores
// surrounding space, as GitHub treats label names.
func IsMergeControl(label string) bool {
	l := strings.ToLower(strings.TrimSpace(label))
	switch l {
	case parkQuestionLabel, HumanMergePathLabel, MergeCommitLabel:
		return true
	}
	return IsDoNotMerge(l) ||
		strings.HasPrefix(l, HiveHoldLabelPrefix) ||
		slices.Contains(ApprovalLabels, l) ||
		slices.Contains(MergeHoldLabels, l) ||
		len(Holds([]string{l})) > 0
}

package stagelabels

import "strings"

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

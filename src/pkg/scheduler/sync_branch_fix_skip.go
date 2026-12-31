package scheduler

import "github.com/hivecommons/hive/pkg/github"

// withoutForwardMergeRows returns the red-PR rows whose head branch (as
// headRef reads it) is not a forward-merge sync branch: sync/v5-to-v6, a
// namespaced scanner/sync-v5-to-v6-9919, topup/v6-into-v7-…. Such a branch is
// carried by its workflow and a maintainer, not the fix lane: an agent
// "repairing" one signed off other people's commits (hivecommons/hive#29094).
// Every fix-lane path (the shared CI_FAILING queue, the FIX-BEFORE-NEW block
// and the webhook CI-failure kick) drops these rows before anything else
// about a row is considered, and all of them use the canonical classifier
// github.IsForwardMergeHead, so every lane gate agrees on what a
// forward-merge branch is.
//
// The FIX-BEFORE-NEW block also leaves out a held PR a person opened. The
// #7438 exception routes the hive's own held PRs back for repair (the hold is
// the level gate's merge checkpoint), but a person's held PR is the person's:
// 'hold' keeps the fix lane off it (hivecommons/hive#29094).
//
// The result is a new slice: callers compact the input in place while they
// range over the result.
func withoutForwardMergeRows[T any](rows []T, headRef func(T) string) []T {
	out := make([]T, 0, len(rows))
	for _, r := range rows {
		if !github.IsForwardMergeHead(headRef(r)) {
			out = append(out, r)
		}
	}
	return out
}

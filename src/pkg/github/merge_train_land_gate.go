package github

import (
	"context"
	"errors"
)

// MergeTrainLastCheckFunc is the merge train's last tested-tree check, asked
// by MergePRVia as the last thing before its merge call on a repository
// opted into auto_merge.merge_train.stack (hivecommons/hive#26341): it
// returns nil when the exact tree the base will have afterwards has passed
// the repository's listed checks, and an error refusing the merge otherwise.
// The hive installs the auto-merge engine's adapter (automerge.Engine's
// MergeTrainLastCheck) so a merge that lands outside the engine's own effect
// path — the hive-merge relay, the dashboard's merge-now — is held to the
// same invariant the sweep's executeMergeEffect enforces. A read that cannot
// be made is an error too: the merge fails closed.
type MergeTrainLastCheckFunc func(ctx context.Context, repo string, number int, head, method, auditPath string) error

// MergeTrainLandedFunc tells the merge train that a merge which passed the
// last check landed repo#number, so the stack records the base now has the
// tested tree instead of voiding itself on the next pass. The engine's own
// effect path (executeMergeEffect) records it itself; this hook is the same
// word from every other MergePRVia caller.
type MergeTrainLandedFunc func(ctx context.Context, repo string, number int)

// MergeTrainStackRefusal is the merge train's last check refusing a merge:
// Reason is the stack's own lane reason (the base-refresh:stack: wire form
// the stage tracker and the sweep log use), naming what moved — the base
// tree, the head, the merge method, the checks or GitHub's own test merge.
// It wraps the wait the sweep records for the same answer, so the relay can
// park the request on it rather than count a failed attempt.
type MergeTrainStackRefusal struct {
	Reason string
}

func (e *MergeTrainStackRefusal) Error() string { return e.Reason }

// mergeTrainStackRefusal reads the stack's refusal out of an error chain
// from a merge, reporting the reason and whether it is one.
func mergeTrainStackRefusal(err error) (string, bool) {
	var refused *MergeTrainStackRefusal
	if errors.As(err, &refused) {
		return refused.Reason, true
	}
	return "", false
}

// SetMergeTrainLandGate installs the merge train's last tested-tree check and
// landed note for MergePRVia to ask. Call it before StartMergeRequestWatcher,
// like SetMergeRequestPolicyGate; a nil check (with or without a nil landed
// note) restores the ungated behaviour every repository that did not opt into
// auto_merge.merge_train.stack has anyway.
func (c *Client) SetMergeTrainLandGate(lastCheck MergeTrainLastCheckFunc, landed MergeTrainLandedFunc) {
	if c == nil {
		return
	}
	c.mergeTrainLastCheck = lastCheck
	c.mergeTrainLanded = landed
}

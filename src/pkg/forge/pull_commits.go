package forge

import (
	"context"
)

// PullCommit is one commit of a change request as a caller reading commit
// trailers (the DCO derivation, for the queue pass in pkg/forgesweep) sees
// it: the full commit message and how many parents the commit has.
type PullCommit struct {
	// Message is the commit's full message, trailers included.
	Message string
	// Parents is the number of parents the commit has. More than one is a
	// merge commit, which every DCO check skips, as the DCO App and Prow's
	// plugin do.
	Parents int
}

// PullCommitReader is the OPTIONAL seam a caller uses to read a change
// request's commits. It is kept off SweepAPI because only the Forgejo
// adapter implements it today; a caller that needs it type-asserts and
// refuses cleanly when absent, the way the optional Merger and
// CommitStatusReader seams are used.
type PullCommitReader interface {
	// PullCommits returns the commits of the change request numbered
	// `number` in `repo`, oldest first.
	PullCommits(ctx context.Context, repo string, number int) ([]PullCommit, error)
}

var _ PullCommitReader = (*forgejoForge)(nil)

package automerge

import (
	"context"
	"errors"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

// destinationGuardError distinguishes local lease failures from the initial PR read.
type destinationGuardError struct{ err error }

func (e *destinationGuardError) Error() string { return e.err.Error() }
func (e *destinationGuardError) Unwrap() error { return e.err }

func (c *Engine) acquireDestinationMerge(ctx context.Context, owner, repo string, number int) (context.Context, func(), error) {
	pr, _, err := c.gh.PullRequests.Get(hgithub.WithRESTCaller(ctx, "hive:destination_merge"), owner, repo, number)
	if err != nil {
		return ctx, nil, err
	}
	guarded, unlock, err := hgithub.AcquireDestinationMerge(ctx, destinationDirectory(c), owner+"/"+repo, pr.GetBase().GetRef())
	if errors.Is(err, hgithub.ErrDestinationMergeBusy) && (guardWaitAllowed(ctx) || c.ownsBasePreparation(owner, repo, pr.GetBase().GetRef(), number)) {
		// Every PR that needs a refresh queues behind this one, so its turn
		// is not thrown away because another lane is evaluating a PR on the
		// same destination this instant (hivecommons/hive#26044).
		guarded, unlock, err = c.waitDestinationMergeForOwner(ctx, owner, repo, pr.GetBase().GetRef(), number)
	} else if errors.Is(err, hgithub.ErrDestinationMergeBusy) && c.trainPRFrontBuilds(ctx, owner, repo, pr.GetBase().GetRef(), number) {
		// Only the front builds the train pull request, so a front that loses
		// this instant costs the whole batch the pass (hivecommons/hive#28301).
		guarded, unlock, err = c.waitDestinationMergeForTrain(ctx, owner, repo, pr.GetBase().GetRef(), number)
	} else if errors.Is(err, hgithub.ErrDestinationMergeBusy) {
		// Only the destination's name crosses this wait. Every caller reads
		// the pull request again under the guard before it admits anything.
		guarded, unlock, err = c.waitDestinationMergeForLane(ctx, owner, repo, pr.GetBase().GetRef())
	}
	if err != nil {
		return guarded, nil, &destinationGuardError{err}
	}
	return guarded, unlock, nil
}

func (c *Engine) guardedPR(ctx context.Context, owner, repo string, number int) (*gh.PullRequest, context.Context, func(), error) {
	guarded, unlock, err := c.acquireDestinationMerge(ctx, owner, repo, number)
	if err != nil {
		return nil, ctx, nil, err
	}
	pr, _, err := c.gh.PullRequests.Get(hgithub.WithRESTCaller(guarded, "hive:automerge_sweep"), owner, repo, number)
	if err != nil {
		unlock()
		return nil, ctx, nil, err
	}
	// Reacquiring a different destination would let a retargeted PR escape
	// the guard. Verify the fresh destination against the held lease instead.
	if !hgithub.DestinationMergeHeld(guarded, destinationDirectory(c), owner+"/"+repo, pr.GetBase().GetRef()) {
		unlock()
		return nil, ctx, nil, &destinationGuardError{errors.New("merge destination changed while acquiring guard")}
	}
	return pr, guarded, unlock, nil
}

func destinationDirectory(c *Engine) string {
	return hgithub.DestinationMergeDirectoryForPreparation(c.preparationStore().dir)
}

func DefaultDestinationMergeDirectory() string {
	return hgithub.DestinationMergeDirectoryForPreparation(sharedBasePreparation.dir)
}

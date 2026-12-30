package github

import (
	"context"
	"errors"
	"fmt"

	"github.com/hivecommons/hive/pkg/writeback"
)

// RerunSkippedNoFailedRuns is the Skipped reason of a re-run that found no
// failed GitHub Actions run on the head: the red is external CI (or was
// already re-run by hand), so rerun-failed-jobs has nothing to ask for. The
// /retest fallback for that case is PostTransientRetestComment
// (hivecommons/hive#24307).
const RerunSkippedNoFailedRuns = "no-failed-runs"

// RerunSkippedRequestRetry is the Skipped reason of an unsettled re-run: GitHub
// refuses it to the App, and asking the repository's workflow for it failed
// this time (errCIRerunRequestRetry). A later pass asks again.
const RerunSkippedRequestRetry = "rerun-request-retry"

// TransientCIRerunOutcome is what RerunTransientCIFailures did for one PR.
type TransientCIRerunOutcome struct {
	// Settled means the head's one transient re-run is spent: jobs were
	// re-run, the write-back gate or GitHub refused, or nothing failed is
	// left to re-run. Unsettled (with an error) means a later pass may retry.
	Settled bool
	// RunIDs are the workflow runs whose failed jobs GitHub accepted for a
	// re-run, or that were asked for (Requested).
	RunIDs []int64
	// Requested means at least one of RunIDs was only asked of the
	// repository's own workflow (ci_rerun_request.go): the head's re-run is
	// not spent until the run starts, and a later pass asks again.
	Requested bool
	// Skipped names why nothing was re-run ("" when RunIDs is non-empty):
	// a write-back gate reason, "rerun-forbidden", "no-failed-runs", or
	// RerunSkippedRequestRetry on an unsettled outcome.
	Skipped string
}

// RerunTransientCIFailures re-runs the failed jobs of every failed workflow
// run on pr's head, for a red PR an agent triaged as transient
// (PullRequest.TransientCITriaged). It is the deterministic repair the fix
// loop uses instead of kicking a fixer that can only comment, or pushing a
// "retrigger CI" commit that re-arms fences and can dismiss approvals
// (projectbluefin/common#1647). It never pushes. The re-run is an
// unsolicited write, so it consults the write-back gate (KindCIRerun) first;
// a hive-authored PR passes unless the repository is paused, off or
// issues-only, and a trusted dependency-bot PR (cmd/hive
// dependency_bot_transient_rerun.go) is not the hive's own item, so it needs
// the kind's level and opt-in label like any other. Once any re-run call reached GitHub the attempt is settled
// whatever came back, so a head gets at most one round of re-run calls. Two
// outcomes of asking the repository's workflow are the exception: a request
// that failed is unsettled, and one that was sent is Requested. Both are
// repeated a bounded number of times (ciRerunRequestMaxAsks), and only then is
// the outcome "rerun-forbidden".
func (c *Client) RerunTransientCIFailures(ctx context.Context, pr PullRequest) (TransientCIRerunOutcome, error) {
	if c == nil || c.client == nil {
		return TransientCIRerunOutcome{}, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(pr.Repo)
	repo := owner + "/" + name
	if _, carried := c.CarriedIn(repo, pr.Number, pr.HeadSHA); carried {
		// A carried PR gates nothing on its own: its stack PR's CI is what
		// lands it (hivecommons/hive#22615). Unsettled, so the head's one
		// re-run is still owed if the stack closes without merging.
		return TransientCIRerunOutcome{Skipped: RerunSkippedCarried}, nil
	}
	preview := fmt.Sprintf("re-run the failed jobs on %s#%d at %s (transient CI triage)", repo, pr.Number, shortSHA(pr.HeadSHA))
	if d := c.WritebackAllowed(repo, c.WritebackItemForPR(pr), writeback.KindCIRerun, preview); !d.Allowed {
		return TransientCIRerunOutcome{Settled: true, Skipped: d.Reason}, nil
	}
	if c.noWayToRerun(ctx, owner, name) {
		return TransientCIRerunOutcome{Settled: true, Skipped: "rerun-forbidden"}, nil
	}
	ctx = WithRESTCaller(ctx, "hive:transient_ci_rerun")
	runs, err := c.latestFailedWorkflowRuns(ctx, owner, name, pr.HeadSHA)
	if err != nil {
		return TransientCIRerunOutcome{}, err
	}
	if len(runs) == 0 {
		// Failed on a check no Actions run backs (an external CI), or it was
		// already re-run by hand: nothing the hive can re-run.
		return TransientCIRerunOutcome{Settled: true, Skipped: RerunSkippedNoFailedRuns}, nil
	}
	if saturated, queued := c.rerunQueueSaturated(ctx, owner, name); saturated {
		// Unsettled: a later pass re-runs once the queue drains.
		c.logger.Info("transient CI rerun deferred: runner queue saturated", "repo", repo, "pr", pr.Number, "queued", queued)
		return TransientCIRerunOutcome{Skipped: RerunSkippedQueueSaturated}, nil
	}
	out := TransientCIRerunOutcome{Settled: true}
	retry := false
	for _, run := range runs {
		requested, err := c.rerunOrRequestReport(ctx, owner, name, pr.Number, run, func() error {
			_, err := c.client.Actions.RerunFailedJobsByID(ctx, owner, name, run.GetID()) // writeback:gated — WritebackAllowed(KindCIRerun) consulted above
			return err
		})
		if err != nil {
			if errors.Is(err, errCIRerunRequestRetry) {
				retry = true
				c.logger.Info("transient CI rerun: request to the repository's workflow failed; asked again on a later pass", "repo", repo, "pr", pr.Number, "run", run.GetID(), "error", err)
				continue
			}
			if isWriteForbiddenError(err) {
				if c.markSharedCIRerunForbidden(repo) {
					c.logger.Warn("transient CI rerun forbidden: the App installation lacks Actions write permission for rerun-failed-jobs", "repo", repo, "pr", pr.Number, "run", run.GetID(), "error", err)
				}
				out.Skipped = "rerun-forbidden"
				break
			}
			c.logger.Warn("transient CI rerun failed", "repo", repo, "pr", pr.Number, "run", run.GetID(), "error", err)
			continue
		}
		out.RunIDs = append(out.RunIDs, run.GetID())
		out.Requested = out.Requested || requested
	}
	if len(out.RunIDs) > 0 {
		out.Skipped = ""
	} else if retry && out.Skipped == "" {
		return TransientCIRerunOutcome{Skipped: RerunSkippedRequestRetry}, nil
	} else if out.Skipped == "" {
		out.Skipped = "rerun-failed"
	}
	return out, nil
}

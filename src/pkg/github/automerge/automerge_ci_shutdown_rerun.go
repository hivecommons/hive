package automerge

import (
	"context"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// Runner-shutdown CI re-run at the nudge (hivecommons/hive#22622).
//
// The stage-072 contributor nudge used to be the only answer to a red PR,
// so a run a runner shutdown or a cancel cut off arrived as an ordinary
// failing check and the dispatched fix task invited an empty
// "ci: re-run after runner shutdown" commit: a new head that discards the
// run's cache and starts every workflow from scratch, on a PR that may
// gate nothing, competing for the very runners that are short. This file
// intercepts that path: when every red run on the head was cancelled, the
// hub re-runs the failed jobs through the Actions API itself and the
// contributor is never interrupted. A head whose every failing check the
// hive's own scanner triaged as transient (a step timeout concludes
// `failure`, not `cancelled`) is re-run the same way, once per head
// (hivecommons/hive#22886).
//
// The re-run lives in the hub's GitHub client on purpose. A relay's task
// token deliberately has no Actions write (no contributor tier grants
// actions:write, and the gh wrapper refuses gh run rerun at every mode),
// so the hub performs it through the same writeback-gated Actions surface
// the shared-CI and transient re-runs already use.

// ciShutdownRerunTransport is the optional transport hook that answers a
// runner-shutdown CI failure by re-running the failed jobs through the
// Actions API instead of a retrigger commit
// (hgithub.Client.RerunShutDownCIHead, ci_shutdown_rerun.go,
// hivecommons/hive#22622).
type ciShutdownRerunTransport interface {
	RerunShutDownCIHead(ctx context.Context, repo string, number int, headSHA, author string) (hgithub.CIShutdownRerunOutcome, error)
}

// transientCIRerunTransport is the optional transport hook that answers a
// head the hive triaged as transient (every failing check covered by a
// `hive-ci-transient` marker) the same way, whatever the runs' conclusion
// (hgithub.Client.RerunTransientCIHead, hivecommons/hive#22886).
type transientCIRerunTransport interface {
	RerunTransientCIHead(ctx context.Context, repo string, number int, headSHA, author string) (hgithub.CIShutdownRerunOutcome, error)
}

// suppressNudgeWithCIRerun decides whether the stage-072 nudge for one
// observation should be replaced by a failed-jobs re-run through the
// Actions API. transient says the hive's own triage covers every failing
// check on the head (StageLabelPolicy.TransientCITriaged): a step timeout
// concludes `failure`, so without it the head is re-run only when every
// red run was cancelled. Suppression holds while a re-run reached GitHub
// or one is still in flight, or while the re-run is deferred by a
// saturated runner queue; once the per-head budget is spent, a real
// failure is among the red runs, or the write-back gate refused, the
// normal nudge proceeds - the fix task's prompt carries the matching
// instruction to never answer infrastructure noise with an empty commit.
func (c *Engine) suppressNudgeWithCIRerun(ctx context.Context, obs stageObservation, transient bool) bool {
	if c == nil || c.transport == nil {
		return false
	}
	if obs.HeadSHA == "" || obs.Owner == "" || obs.Repo == "" || obs.Number <= 0 {
		return false
	}
	shutdownHook, hasShutdown := c.transport.(ciShutdownRerunTransport)
	transientHook, hasTransient := c.transport.(transientCIRerunTransport)
	var rerun func(context.Context, string, int, string, string) (hgithub.CIShutdownRerunOutcome, error)
	cause := "runner shutdown"
	switch {
	case transient && hasTransient:
		rerun, cause = transientHook.RerunTransientCIHead, "transient CI triage"
	case hasShutdown:
		rerun = shutdownHook.RerunShutDownCIHead
	default:
		return false
	}
	outcome, err := rerun(ctx, obs.Owner+"/"+obs.Repo, obs.Number, obs.HeadSHA, obs.Author)
	if err != nil {
		c.warn("stage labels: failed-jobs re-run for an infrastructure CI failure could not be attempted; the contributor nudge proceeds",
			"repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "cause", cause, "error", err)
		return false
	}
	if outcome.Rerun {
		c.info("stage labels: contributor nudge replaced by a failed-jobs re-run ("+cause+")",
			"repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA)
		return true
	}
	if outcome.Waiting {
		c.info("stage labels: contributor nudge waits on the in-flight failed-jobs re-run",
			"repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "cause", cause)
		return true
	}
	if outcome.Skipped == hgithub.CIShutdownRerunSkippedQueueSaturated {
		// The re-run is deferred, not refused: the head keeps its budget and
		// is re-run once the queue drains. A fix task here would invite the
		// retrigger commit #22622 removed, and a new head's full CI run adds
		// more load to the saturated queue than a failed-jobs re-run.
		c.info("stage labels: contributor nudge held while the runner queue is saturated",
			"repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "cause", cause)
		return true
	}
	if outcome.Skipped != "" {
		c.debug("stage labels: failed-jobs re-run not taken, the contributor nudge proceeds",
			"repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "cause", cause, "skipped", outcome.Skipped)
	}
	return false
}

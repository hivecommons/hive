package automerge

// Cancelled-required-check re-run for an otherwise-ready PR.
//
// A required check whose workflow GitHub concluded `cancelled` (or `stale`)
// carries no verdict: nobody failed, and nobody is going to push a fix. The
// stage engine used to read it as an ordinary red and send the PR to a
// fixer, where hivecommons/forager#145 — fully reviewed and approved — sat
// for hours on a cancelled `Accessibility gate (WebKitGTK)` job because
// nothing re-runs a cancelled job. This path answers that red with a
// re-run through the Actions API and records the wait as
// `check-cancelled:rerun`, which classifies as CI pending: the PR stays at
// 060 reviewed (progressing) instead of 07x (waiting on a person or agent).
//
// The re-run is narrow on purpose. It runs only for an approved, otherwise
// ready PR; only when the transport confirms every red run on the head
// concluded `cancelled`/`stale` (a `failure` needs a fixer, and is never
// re-run); never for a human-held or human-parked PR; and at most once per
// head in the transport's per-head ledger.

import (
	"context"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// cancelledCheckRerunTransport is the optional transport hook that answers a
// cancelled required check by re-running the affected workflows
// (hgithub.Client.RerunCancelledCheckHead, ci_shutdown_rerun.go).
type cancelledCheckRerunTransport interface {
	RerunCancelledCheckHead(ctx context.Context, repo string, number int, headSHA, author string) (hgithub.CIShutdownRerunOutcome, error)
}

// humanParkLabels are the labels that park a PR for a person without being
// hold-class: the relay's `needs-human` hand-off marker and the depends-on
// `blocked` marker. A parked PR is a person's: the cancelled-check re-run
// never touches it. The hold family itself is not listed here — it comes
// from the sweep's own hold predicate and the stage modifiers below, so
// this path grows with the configured hold set instead of a private copy.
var humanParkLabels = []string{"needs-human", "blocked"}

// sameStageRef reports whether two observations describe the same item.
func sameStageRef(a, b stageObservation) bool {
	return a.Owner == b.Owner && a.Repo == b.Repo && a.Number == b.Number
}

// humanHeld reports whether labels park the PR for a person: a configured
// hold (the sweep's single hold predicate, c.isHeld — the generic hold
// substrings plus the hive-scoped `hive-pause/<id>` and the operator's
// extras), a stage modifier from the stagelabels hold family (`hold`,
// `do-not-merge/*`, `needs-decision`, `ready-for-review`,
// `decision-needed`), or one of the non-hold park markers above.
func (c *Engine) humanHeld(labels []string) bool {
	if c.isHeld(labels) || len(stagelabels.Holds(labels)) > 0 {
		return true
	}
	for _, park := range humanParkLabels {
		if hasLabelFold(labels, park) {
			return true
		}
	}
	return false
}

// rerunCancelledRequiredCheck decides whether this pass's red CI is a
// cancelled required check on a PR that is otherwise ready, and if so asks
// the transport for the re-run. It records the wait in obs.Reason as
// `check-cancelled:rerun` and reports whether it did.
func (c *Engine) rerunCancelledRequiredCheck(ctx context.Context, obs *stageObservation, verdict stageVerdict) bool {
	if c == nil || c.transport == nil || obs == nil || verdict.Terminal || verdict.Human {
		return false
	}
	hook, ok := c.transport.(cancelledCheckRerunTransport)
	if !ok {
		return false
	}
	if obs.Err || obs.Owner == "" || obs.Repo == "" || obs.Number <= 0 || obs.HeadSHA == "" {
		return false
	}
	// Only an otherwise-ready PR: the reviewer approved this head, no person
	// asked for changes on it, and it is not already parked for a person.
	if !obs.Detail.VerdictKnown || !obs.Detail.Verdict.Approved {
		return false
	}
	if obs.Detail.HumanChangeRequestHead == obs.HeadSHA {
		return false
	}
	if obs.Hold != nil || c.humanHeld(obs.Labels) || stagelabels.Current(obs.Labels) == stagelabels.NeedsDecision {
		return false
	}
	// Only a red CI reason. Pending is already progressing, and the
	// transport refuses a head with any non-cancelled red run.
	if classifyCIReason(obs.Reason) != ciReasonRed {
		return false
	}
	out, err := hook.RerunCancelledCheckHead(ctx, obs.Owner+"/"+obs.Repo, obs.Number, obs.HeadSHA, obs.Author)
	if err != nil {
		c.warn("stage labels: cancelled-check re-run could not be attempted; the PR keeps its repair stage",
			"repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "error", err)
		return false
	}
	if !out.Rerun && !out.Waiting {
		c.debug("stage labels: cancelled-check re-run not taken",
			"repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "skipped", out.Skipped)
		return false
	}
	obs.Reason = stageengine.StageReasonCheckCancelledRerun
	obs.LaneReason = obs.Reason
	c.info("stage labels: cancelled required check re-run; the PR waits at review instead of a fixer",
		"repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "rerun", out.Rerun, "waiting", out.Waiting)
	return true
}

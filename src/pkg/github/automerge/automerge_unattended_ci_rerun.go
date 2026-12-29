package automerge

// Bounded CI re-runs for heads nobody will push to, and required checks that
// never report (hivecommons/hive#26368, hivecommons/hive#26370,
// hivecommons/hive#26444).
//
// The stage pass already re-runs a cancelled required check on an approved
// head (automerge_cancelled_check_rerun.go). These waits were left to a
// person who was never told:
//
//   - A worker looked at a red head and reported that nothing needs to
//     change. Its finding hid the pull request from the fix lanes, and the
//     re-run it recommended was nobody's job.
//   - An optional check timed out. The merge gate holds on it
//     (auto_merge.ci_awareness.block_on_failed_runs) and nothing re-ran it.
//   - An optional run ended `failure` only because GitHub never gave its jobs
//     a runner. The merge gate holds on it like on a real failure.
//   - A required check name no job produces, for example after a matrix rename.
//     The head read "required check missing" forever, as if CI were slow.
//   - Another bot's pull request (a dependency bump, a workflow's deploy pin)
//     went red. The hive pushes nothing to it and the bot does not read its
//     CI, so a transient failure stood until the bot's next run
//     (hivecommons/hive#27329). A head still red after its re-runs waits for
//     that run, as before; it is not parked for a person here.
//
//   - Every red run on a head ended without a verdict (timed out, stale, or
//     cancelled with nobody having chosen to cancel it) and none failed.
//     Nothing on it is a worker's or the author's to fix, so the only step
//     there is, the re-run, is the hive's (auto_merge.ci_rerun.before_asking).
//
// All but the missing check are re-run at most auto_merge.ci_rerun.max_per_head
// times. The first, a worker's own request, is on unless
// auto_merge.ci_rerun.enabled is false (hivecommons/hive#27632), and so is the
// last, and the optional check that timed out, unless
// auto_merge.ci_rerun.before_asking is false too; the others only where enabled
// is set, and they are off by default. A
// cancelled run is re-run for an optional run GitHub says hit a job's time
// limit, and, for a no-change report and a cut-off head, when a job of it ran
// and no annotation names who cancelled it; never for a bot's pull request.
// A person's cancel stands: a head such cancelled runs hold back is
// parked with them named.
// While a re-run is going the pull request reads as CI pending. Once the
// budget is spent, or where GitHub refuses the re-run, it is parked at 085
// with the reason; a refused never-got-a-runner re-run instead leaves the row
// the failed optional run it was, since a refusal can be answered before the
// read and a real failure must not be parked as a missing permission. An unfinished optional run keeps blocking the merge
// throughout: it is not known to have passed. Nothing here pushes a commit or
// updates a branch, because a new head voids the approvals on the old one.

import (
	"context"
	"fmt"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/cistatus"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// CIRerunPolicy is the live auto_merge.ci_rerun policy. The zero value is off:
// an engine built without cmd/hive's wiring re-runs nothing.
type CIRerunPolicy struct {
	// Enabled turns every re-run here on.
	Enabled bool
	// NoChange turns on the one re-run a worker asked for: the red runs on a
	// head it reported as needing no change. It is on where the operator did
	// not switch the re-runs off (config.CIRerunConfig.NoChangeIsEnabled), so
	// such a report is answered by the hive and not handed to a person
	// (hivecommons/hive#27632). Enabled implies it.
	NoChange bool
	// MaxPerHead bounds the re-runs of one workflow run on a head.
	MaxPerHead int
	// RequiredCheckReportGrace is how long a required check may stay
	// unreported on a head whose runs all finished. 0 is off.
	RequiredCheckReportGrace time.Duration
	// NoChangeReported reports whether a worker's "nothing to change" stands
	// for the pull request (repo "owner/name") at head.
	NoChangeReported func(repo string, number int, head string) bool
	// CutOff turns on the re-run of a head whose every red run was cut off
	// and none failed, although nobody asked for it
	// (config.CIRerunConfig.CutOffIsEnabled). Enabled does not imply it.
	CutOff bool
	// CutOffReported reports whether the pull request listing shows every
	// red check on head as cut off and none as failed. The transport judges
	// the runs themselves; this keeps it from listing the runs of every red
	// head.
	CutOffReported func(repo string, number int, head string) bool
}

// ciRerunTransport is the optional transport hook for the bounded re-runs
// (hgithub.Client, ci_head_rerun.go).
type ciRerunTransport interface {
	RerunNoChangeHead(ctx context.Context, repo string, number int, headSHA, author string, maxPerHead int) (hgithub.CIShutdownRerunOutcome, error)
	RerunUnfinishedOptionalHead(ctx context.Context, repo string, number int, headSHA, author string, maxPerHead int) (hgithub.CIShutdownRerunOutcome, error)
}

// ciUnassignedRunnerTransport is the optional transport hook for re-running an
// optional run whose jobs never got a runner (hgithub.Client,
// ci_head_rerun.go, hivecommons/hive#26444).
type ciUnassignedRunnerTransport interface {
	RerunUnassignedRunnerHead(ctx context.Context, repo string, number int, headSHA, author string, maxPerHead int) (hgithub.CIShutdownRerunOutcome, error)
}

// ciCutOffTransport is the optional transport hook for re-running a head whose
// every red run was cut off (hgithub.Client, ci_head_rerun.go).
type ciCutOffTransport interface {
	RerunCutOffHead(ctx context.Context, repo string, number int, headSHA, author string, maxPerHead int) (hgithub.CIShutdownRerunOutcome, error)
}

// ciBotPRTransport is the optional transport hook for re-running the red runs
// of another bot's pull request (hgithub.Client, ci_head_rerun.go).
type ciBotPRTransport interface {
	RerunBotPRHead(ctx context.Context, repo string, number int, headSHA, author string, maxPerHead int) (hgithub.CIShutdownRerunOutcome, error)
}

const workflowRunActionRequired = "action_required"

// ciRerunCauseCutOff names, in the log, the re-run of a head whose every red
// run was cut off.
const ciRerunCauseCutOff = "every red run was cut off"

func (c *Engine) currentCIRerunPolicy() CIRerunPolicy {
	if c == nil || c.ciRerunPolicy == nil {
		return CIRerunPolicy{}
	}
	return c.ciRerunPolicy()
}

// rerunUnattendedCI re-runs the red CI on obs's head when nobody will push to
// it. running means a re-run is going: obs.Reason then says so and the pull
// request reads as CI pending. parked is the 085 reason when the re-run was
// refused, its budget is spent, or only cancelled runs are left.
func (c *Engine) rerunUnattendedCI(ctx context.Context, obs *stageObservation, verdict stageVerdict) (running bool, parked string) {
	policy := c.currentCIRerunPolicy()
	if (!policy.Enabled && !policy.NoChange && !policy.CutOff) || obs == nil || c.transport == nil || verdict.Terminal || verdict.Human ||
		obs.Err || obs.Owner == "" || obs.Repo == "" || obs.Number <= 0 || obs.HeadSHA == "" {
		return false, ""
	}
	hook, ok := c.transport.(ciRerunTransport)
	if !ok {
		return false, ""
	}
	fullRepo := obs.Owner + "/" + obs.Repo
	red := classifyCIReason(obs.Reason) == ciReasonRed
	unfinished, isUnfinished := prstage.UnfinishedRuns(obs.Reason)
	failedRun := strings.HasPrefix(obs.Reason, prstage.CIAwarenessReasonFailedRun+":")
	noChange := !isUnfinished && policy.NoChangeReported != nil && (red || failedRun) &&
		policy.NoChangeReported(fullRepo, obs.Number, obs.HeadSHA)
	// Every red run on the head was cut off and none failed: nobody asked,
	// and nobody but the hive can do anything about it. An unfinished
	// optional run is that case by its own reason; any other red head is
	// asked about only where the listing shows nothing but cut-off checks.
	cutHook, canRerunCutOff := c.transport.(ciCutOffTransport)
	cutOffHead := policy.CutOff && canRerunCutOff && !isUnfinished && !noChange && (red || failedRun) &&
		policy.CutOffReported != nil && policy.CutOffReported(fullRepo, obs.Number, obs.HeadSHA)
	cutOff := cutOffHead || (policy.CutOff && isUnfinished)
	if !policy.Enabled && !noChange && !cutOff {
		// Only the re-runs above are on: every other cause below
		// is the operator's to allow, and the head is left as it was. A
		// refused re-run's mark goes once the report that asked for it lifts.
		c.clearRerunUnauthorized(ctx, obs)
		return false, ""
	}
	// An optional run that ended `failure` may have failed only because
	// GitHub never gave its jobs a runner. Only the transport can tell, so it
	// is asked for every failed-run hold (hivecommons/hive#26444).
	unassigned, canAskUnassigned := c.transport.(ciUnassignedRunnerTransport)
	maybeUnassigned := policy.Enabled && canAskUnassigned && !isUnfinished && !noChange && failedRun
	botHook, canRerunBot := c.transport.(ciBotPRTransport)
	botPR := policy.Enabled && canRerunBot && !isUnfinished && !noChange && (red || failedRun) && c.otherBotsPR(*obs)
	if !isUnfinished && !noChange && !maybeUnassigned && !botPR && !cutOffHead {
		// Also on a red head: once a no-change record lifts, the red is a
		// fixer's again and the missing permission is not what blocks it.
		c.clearRerunUnauthorized(ctx, obs)
		return false, ""
	}
	// The red belongs to somebody already: an incident, the base branch, or a
	// maintainer who has to admit a fork. A held pull request is a person's.
	if obs.SharedCIIncident > 0 || len(obs.BaseRedChecks) > 0 || len(obs.ForkGuardChecks) > 0 ||
		obs.Detail.HumanChangeRequestHead == obs.HeadSHA || obs.Hold != nil || c.humanHeld(obs.Labels) {
		return false, ""
	}
	rerun, cause := hook.RerunNoChangeHead, "no change reported"
	if cutOffHead {
		rerun, cause = cutHook.RerunCutOffHead, ciRerunCauseCutOff
	}
	if isUnfinished {
		rerun, cause = hook.RerunUnfinishedOptionalHead, "unfinished optional run"
	}
	if botPR {
		rerun, cause = botHook.RerunBotPRHead, "another bot's pull request"
	}
	if maybeUnassigned {
		// Asked first on a bot's pull request too: a run that never got a
		// runner has its own spacing and bound.
		rerun, cause = unassigned.RerunUnassignedRunnerHead, "optional run never got a runner"
	}
	out, err := rerun(ctx, fullRepo, obs.Number, obs.HeadSHA, obs.Author, policy.MaxPerHead)
	if err != nil {
		c.warn("stage labels: CI re-run could not be attempted", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "cause", cause, "error", err)
		return false, ""
	}
	if maybeUnassigned && !out.Rerun && !out.Waiting && out.Skipped != hgithub.CIRerunSkippedExhausted && out.Skipped != hgithub.CIRerunSkippedCancelled {
		// A real failure, a refused re-run or a closed write-back gate: the
		// row stays the failed optional run it was, for a person.
		if !botPR {
			c.clearRerunUnauthorized(ctx, obs)
			return false, ""
		}
		cause = "another bot's pull request"
		out, err = botHook.RerunBotPRHead(ctx, fullRepo, obs.Number, obs.HeadSHA, obs.Author, policy.MaxPerHead)
		if err != nil {
			c.warn("stage labels: CI re-run could not be attempted", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "cause", cause, "error", err)
			return false, ""
		}
		maybeUnassigned = false
	}
	if (cause == ciRerunCauseCutOff || (!policy.Enabled && !noChange)) && !out.Rerun && !out.Waiting {
		// The re-run nobody asked for did not happen: a real failure is among
		// the red runs after all, somebody chose to cancel what is left, the
		// re-runs are spent or the write-back gate is closed. The row stays
		// the red head it was, for a worker or a person, as before this
		// re-run existed. Parking it with the runs named stays what
		// auto_merge.ci_rerun.enabled turns on.
		c.clearRerunUnauthorized(ctx, obs)
		c.debug("stage labels: CI re-run not taken", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "cause", cause, "skipped", out.Skipped)
		return false, ""
	}
	if botPR && !maybeUnassigned && !out.Rerun && !out.Waiting && out.Skipped != hgithub.CIRerunSkippedForbidden {
		// The budget is spent, only cancelled runs are left, or the
		// write-back gate is closed: the row stays red and waits for the
		// bot's next run, which replaces the head.
		c.clearRerunUnauthorized(ctx, obs)
		c.debug("stage labels: CI re-run not taken", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "cause", cause, "skipped", out.Skipped)
		return false, ""
	}
	switch {
	case out.Rerun || out.Waiting:
		if out.Rerun {
			c.info("stage labels: CI re-run started", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "cause", cause, "max_per_head", policy.MaxPerHead)
		}
		c.clearRerunUnauthorized(ctx, obs)
		obs.Reason = prstage.StageReasonCIRerunRunning
		obs.LaneReason = obs.Reason
		return true, ""
	case out.Skipped == hgithub.CIRerunSkippedFailedAgain:
		// The same checks failed again: a real failure. The row stays the red
		// head it is, for a worker, and nobody is asked for another re-run.
		c.clearRerunUnauthorized(ctx, obs)
		c.info("stage labels: CI failed again after a re-run", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "checks", out.Detail.Runs)
		return false, ""
	case out.Skipped == hgithub.CIRerunSkippedForbidden:
		action := fmt.Sprintf("A person with write access re-runs the failed jobs from https://github.com/%s/pull/%d/checks . "+
			"To let the hive do it, either add the workflow .github/workflows/ci-rerun-request.yml from hivecommons/hive to this repository's default branch, "+
			"or the App owner grants the App Actions read and write and the installation owner accepts the update. "+
			"The hive asks GitHub again at most once an hour and does not push a commit to restart CI, because a new head voids the approvals on this one.",
			fullRepo, obs.Number)
		return false, c.markUnauthorized(ctx, obs.Display, obs.Owner, obs.Repo, observationPR(obs), obs.Number, obs.HeadSHA,
			prstage.UnauthorizedStepRerunCI, unauthorizedPermissionActionsWrite, action)
	case out.Skipped == hgithub.CIRerunSkippedExhausted, out.Skipped == hgithub.CIRerunSkippedCancelled:
		names := unfinished
		if out.Detail != nil && len(out.Detail.Runs) > 0 {
			names = out.Detail.Runs
		}
		prefix := prstage.StageReasonCIRerunExhaustedPrefix
		if out.Skipped == hgithub.CIRerunSkippedCancelled {
			c.clearRerunUnauthorized(ctx, obs)
			prefix = prstage.StageReasonCIRerunCancelledPrefix
		}
		return false, prefix + ciJoinNames(names)
	}
	c.debug("stage labels: CI re-run not taken", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "cause", cause, "skipped", out.Skipped)
	return false, ""
}

// otherBotsPR reports a pull request another bot opened and the hive did not
// adopt. The pass settles the author kind only after the re-runs, so it is
// read here: an App-posted contributor agent has a relay to fix its own.
func (c *Engine) otherBotsPR(obs stageObservation) bool {
	obs.AuthorKind = c.stageAuthorKind(obs, c.stagePolicy(), false)
	return c.nonHiveBotAuthor(obs, nil) != ""
}

// observationPR is the part of a pull request the unauthorized mark reads.
func observationPR(obs *stageObservation) *gh.PullRequest {
	pr := &gh.PullRequest{Head: &gh.PullRequestBranch{SHA: gh.Ptr(obs.HeadSHA)}}
	for _, name := range obs.Labels {
		pr.Labels = append(pr.Labels, &gh.Label{Name: gh.Ptr(name)})
	}
	return pr
}

// clearRerunUnauthorized takes the unauthorized mark off a head whose CI no
// longer needs the re-run GitHub refused.
func (c *Engine) clearRerunUnauthorized(ctx context.Context, obs *stageObservation) {
	if hasLabelFold(obs.Labels, unauthorizedLabel) && c.gh != nil {
		c.clearUnauthorized(ctx, obs.Display, obs.Owner, obs.Repo, observationPR(obs), obs.Number, prstage.UnauthorizedStepRerunCI)
	}
}

// nameUnreportedRequiredCheck turns `required-check-missing:<name>` into
// `required-check-never-reported:<name>` on an approved head when waiting
// cannot help: the hive has known the head for the configured grace, at least
// one workflow run exists on it, and every run has finished without producing
// the check. The name branch protection asks for is then one no job reports,
// which only a maintainer can fix. A head with a run held for approval keeps
// its own reason. A head already parked this way stays parked on a pass that
// cannot read the runs.
func (c *Engine) nameUnreportedRequiredCheck(ctx context.Context, obs *stageObservation, verdict stageVerdict) bool {
	grace := c.currentCIRerunPolicy().RequiredCheckReportGrace
	if grace <= 0 || obs == nil || verdict.Terminal || obs.Err || obs.HeadSHA == "" || len(obs.HeldWorkflowRuns) > 0 ||
		!obs.Detail.VerdictKnown || !obs.Detail.Verdict.Approved {
		return false
	}
	name, ok := cistatus.CutRequiredCheckMissing(obs.Reason)
	if !ok || name == "" {
		return false
	}
	seen, ok := c.headSightingsOrShared().FirstSeen(obs.Owner+"/"+obs.Repo, obs.Number, obs.HeadSHA)
	if !ok || c.now().Sub(seen) < grace {
		return false
	}
	reason := requiredCheckNeverReportedPrefix + name
	runs, err := c.ciHeadRuns(ctx, obs.Owner, obs.Repo, nil, obs.HeadSHA)
	if err != nil {
		rec, had := c.stageStoreOrShared().Get(stageKey(obs.Owner, obs.Repo, obs.Number))
		if !had || rec.Reason != reason || !strings.EqualFold(rec.ActivityHead, obs.HeadSHA) {
			return false
		}
	} else {
		if len(runs) == 0 {
			return false
		}
		for _, r := range runs {
			if !strings.EqualFold(r.GetStatus(), "completed") || strings.EqualFold(r.GetConclusion(), workflowRunActionRequired) {
				return false
			}
		}
	}
	obs.Reason = reason
	obs.LaneReason = reason
	return true
}

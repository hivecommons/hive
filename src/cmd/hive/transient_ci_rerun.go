package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
)

// transientCIRerunMaxPerPass bounds the re-run calls one eval cycle makes.
const transientCIRerunMaxPerPass = 10

// transientCIRerunner re-runs a transient-triaged PR's failed jobs, and
// posts the one /retest comment for a head whose reds are external CI
// (hivecommons/hive#24307); *github.Client implements it.
type transientCIRerunner interface {
	RerunTransientCIFailures(ctx context.Context, pr github.PullRequest) (github.TransientCIRerunOutcome, error)
	PostTransientRetestComment(ctx context.Context, pr github.PullRequest) (bool, string, error)
}

// transientRedHoldsMerge reports that pr's failing checks keep it from merging,
// so a re-run of a transient-triaged head is worth its CI time: a required
// check failed, or only optional ones did and the merge gate holds on a failed
// run of any workflow (auto_merge.ci_awareness.block_on_failed_runs). The
// optional case earns the re-run and nothing else: the head stays Pending in
// the escalation ledger, so no fix kick and no escalation comes of it
// (hivecommons/hive#29147).
func transientRedHoldsMerge(cfg *config.Config, pr github.PullRequest) bool {
	gate := cfg.AutoMerge.CIAwareness
	return pr.HasFailingRequiredCheck() || (pr.HasFailingCheck() && gate.IsEnabled() && gate.BlocksOnFailedRuns())
}

// rerunTransientTriagedPRs is the fix loop's answer to a red hive-authored or
// trusted-bot PR (auto_merge.trusted_bot_authors, dbrTransientRerunAuthor)
// whose every failing check run, required or not (transientRedHoldsMerge), an
// agent triaged as infrastructure, not this
// change (`hive-ci-transient` markers, github.PullRequest.TransientCITriaged):
// it re-runs the failed jobs once per head through rerun-failed-jobs, and
// never kicks a fixer or pushes a commit for it. A trusted-bot PR's red-CI
// hand-off waits for this re-run and reads its outcome from the ledger
// (dependency_bot_transient_rerun.go). On
// projectbluefin/common#1647 the fix loop instead kicked the owning agent six
// times on one head, each kick answered with "infrastructure, not this
// change", escalated the PR to a person, and a lane then pushed an empty
// "retrigger CI" commit.
//
// It runs after recordRedStaleness (which records the triaged head in the
// ledger) and before reapStuckRedPRs, whose kicks deliverReEngagement holds
// while a re-run is owed. audit, when non-nil, receives one line per PR the
// hive re-ran. When every red on the head is external CI (no failed
// GitHub Actions run to re-run) and decisions.infra_retest.enabled is set,
// the head's one retest is a /retest comment instead
// (PostTransientRetestComment, hivecommons/hive#24307), spent and audited
// the same way.
//
// It returns the escalation keys of the PRs whose failed jobs it re-ran this
// pass. The reaper runs next in the same cycle, on the same snapshot, where
// those PRs still read red and stale, and the re-run is no longer owed; the
// caller skips them there (reaperSkipAfterRerun) so a re-run and a fix kick
// never go out together for one head (hivecommons/hive#17002 review). A PR
// whose re-run was skipped is not returned: with no failed runs the fix loop
// resumes on it, and with the re-run forbidden the ledger holds the fix kicks
// (escalation.Store.TransientRerunRefused) until the next escalation sweep
// hands the PR to a person. A trusted-bot PR is
// returned too when re-run; the reaper only walks hive-agent PRs, so its
// key in the skip set changes nothing.
func rerunTransientTriagedPRs(
	ctx context.Context,
	cfg *config.Config,
	rerunner transientCIRerunner,
	actionable *github.ActionableResult,
	escalatedPRs map[string]bool,
	audit func(repo string, number int, detail string),
	logger *slog.Logger,
) map[string]bool {
	if cfg == nil || cfg.Escalation.Disabled || rerunner == nil || actionable == nil {
		return nil
	}
	// CI pressure (#22650): enforce parks the transient re-run on each repo
	// whose queue is busy or worse: the re-run is another full CI run on a
	// red PR. The re-run stays owed in the escalation ledger, so the reaper
	// keeps holding its fix kick (deliverReEngagement) and the jobs are
	// re-run on the first cycle after that repo's level drops.
	gate := newCIPressureGate(cfg, "transient_ci_rerun", logger)
	store := getEscalationStore()
	attempted := 0
	var reran map[string]bool
	for _, pr := range actionable.PRs.Items {
		if attempted >= transientCIRerunMaxPerPass {
			break
		}
		if !dbrTransientRerunAuthor(cfg, pr.Author) || !pr.TransientCITriaged || pr.CIChecksRunning || !transientRedHoldsMerge(cfg, pr) {
			continue
		}
		o := escalationObservation(cfg, pr, nil)
		key := escalation.Key(o.Repo, o.Number)
		if escalatedPRs[key] || escalation.HasNeedsHumanLabel(pr.Labels) {
			continue
		}
		if !store.TransientRerunOwed(o.Repo, o.Number, o.HeadSHA) {
			continue
		}
		if gate.parked(o.Repo) {
			continue
		}
		attempted++
		outcome, err := rerunner.RerunTransientCIFailures(ctx, pr)
		if err != nil {
			if logger != nil {
				logger.Warn("transient CI rerun: could not list failed runs; retrying next pass",
					"repo", o.Repo, "pr", o.Number, "head", o.HeadSHA, "error", err)
			}
			continue
		}
		if !outcome.Settled {
			if outcome.Skipped == github.RerunSkippedQueueSaturated || outcome.Skipped == github.RerunSkippedRequestRetry {
				// Deferred, not abandoned: keep the fix loop off this head
				// too, so a saturated runner queue (hivecommons/hive#22615)
				// or one failed request to the repository's re-run workflow
				// does not turn a transient failure into a fix kick.
				if reran == nil {
					reran = map[string]bool{}
				}
				reran[key] = true
			}
			continue
		}
		if len(outcome.RunIDs) == 0 {
			// Kept with the spent head so a dependency-bot hand-off can
			// say the re-run was not allowed (or found nothing to re-run).
			skipped := outcome.Skipped
			if skipped == "" {
				skipped = "rerun-failed"
			}
			// The /retest fallback (hivecommons/hive#24307, RFC #24265): a
			// head whose every red the triage diagnosed as infrastructure,
			// but whose failing checks no failed GitHub Actions run backs
			// (external CI, the prow minio outage class), gets ONE /retest
			// comment instead, opt-in via decisions.infra_retest.enabled.
			// It spends the head's one retest the same way a re-run does,
			// through the same ci_rerun write-back gate and ledger record,
			// and is audited; a gate refusal falls through to the ordinary
			// no-failed-runs outcome, so the fix loop resumes as before.
			if skipped == github.RerunSkippedNoFailedRuns && cfg.Decisions.InfraRetest.Enabled {
				posted, reason, cerr := rerunner.PostTransientRetestComment(ctx, pr)
				if cerr != nil {
					if logger != nil {
						logger.Warn("transient CI retest: could not post /retest; retrying next pass",
							"repo", o.Repo, "pr", o.Number, "head", o.HeadSHA, "error", cerr)
					}
					continue
				}
				if posted {
					store.RecordTransientRerun(o.Repo, o.Number, o.HeadSHA)
					if logger != nil {
						logger.Info("transient CI retest: posted /retest for external-CI reds instead of a fix kick",
							"repo", o.Repo, "pr", o.Number, "head", o.HeadSHA)
					}
					if audit != nil {
						audit(o.Repo, o.Number, fmt.Sprintf("repo=%s, pr=%d, head=%s, retest=posted, reason=transient CI triage, external CI",
							o.Repo, o.Number, o.HeadSHA))
					}
					if reran == nil {
						reran = map[string]bool{}
					}
					reran[key] = true
					continue
				}
				if logger != nil {
					logger.Info("transient CI retest withheld; the fix loop (or, for a dependency-bot PR, the red-CI hand-off) resumes on this head",
						"repo", o.Repo, "pr", o.Number, "head", o.HeadSHA, "reason", reason)
				}
			}
			store.RecordTransientRerunOutcome(o.Repo, o.Number, o.HeadSHA, skipped)
			if logger != nil {
				next := "the fix loop (or, for a dependency-bot PR, the red-CI hand-off) resumes on this head"
				if skipped == escalation.TransientRerunForbidden {
					next = "a person is asked to re-run the failed jobs"
				}
				logger.Info("transient CI rerun skipped; "+next,
					"repo", o.Repo, "pr", o.Number, "head", o.HeadSHA, "reason", skipped)
			}
			continue
		}
		if outcome.Requested {
			// Asked of the repository's own workflow, which may refuse or lose
			// the request: the re-run stays owed until the checks have run
			// again, and is asked for again on later passes.
			if !store.RecordTransientRerunRequested(o.Repo, o.Number, o.HeadSHA) {
				continue
			}
		} else {
			store.RecordTransientRerun(o.Repo, o.Number, o.HeadSHA)
		}
		if logger != nil {
			logger.Info("transient CI rerun: re-ran failed jobs instead of a fix kick",
				"repo", o.Repo, "pr", o.Number, "head", o.HeadSHA, "runs", outcome.RunIDs)
		}
		if audit != nil {
			audit(o.Repo, o.Number, fmt.Sprintf("repo=%s, pr=%d, head=%s, runs=%d, reason=transient CI triage",
				o.Repo, o.Number, o.HeadSHA, len(outcome.RunIDs)))
		}
		if reran == nil {
			reran = map[string]bool{}
		}
		reran[key] = true
	}
	return reran
}

// reaperSkipAfterRerun is the set the reaper skips this cycle: the escalated
// PRs, plus the PRs whose failed jobs rerunTransientTriagedPRs just re-ran.
// escalated is returned unchanged when nothing was re-ran.
func reaperSkipAfterRerun(escalated, reran map[string]bool) map[string]bool {
	if len(reran) == 0 {
		return escalated
	}
	skip := make(map[string]bool, len(escalated)+len(reran))
	for k, v := range escalated {
		skip[k] = v
	}
	for k := range reran {
		skip[k] = true
	}
	return skip
}

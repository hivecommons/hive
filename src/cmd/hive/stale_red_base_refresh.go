package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const (
	// staleRedRefreshInterval spaces the passes: each one reads the tip and
	// check runs of every base branch a red PR targets.
	staleRedRefreshInterval = 5 * time.Minute
	// staleRedRefreshMaxPerRepo and staleRedRefreshMaxPerPass cap the
	// branch updates one pass makes. A fixed base can leave a dozen PRs red
	// at once; the rest are picked up on later passes.
	staleRedRefreshMaxPerRepo = 2
	staleRedRefreshMaxPerPass = 6
	// staleRedRefreshMemoCap bounds the settled (PR, head, base tip) memo.
	staleRedRefreshMemoCap = 4096
)

// staleRedRefresher is the GitHub side of the pass; *github.Client
// implements it.
type staleRedRefresher interface {
	StaleRedBaseStateFor(ctx context.Context, repo, baseRef string) (github.StaleRedBaseState, bool, error)
	RefreshStaleRedPR(ctx context.Context, pr github.PullRequest, base github.StaleRedBaseState) (github.StaleRedRefreshOutcome, error)
}

// forkGuardRefresher is the refresh of a fork PR that waits on a check only a
// maintainer can run; *github.Client implements it. It decides itself whether
// the head may move (github.Client.RefreshForkGuardPR).
type forkGuardRefresher interface {
	RefreshForkGuardPR(ctx context.Context, pr github.PullRequest, base github.StaleRedBaseState) (github.StaleRedRefreshOutcome, error)
}

// staleRedRefreshState is the pass clock and the memo of (PR → head|base
// tip) pairs already settled, so a PR is updated at most once per base tip.
// It is in memory: after a restart a settled pair costs one compare call
// (and GitHub answers an already-current branch without a new commit).
type staleRedRefreshState struct {
	mu      sync.Mutex
	lastRun time.Time
	settled map[string]string
}

var staleRedRefresh = &staleRedRefreshState{}

// refreshStaleRedBehindPRs merges the base into open PRs that are red only
// because of something their base has since fixed: the head is behind the
// base, and every check that failed on it completed green on the current
// base tip (projectbluefin/actions#544: pytest red from a baseline main fixed
// in #734; the PR waited six hours for a person to press "Update branch").
// The automerge lanes already do this for PRs the hive adopted; this pass
// covers every other PR in the actionable set, including repositories with
// auto-merge off.
//
// It leaves alone a PR that is a draft, held or exempt, still running CI,
// one whose every required check passed and only non-required checks are
// red (not a dependency bot's), deferred to an open shared-CI incident, red
// on the base as well, red only on fork guards (a maintainer's run proves
// the exact head; the exception, after a merge queue rejection and with no
// run standing on the head, is github.Client.RefreshForkGuardPR), a fork
// with "allow edits by maintainers" off, or adopted by the hive (074, whose
// recovery owns it). A dependency bot's branch is never updated: where the
// pass would update it, it asks the bot to rebase instead, and also once per
// head for a PR-only check that failed before the base moved
// (stale_red_bot_rebase.go); those requests count against the same caps. A PR
// returned to its contributor (072) is a candidate: the red is the base's,
// not the contributor's, and nobody tells the contributor to merge the base
// (see staleRedRefreshSkip). A native-queue-policy that is red only because the
// PR wears needs-human is left out of the judgement, on the check's own message
// (github.PullRequest.RedOnlyForNeedsHuman); which branches may be updated does
// not depend on it. Each update goes
// through the write-back gate (base_refresh). It runs at most every
// staleRedRefreshInterval and makes at most staleRedRefreshMaxPerRepo
// updates per repository and staleRedRefreshMaxPerPass in all.
//
// It returns the escalation keys of the PRs it updated, so the reaper in the
// same cycle does not also kick a fixer for a head that is about to be
// replaced.
func refreshStaleRedBehindPRs(
	ctx context.Context,
	cfg *config.Config,
	refresher staleRedRefresher,
	actionable *github.ActionableResult,
	audit func(repo string, number int, detail string),
	logger *slog.Logger,
	now time.Time,
) map[string]bool {
	if cfg == nil || refresher == nil || actionable == nil {
		return nil
	}
	// CI pressure (#22650): enforce parks the stale-red refresh on each repo
	// whose queue is busy or worse: every refresh merges the base into a
	// red PR, a full CI run. A parked PR spends no memo. When every PR's
	// repo is parked the pass returns before spending the pass clock, so
	// the refresh runs on the first cycle after the level drops; otherwise
	// the parked repos wait for the next pass.
	gate := newCIPressureGate(cfg, "stale_red_base_refresh", logger)
	prRepos := make([]string, 0, len(actionable.PRs.Items))
	for _, pr := range actionable.PRs.Items {
		prRepos = append(prRepos, fullRepoName(pr.Repo, cfg.Project.Org))
	}
	if gate.allParked(prRepos) {
		return nil
	}
	st := staleRedRefresh
	st.mu.Lock()
	defer st.mu.Unlock()
	if !st.lastRun.IsZero() && now.Sub(st.lastRun) < staleRedRefreshInterval {
		return nil
	}
	st.lastRun = now
	if st.settled == nil || len(st.settled) > staleRedRefreshMemoCap {
		st.settled = map[string]string{}
	}

	type baseKey struct{ repo, ref string }
	type baseRead struct {
		state github.StaleRedBaseState
		ok    bool
	}
	bases := map[baseKey]baseRead{}
	perRepo := map[string]int{}
	total := 0
	var updated map[string]bool
	var bots *staleRedBotPass
	for _, pr := range actionable.PRs.Items {
		if total >= staleRedRefreshMaxPerPass {
			break
		}
		repo := fullRepoName(pr.Repo, cfg.Project.Org)
		if promotionBranchPR(cfg, pr) {
			// The hive never updates a promotion branch.
			continue
		}
		if github.DependencyBotBranch(pr.HeadRef, pr.Author) && strings.EqualFold(pr.CIStatus, "success") {
			// A green bot PR: its next red is a new failure
			// (stale_red_bot_rebase.go).
			if bots == nil {
				bots = newStaleRedBotPass(cfg, refresher, logger, now)
			}
			bots.noteGreen(repo, pr)
		}
		if gate.parked(repo) {
			continue
		}
		reasonNote := ""
		if !github.DependencyBotBranch(pr.HeadRef, pr.Author) {
			// needs-human is no hold here, but it keeps native-queue-policy
			// red, which no base merge clears (hivecommons/hive#28170).
			if judged := pr.WithoutNeedsHumanRed(); len(judged.FailingChecks) != len(pr.FailingChecks) {
				pr, reasonNote = judged, "; "+github.NativeQueuePolicyCheck+" is red only for needs-human and was left out"
			}
		}
		skip := staleRedRefreshSkip(pr)
		botBranch := skip == "dependency-bot-branch"
		var guard forkGuardRefresher
		if skip == "fork-guard" && baseRefreshBranchOwnerSkip(pr) == "" {
			guard, _ = refresher.(forkGuardRefresher)
		}
		if skip != "" && !botBranch && guard == nil {
			continue
		}
		if baseRefreshSupersededSkip(repo, pr.Number) != "" {
			continue
		}
		if botBranch {
			// Decided without an API call, before the base tip is read.
			if bots == nil {
				bots = newStaleRedBotPass(cfg, refresher, logger, now)
			}
			if !bots.possible(repo, pr) {
				continue
			}
		}
		if perRepo[repo] >= staleRedRefreshMaxPerRepo {
			continue
		}
		bk := baseKey{repo, pr.BaseRef}
		base, read := bases[bk]
		if !read {
			state, exists, err := refresher.StaleRedBaseStateFor(ctx, repo, pr.BaseRef)
			if err != nil && logger != nil {
				logger.Warn("stale-red base refresh: could not read the base tip; retrying next pass", "repo", repo, "base", pr.BaseRef, "error", err)
			}
			base = baseRead{state: state, ok: err == nil && exists}
			if base.ok {
				github.PublishBaseTip(repo, pr.BaseRef, state)
			}
			bases[bk] = base
		}
		if !base.ok {
			continue
		}
		memoKey := fmt.Sprintf("%s#%d", strings.ToLower(repo), pr.Number)
		pair := pr.HeadSHA + "|" + base.state.SHA
		if st.settled[memoKey] == pair {
			continue
		}
		verdict, _ := github.StaleRedBaseVerdictFor(pr.FailingChecks, base.state)
		pr.Repo = repo
		if botBranch {
			// Never update a bot's branch: ask the bot to rebase it
			// (stale_red_bot_rebase.go).
			if bots == nil {
				bots = newStaleRedBotPass(cfg, refresher, logger, now)
			}
			out := bots.consider(ctx, repo, pr, base.state, verdict)
			if out.Settled {
				st.settled[memoKey] = pair
			}
			if !out.Asked {
				continue
			}
			perRepo[repo]++
			total++
			if logger != nil {
				logger.Info("stale-red refresh: asked dependency bot to rebase",
					"repo", repo, "pr", pr.Number, "head", pr.HeadSHA, "base", pr.BaseRef, "base_sha", base.state.SHA, "behind_by", out.BehindBy,
					"failing_checks", out.Checks, "trigger", out.Trigger, "via", out.Via)
			}
			if audit != nil {
				audit(repo, pr.Number, fmt.Sprintf("repo=%s, pr=%d, head=%s, base_sha=%s, behind_by=%d, checks=%s, action=bot_rebase_request, via=%s, reason=%s",
					repo, pr.Number, pr.HeadSHA, base.state.SHA, out.BehindBy, strings.Join(out.Checks, ","), out.Via, staleRedBotAuditReason(out.Trigger)))
			}
			if updated == nil {
				updated = map[string]bool{}
			}
			updated[escalation.Key(repo, pr.Number)] = true
			continue
		}
		if guard == nil && verdict != github.StaleRedBaseClears {
			// Nothing is spent on a PR the base does not clear, and the
			// base tip's checks may still complete: read again next pass.
			continue
		}
		refresh, reason := refresher.RefreshStaleRedPR, "failing checks green on the base tip"
		if guard != nil {
			refresh, reason = guard.RefreshForkGuardPR, "merge queue rejected an earlier head and no maintainer run stands on this one"
		}
		reason += reasonNote
		outcome, err := refresh(ctx, pr, base.state)
		if err != nil {
			if logger != nil {
				logger.Warn("stale-red base refresh: update failed; retrying next pass", "repo", repo, "pr", pr.Number, "head", pr.HeadSHA, "base_sha", base.state.SHA, "error", err)
			}
			continue
		}
		if outcome.Settled {
			st.settled[memoKey] = pair
		}
		if !outcome.Updated {
			if logger != nil && outcome.Skipped != "current" && outcome.Skipped != "no-queue-rejection" && outcome.Skipped != "sentinel-alert" {
				logger.Info("stale-red base refresh skipped", "repo", repo, "pr", pr.Number, "head", pr.HeadSHA, "base_sha", base.state.SHA, "reason", outcome.Skipped)
			}
			continue
		}
		perRepo[repo]++
		total++
		if logger != nil {
			logger.Info("stale-red base refresh: merged the base into a red PR",
				"repo", repo, "pr", pr.Number, "head", pr.HeadSHA, "base", pr.BaseRef, "base_sha", base.state.SHA, "behind_by", outcome.BehindBy, "failing_checks", pr.FailingChecks, "reason", reason)
		}
		if audit != nil {
			audit(repo, pr.Number, fmt.Sprintf("repo=%s, pr=%d, head=%s, base_sha=%s, behind_by=%d, checks=%s, reason=%s",
				repo, pr.Number, pr.HeadSHA, base.state.SHA, outcome.BehindBy, strings.Join(pr.FailingChecks, ","), reason))
		}
		if updated == nil {
			updated = map[string]bool{}
		}
		updated[escalation.Key(repo, pr.Number)] = true
	}
	return updated
}

// staleRedRefreshSkip names why pr is not a stale-red refresh candidate, or
// "" when it is: an open, non-draft PR whose settled CI is red on named
// checks that are not red on the base, with nothing that owns its branch
// sync elsewhere.
//
// A head is skipped as only-non-required-checks-red when every required
// check passed and only non-required checks are red
// (staleRedOnlyNonRequiredRed): GitHub reports it unstable, not blocked,
// and a base merge cannot clear a check that judges the PR's own diff, so an
// update only restarts CI and review. Danathar/tududi#658 had main merged in
// twice while every required check was green and only `Mutation check on
// changed lines (advisory)` was red. A required check that timed out, was
// cancelled or is still pending is not a pass, and a head whose required set
// is unknown, empty or not fully reported keeps today's handling, as does a
// dependency bot's branch (stale_red_bot_rebase.go). The base-tip proof
// (github.StaleRedBaseVerdictFor) still covers every failing check, required
// or not, so this only ever removes candidates.
//
// Unlike the missing-check refresh it does not skip a PR at 072. The pass
// only updates a PR whose every failing check is green on the base tip, so
// the red it clears is the base's: the 072 nudge asked the contributor to
// fix a check the base has since fixed, and a person, or a relay hive that
// is offline, never merges the base for that. projectbluefin/actions#765
// and #766 sat at 072 for ten hours after main fixed `Audit GitHub Actions`
// and `pytest` in #768, both green on the base tip all night, until a person
// pressed "Update branch". The update is pinned to the evaluated head, so a
// push from the contributor wins (head-moved) and is never merged over.
func staleRedRefreshSkip(pr github.PullRequest) string {
	switch {
	case pr.Draft:
		return "draft"
	case github.HasHoldLabel(pr.Labels) || github.HasExemptLabel(pr.Labels, nil):
		return "held"
	case pr.CIStatus != "failure" || len(pr.FailingChecks) == 0:
		return "not-red"
	case pr.CIChecksRunning:
		return "ci-running"
	case staleRedOnlyNonRequiredRed(pr):
		return "only-non-required-checks-red"
	case pr.SharedCIIncident > 0:
		return "shared-ci-incident-open"
	case len(pr.BaseRedChecks) > 0:
		return "base-red"
	case len(pr.ForkGuardChecks()) > 0:
		// Every failing check refuses the PR only because it is from a
		// fork: the check is green on the base because the base is not a
		// fork, not because the base fixed anything. A maintainer's run
		// proves one exact head, and a merge of the base discards it
		// (projectbluefin/utah-packages#1258: Canary, merged over at
		// 6:55 AM EST on 2026-11-21). The pass still offers such a head to
		// RefreshForkGuardPR, which updates it only after a merge queue
		// rejection and while no maintainer's run stands on it.
		return "fork-guard"
	}
	if skip := baseRefreshBranchOwnerSkip(pr); skip != "returned-to-contributor" {
		return skip
	}
	return ""
}

// staleRedOnlyNonRequiredRed reports that every required check on pr's head
// passed and only non-required checks are red, from facts the enumeration
// already read (no API call). The protection facts must show the base's
// required set known, every required check reported on the head and none
// of them red (PullRequest.OnlyNonRequiredChecksFailing), and the head's CI
// activity must show each required check with at least one observation,
// every one completed with conclusion success, neutral or skipped. A run
// that timed out, was cancelled, failed to start or is still pending, a
// pending commit status, or a producer the activity cannot attribute is not
// a pass: such a head keeps today's handling, which re-runs the required
// check with the refresh. A dependency bot's branch is never skipped here:
// its rebase request keeps today's handling (stale_red_bot_rebase.go).
func staleRedOnlyNonRequiredRed(pr github.PullRequest) bool {
	if github.DependencyBotBranch(pr.HeadRef, pr.Author) || !pr.OnlyNonRequiredChecksFailing() {
		return false
	}
	a := pr.CIActivity
	if a == nil || len(a.Required) == 0 || !strings.EqualFold(a.Head, pr.HeadSHA) {
		return false
	}
	for _, name := range a.Required {
		checks := a.ChecksForRequired(name)
		if len(checks) == 0 {
			return false
		}
		for _, c := range checks {
			if c.State != "completed" {
				return false
			}
			switch c.Conclusion {
			case "success", "neutral", "skipped":
			default:
				return false
			}
		}
	}
	return true
}

// baseRefreshStageStore is where the base refresh reads the hive's
// adoption records; tests inject their own.
var baseRefreshStageStore = stagelabels.Shared

// baseRefreshSupersededSkip names why the hive must not update repo#number's
// branch because an open hive adoption copy supersedes it, or "" when none
// does (stagelabels.Store.BaseSyncSupersededBy, hivecommons/hive#23328). It
// is read from the stage record, not the labels: the original may sit at
// 072, which the stale-red refresh otherwise lets through. The stale-red
// and the missing-check base refresh share it.
func baseRefreshSupersededSkip(repo string, number int) string {
	if baseRefreshStageStore().BaseSyncSupersededBy(repo, number) > 0 {
		return "superseded-by-adoption-copy"
	}
	return ""
}

// baseRefreshBranchOwnerSkip names why the hive must not update pr's branch
// itself, or "" when it may: the head or base is unknown, the branch is a
// fork's with "allow edits by maintainers" off, or something else owns the
// branch sync (a dependency bot rebases its own branch, 072's contributor
// hive pushes there, 074's adoption recovery owns it). The stale-red and the
// missing-check base refresh share it; the stale-red refresh lets 072
// through (staleRedRefreshSkip), and asks a dependency bot to rebase its
// branch instead of updating it (stale_red_bot_rebase.go).
func baseRefreshBranchOwnerSkip(pr github.PullRequest) string {
	switch {
	case strings.TrimSpace(pr.HeadSHA) == "" || strings.TrimSpace(pr.BaseRef) == "":
		return "head-or-base-unknown"
	case pr.FromFork && !pr.MaintainerCanModify:
		return "fork-not-editable"
	case github.DependencyBotBranch(pr.HeadRef, pr.Author):
		return "dependency-bot-branch"
	case hasLabel(pr.Labels, stagelabels.ReturnedToContributor.Label()):
		return "returned-to-contributor"
	case hasLabel(pr.Labels, stagelabels.AdoptedByHive.Label()):
		return "adopted-by-hive"
	}
	return ""
}

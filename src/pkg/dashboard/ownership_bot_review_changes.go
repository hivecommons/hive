package dashboard

import (
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/review/pipeline"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// OwnershipReasonBotPRReviewChanges: another bot's PR whose current head the
// hive's review returned for changes, and whose fix the review dispatcher
// withheld because that bot owns the branch. Nobody in the hive will move it:
// the fixer never pushes to another bot's branch, and the bot only pushes
// when it regenerates the PR.
const OwnershipReasonBotPRReviewChanges = "bot_pr_review_changes"

// botPRReviewChangesReason is the decision's reason, written for the repo's
// maintainers rather than for one viewer.
const botPRReviewChangesReason = "Hive's review asked for changes on a bot's PR, and the hive will not push fixes to it. The repo's maintainers decide: close it, or wait for the bot's next version."

// OwnershipReasonBotPRReviewRerun: the same PR, but a required check on its
// current head failed or timed out. The failure need not be the change's (a
// registry or network flake fails a build before it starts), and a re-run
// is a step a person can take on another bot's branch where the hive will
// not, so the row asks for one before a close.
const OwnershipReasonBotPRReviewRerun = "bot_pr_review_rerun"

func init() {
	ownershipReasonVerbs[OwnershipReasonBotPRReviewChanges] = OwnershipVerbReview
	ownershipReasonVerbs[OwnershipReasonBotPRReviewRerun] = OwnershipVerbReview
}

// botPRReviewRerunReason is the re-run decision's reason, naming the failed
// required check and, when its run is known, the command that re-runs the
// run's failed jobs.
func botPRReviewRerunReason(repo string, failed botPRFailedCheck) string {
	check := "a required check"
	if name := ciReportingCheckLabel(failed.name); name != "" {
		check = "the required check `" + name + "`"
	}
	rerun := "re-run it"
	if failed.runID > 0 {
		rerun += " (`gh run rerun " + strconv.FormatInt(failed.runID, 10) + " --failed" + ghRepoFlag(repo) + "`)"
	}
	return "Hive's review on this bot's PR waits on " + check + ", which failed. If the failure isn't caused by the change, " + rerun + "; otherwise close it or wait for the bot's next version."
}

// botPRReviewChangesOwnership is the your-turn decision for another bot's PR
// the hive's review returned for changes. It reads two structured records
// for the PR's current head: the review dispatcher's withheld fix with the
// other-bot exclusion (otherBotFixWithheld), which already accounts for
// review.bot_authors, and the head's newest review verdict, which must be
// changes_requested.
//
// The head's required checks pick the ask (botPRRequiredCheckState): one
// still queued or running, and not stuck, is CI's to finish, so it is not
// your turn (a person's re-run in progress included); one that failed or
// timed out asks for a re-run first; otherwise the maintainers close it or
// wait.
//
// A person's answer on the head or a hold release does not move it off the
// list. An instruction answer is never carried out on another bot's branch
// (the dispatcher withholds that fix too), a release applies only to a
// requires_human or reject hold, never to changes_requested, and the merge
// classifier's review gate reads neither: the head still waits for the
// repo's maintainers to close it or for the bot's next version.
//
// What does move it is a required check that was red when the verdict
// arrived and has passed since: the review planner asks the head once more
// (review.FixDispatchExcludedRevisitCheckRecovered, at most once per head),
// so a person's re-run that passes reaches a reviewer instead of waiting
// here. An approve takes the PR off the list into its normal lane; a second
// changes_requested leaves this row as it is. While the check is still red
// the row stays bot_pr_review_rerun.
func (e ownershipEnv) botPRReviewChangesOwnership(pr github.PullRequest) (Ownership, bool) {
	head := strings.TrimSpace(pr.HeadSHA)
	if head == "" || !e.otherBotFixWithheld(pr) {
		return Ownership{}, false
	}
	// The merge sweeps already read a trusted bot's review verdict as
	// advisory (auto_merge.trusted_bot_skip_review), so it parks nothing.
	if e.trustedBotReviewAdvisory != nil && e.trustedBotReviewAdvisory(pr.Repo, pr.Author) {
		return Ownership{}, false
	}
	current, _ := pipeline.HeadVerdict(e.reviewVerdicts, github.ReviewQueueEntry{Repo: pr.Repo, Number: pr.Number, HeadSHA: head})
	if current == nil || !review.SameHeadSHA(current.HeadSHA, head) || current.Verdict != review.VerdictChangesRequested {
		return Ownership{}, false
	}
	failed, pending := botPRRequiredCheckState(pr, e.now)
	switch {
	case pending:
		return Ownership{}, false
	case failed.name != "":
		return yourTurn(OwnershipReasonBotPRReviewRerun, botPRReviewRerunReason(pr.Repo, failed)), true
	}
	return yourTurn(OwnershipReasonBotPRReviewChanges, botPRReviewChangesReason), true
}

// botPRFailedCheck is a required check that failed on the head, with its
// Actions run when the check's own link names one.
type botPRFailedCheck struct {
	name  string
	runID int64
}

// botPRRequiredCheckState reads the required checks on pr's current head
// from the CI evidence the snapshot already holds (pr.CIActivity: the latest
// check runs and, when they were read, commit statuses, with the base's
// required set). The set is the base's own policy or, when that could not
// be read, the operator's auto_merge.required_checks list: RequiredKnown is
// not required, the config list is a fair stand-in for a display row.
//
// pending is any required check queued or in progress whose start is known
// and within the stage tracker's stuck threshold (trackerCheckStuckAfter),
// so the inbox and the CI track agree on what is stuck. A check past it, one
// with no start time, and a "waiting" check (a deployment approval, which
// only a person moves) never hide the row: a job no runner will take or an
// expected context that never reports would otherwise keep the PR out of
// Your turn for good. A pending commit status is aged from when it was
// posted.
//
// failed is the first required check, by name, that completed failure or
// timed_out, the conclusions the merge-request relay refuses; a cancelled,
// stale or action_required check is red but not failed. A head with no
// evidence or an empty required set reports neither.
func botPRRequiredCheckState(pr github.PullRequest, now time.Time) (failed botPRFailedCheck, pending bool) {
	a := pr.CIActivity
	if a == nil || strings.TrimSpace(pr.HeadSHA) == "" || !strings.EqualFold(strings.TrimSpace(a.Head), strings.TrimSpace(pr.HeadSHA)) {
		return botPRFailedCheck{}, false
	}
	stuckAfter := trackerCheckStuckAfter()
	for _, name := range a.Required {
		for _, check := range a.ChecksForRequired(name) {
			switch check.State {
			case "queued", "in_progress", "pending", "requested":
				if check.Since != nil && now.Sub(*check.Since) <= stuckAfter {
					pending = true
				}
			case "completed":
				if (check.Conclusion == "failure" || check.Conclusion == "timed_out") && failed.name == "" {
					failed = botPRFailedCheck{name: name, runID: actionsRunID(pr.URL, check.URL)}
				}
			}
		}
	}
	return failed, pending
}

// actionsRunID is the workflow run a check's link names, read only from a
// link under the PR's own repository (<repo>/actions/runs/<id>/...), so a
// link another App set cannot point the command at a run elsewhere. It is 0
// when the link is not one.
func actionsRunID(prURL, checkURL string) int64 {
	base := ciReportingRepoBase(prURL)
	rest, ok := strings.CutPrefix(strings.TrimSpace(checkURL), base+"/actions/runs/")
	if base == "" || !ok {
		return 0
	}
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	if end < len(rest) && rest[end] != '/' && rest[end] != '?' && rest[end] != '#' {
		return 0
	}
	id, err := strconv.ParseInt(rest[:end], 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

// otherBotFixWithheld reports whether the review dispatch state holds a
// withheld fix for pr's current head because another bot owns the branch
// (review.FixDispatchExcludedOtherBotAuthor), matched by repo, number and
// head the way the review pipeline matches them, and nothing since says the
// hive owns the fix after all. A withheld record stays for its head until
// the head changes or the PR closes, so it does not count once the PR is
// adopted in place (`stage/074-adopted-by-hive`: the fixer pushes there) or
// while a fix for the head is pending in the dispatch state. A record
// written before the exclusion code was kept counts when it cites
// review.bot_authors, the setting only the other-bot refusal records.
func (e ownershipEnv) otherBotFixWithheld(pr github.PullRequest) bool {
	head := strings.TrimSpace(pr.HeadSHA)
	if head == "" || labelSet(pr.Labels)[strings.ToLower(stagelabels.AdoptedByHive.Label())] {
		return false
	}
	for _, f := range e.reviewSwarm.dispatch.Fixes {
		if f.Number == pr.Number && pipeline.SameRepo(f.Repo, pr.Repo) && review.SameHeadSHA(f.HeadSHA, head) {
			return false
		}
	}
	for _, w := range e.reviewSwarm.dispatch.Withheld {
		if w.Number != pr.Number || !pipeline.SameRepo(w.Repo, pr.Repo) || !review.SameHeadSHA(w.HeadSHA, head) {
			continue
		}
		switch strings.TrimSpace(w.Excluded) {
		case review.FixDispatchExcludedOtherBotAuthor:
			return true
		case "":
			if w.Setting == review.WithheldFixBotSetting {
				return true
			}
		}
	}
	return false
}

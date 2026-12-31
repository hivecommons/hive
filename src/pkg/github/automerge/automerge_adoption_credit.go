package automerge

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/crux/prosefilter"
	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/config"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The copy of a branch no worker may push the fix to (hivecommons/hive#28951).

// errCreditLinesStay is a head whose commits cannot be replayed at all: the same
// commits give the same answer every time.
var errCreditLinesStay = errors.New("they credit an AI tool and cannot be replayed without the lines")

// prCommitListMax is how many commits of a pull request GitHub lists at most. A
// longer one never lists its head.
const prCommitListMax = 250

// dropAdoptionCreditLines replays obs's commits without the message lines that
// credit an AI tool and returns the new tip and how many lines went. Files,
// authors, dates, sign-offs and every other line stay. A head with no such line
// is not replayed: the answer is "" and 0. One that has them and cannot be
// replayed is an error, because its copy would fail the same check.
func (c *Engine) dropAdoptionCreditLines(ctx context.Context, obs stageObservation) (string, int, error) {
	commits, err := c.adoptionCommits(ctx, obs)
	if err != nil {
		return "", 0, err
	}
	lines := 0
	for _, rc := range commits {
		_, n := prosefilter.StripAIAttribution(rc.GetCommit().GetMessage())
		lines += n
	}
	if lines == 0 {
		return "", 0, nil
	}
	tip, _, err := c.replayAdoptionCommits(ctx, obs, func(msg string, _ bool) string {
		clean, _ := prosefilter.StripAIAttribution(msg)
		return clean
	})
	if err == nil && tip == "" && commits[len(commits)-1].GetSHA() != obs.HeadSHA && len(commits) < prCommitListMax {
		// The branch moved while it was read: the next try sees the new head.
		err = fmt.Errorf("commits of %s: the list ends at %s", shortSHA(obs.HeadSHA), shortSHA(commits[len(commits)-1].GetSHA()))
	} else if err == nil && tip == "" {
		err = fmt.Errorf("commits of %s: %w", shortSHA(obs.HeadSHA), errCreditLinesStay)
	}
	return tip, lines, err
}

// adoptionCreditBody says in the copy's body what changed on its commits.
// AdoptionPRBody words a replayed head as re-signed, which this one is not.
func adoptionCreditBody(body string, lines int, tip string) string {
	if lines == 0 {
		return body
	}
	return strings.Replace(body, ", re-signed as `"+shortSHA(tip)+"` (content unchanged, `Signed-off-by` added).",
		", now `"+shortSHA(tip)+"`: the lines crediting an AI tool are out of its commit messages; files, authors, dates and sign-offs are unchanged.", 1)
}

// unwritableCopyRefused reads the guards again that the dashboard read before it
// asked for the copy, on what the engine sees now, and says which one refuses it.
// Without this a security flag set in between would stay on the original, and the
// copy, a new pull request, would not have it. The fork takeover does the same
// (forkRehomeSupersedeEligible).
func (c *Engine) unwritableCopyRefused(obs stageObservation, rec stagelabels.Record, policy StageLabelPolicy) string {
	switch {
	case !policy.Adoption || policy.maintainerPolicy() != config.AdoptionMaintainerPolicyAdopt:
		return "the adoption policy"
	case adoptionFromFork(obs):
		return "a fork"
	case rec.WorkerTakeover.Head != "" && rec.WorkerTakeover.Head != obs.HeadSHA:
		return "a new head"
	case obs.AuthorKind == authorkind.Human:
		return "a person wrote it by hand"
	case obs.Detail.Role == stagelabels.RoleUntrusted || obs.Detail.Role == stagelabels.RoleNewcomer:
		return "an author the lanes do not trust"
	case obs.Detail.SentinelAlert || c.sentinelLabelPresent(obs.Labels):
		return "a security flag"
	case adoptionBlocked(obs.Labels) != "" || c.isHeld(obs.Labels):
		return "a hold"
	case verdictNeedsHuman(obs.Detail):
		return "the review asks a person"
	}
	return ""
}

// copyAlreadyOpen reports an open pull request that already carries obs on: one
// whose body says it supersedes obs, or one that closes the same issue
// (adoptionCoveringPRIn). A person's or the hive's counts, and so does one by a
// worker the hive handed obs to. Nobody else's text keeps the hive from going on.
// An unreadable list reads as none.
func (c *Engine) copyAlreadyOpen(ctx context.Context, obs stageObservation, rec stagelabels.Record, policy StageLabelPolicy) (int, bool) {
	prs, skip, err := c.openPullRequests(ctx, obs.Owner, obs.Repo, nil)
	if err != nil || skip != "" {
		c.debug("stage labels: open PRs unreadable; not checking for a copy", "repo", obs.Display, "pr", obs.Number, "skip", skip, "error", err)
		return 0, false
	}
	appLogin := strings.TrimSpace(c.transport.AppBotLogin())
	for _, other := range prs {
		if other.GetNumber() == obs.Number || other.GetHead().GetRef() == adoptBranchPrefix+strconv.Itoa(obs.Number) || !hgithub.PRSupersedes(other.GetBody(), obs.Number) {
			continue
		}
		login := other.GetUser().GetLogin()
		handed := slices.ContainsFunc(rec.FixAttempts, func(a stagelabels.FixAttempt) bool { return a.SameWorker(login) })
		if handed || c.coveringPRTrust(other, policy, appLogin) != "" {
			return other.GetNumber(), true
		}
	}
	cover, covered := c.adoptionCoveringPRIn(prs, obs, policy)
	return cover.Number, covered
}

// coveringCopyLanded reads the pull request that kept this head from being
// copied before, and says so when it is merged: its change is on the base, and a
// copy would bring it a second time. "" when there was none or it is not merged.
func (c *Engine) coveringCopyLanded(ctx context.Context, obs stageObservation, rec stagelabels.Record) (string, error) {
	n := rec.CopyOutcomeOf(obs.HeadSHA).CoveredBy
	if n <= 0 {
		return "", nil
	}
	pr, _, err := c.gh.PullRequests.Get(ctx, obs.Owner, obs.Repo, n)
	if err != nil {
		return "", err
	}
	if !pr.GetMerged() {
		return "", nil
	}
	return fmt.Sprintf("#%d, which carried this change on, is merged", n), nil
}

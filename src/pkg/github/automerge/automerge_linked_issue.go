package automerge

// Linked-issue gate. A maintainer parks work on the ISSUE, not on each PR
// that closes it, yet every lane decided from the PR's own labels: a PR
// whose body closes a held issue merged anyway (projectbluefin/utah#874,
// "Fixes #551", while #551 waited on a maintainer's test). Each lane now
// reads every open same-repo issue the PR closes or refers to ("Refs #605"),
// once the head is otherwise ready to merge. An issue only a commit message on
// the head closes counts as one the PR closes. It refuses while an issue the PR
// closes is blocked, held or parked on a person, and while one it only refers
// to is parked on a person. No state is kept: removing the label lets the
// next sweep merge.
//
// A hold or a block stops only a PR that closes the issue
// (hivecommons/hive#27631): a PR that names another issue after "Refs" does
// not end that issue, so the issue's hold is not the PR's, and parking the PR
// for it asked a person to decide something the row gave no way to answer. A
// block that only waits on a pull request (hive/waiting-on-pr) stops nothing
// either: the hive lifts it by itself when that pull request merges.
//
// A park asks a person to decide, and that person often answers on the PR
// that closes the issue rather than on the issue (`/hive decision approve`,
// a GitHub Approve, the dashboard's Approve). That answer, bound to the PR's
// current head, releases the park for this PR; otherwise the PR-side
// decision and the issue-side park deadlock until someone removes the
// issue's label by hand (hivecommons/hive#22569). A filed-for-help park
// answers the same way (hivecommons/hive#27010). A hold is never released
// this way: it is not a question awaiting an answer.

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

const (
	linkedIssueReasonCheck               = prstage.LinkedIssueReasonCheck
	linkedIssueReasonHoldPrefix          = prstage.LinkedIssueReasonHoldPrefix
	linkedIssueReasonNeedsDecisionPrefix = prstage.LinkedIssueReasonNeedsDecisionPrefix
)

// linkedIssueParkLabels park an issue on a person's decision: the issue
// parking stage, its retired spellings (still read as the decision bucket
// until migrated) and needs-human.
var linkedIssueParkLabels = append([]string{
	config.DefaultNeedsDecisionLabel,
	config.PRNeedsDecisionStageLabel,
	config.DefaultNeedsHumanLabel,
}, config.LegacyNeedsDecisionLabels...)

// filedForHelpReleased reports whether project.filed_for_help_release_after,
// read through the transport, hands an issue filed at createdAt back to its
// filer (hivecommons/hive#23105). A transport without the setting never
// releases.
func (c *Engine) filedForHelpReleased(createdAt time.Time) bool {
	t, ok := c.transport.(interface {
		FiledForHelpRelease() (bool, time.Duration)
	})
	if !ok {
		return false
	}
	off, after := t.FiledForHelpRelease()
	return hgithub.FiledForHelpReleased(off, after, createdAt, c.clock())
}

// withoutOwnClaimLabel returns issue without its hive/claimed-by-human label
// when the claim behind the label is the one the hive keeps for pull request
// prFullRepo#prNumber itself (hgithub.Client.IssueClaimHeldForPR): a relay
// finished the issue with that pull request, so nobody else holds the issue.
// Every other taker is still counted by hgithub.FiledForHelpTakenBy. Any doubt
// returns the issue unchanged, and a failed read is an error, on which the
// caller refuses the merge this tick.
func (c *Engine) withoutOwnClaimLabel(ctx context.Context, issue *gh.Issue, issueRepo, prFullRepo string, prNumber int) (*gh.Issue, error) {
	human := func(l *gh.Label) bool { return claims.IsClaimedByHumanLabel(strings.TrimSpace(l.GetName())) }
	if issue == nil || !slices.ContainsFunc(issue.Labels, human) {
		return issue, nil
	}
	t, ok := c.transport.(interface {
		IssueClaimHeldForPR(ctx context.Context, repo string, number int, prRepo string, prNumber int, now time.Time) (bool, error)
	})
	if !ok {
		return issue, nil
	}
	own, err := t.IssueClaimHeldForPR(ctx, issueRepo, issue.GetNumber(), prFullRepo, prNumber, c.clock())
	if err != nil {
		return nil, fmt.Errorf("reading who claimed filed-for-help issue %s#%d: %w", issueRepo, issue.GetNumber(), err)
	}
	if !own {
		return issue, nil
	}
	// A copy: the caller still reads the issue's own labels for holds.
	rest := *issue
	rest.Labels = slices.DeleteFunc(slices.Clone(issue.Labels), human)
	return &rest, nil
}

// filedForHelpContested reports whether someone other than the filer has
// taken mark's filed-for-help issue (owner/repo#N, its body already read): a
// claim, or another open pull request (hgithub.FiledForHelpTakenBy). When
// nobody has, the filer's pull request is released on its own — the park
// exists to hold it for whoever takes the issue, and with no taker that hold
// is an owner's rubber stamp (hivecommons/hive#26992). A target that does not
// parse keeps the park: the release is the new behaviour, so on any doubt the
// gate parks exactly as it did before. A timeline that cannot be read is an
// error: the caller refuses the merge this tick (hivecommons/hive#27005). The
// gated pull request is skipped only in its own repository (prFullRepo): a
// marked target in another repository can carry a competing pull request with
// the same number, and it is a taker, not the gated PR (hivecommons/hive#27005).
func (c *Engine) filedForHelpContested(ctx context.Context, mark hgithub.FiledForHelpMark, prFullRepo string, prNumber int) (bool, error) {
	repoRef, num, ok := strings.Cut(strings.TrimSpace(mark.Target), "#")
	owner, name, ok2 := strings.Cut(repoRef, "/")
	n, err := strconv.Atoi(num)
	if !ok || !ok2 || err != nil || n <= 0 || mark.Issue == nil {
		return true, nil
	}
	skipRepo := ""
	if strings.EqualFold(owner+"/"+name, prFullRepo) {
		skipRepo = prFullRepo
	}
	issue, err := c.withoutOwnClaimLabel(ctx, mark.Issue, owner+"/"+name, prFullRepo, prNumber)
	if err != nil {
		return true, err
	}
	who, err := hgithub.FiledForHelpTakenBy(ctx, c.gh, owner, name, issue, mark.Filer, c.transport.AppBotLogin(), skipRepo, prNumber, c.logger)
	return who != "", err
}

// filedForHelpGate runs before merge admission, not only once CI is green.
// A new head does not remove the marker on the issue. When nobody else has
// taken the issue, the gate stands down: the filer's PR proceeds to review
// and merge without an owner's approve (hivecommons/hive#26992). Every
// marked target must be untaken before it does: the PR can name several
// issues it filed for help, and one that the PR does not close is no other
// gate's business, so standing down on the first untaken target would merge
// over a contested later one (hivecommons/hive#27005). While someone else
// has taken the issue, a person's decision bound to the PR's current head
// (a GitHub Approve, the dashboard's Approve, `/hive decision approve` —
// humanDecisionForHead) lifts the park for that PR alone
// (hivecommons/hive#27010), and project.filed_for_help_release_after
// releases it as the claim gate does. A hold or blocked label on a marked
// target stops the merge on both paths, taken or untaken: this gate resolves
// targets the linked-issue gate never reads (a title or a plain mention), so
// their labels are checked here (filedForHelpTargetHold: a hold on it is
// never released, by a decision or by the untaken release).
func (c *Engine) filedForHelpGate(ctx context.Context, owner, repo string, pr *gh.PullRequest) (string, error) {
	app := c.transport.AppBotLogin()
	text := pr.GetTitle() + "\n" + pr.GetBody()
	if app == "" || !strings.EqualFold(app, pr.GetUser().GetLogin()) || !strings.Contains(text, "#") {
		return "", nil
	}
	fullRepo := owner + "/" + repo
	agent := sync.OnceValue(func() string {
		return hgithub.PROpeningAgent(fullRepo, pr.GetNumber(), pr.GetUser().GetLogin(), pr.GetBody(), app)
	})
	// With the usual relay trailer, look up the authoritative audit entry
	// only if a target is marked. With trailers disabled, the audit entry
	// distinguishes an agent's PR from other uses of the App.
	if meta, _ := hgithub.ParseAttributionTrailer(pr.GetBody()); meta.Agent == "" && agent() == "" {
		return "", nil
	}
	marks, err := hgithub.PRFiledForHelpMarks(hgithub.WithRESTCaller(ctx, "hive:automerge_linked_issue"), c.gh, fullRepo, text, agent, c.filedForHelpReleased)
	if err != nil {
		return linkedIssueReasonCheck, err
	}
	decision := sync.OnceValues(func() (string, bool) {
		return c.humanDecisionForHead(ctx, owner, repo, pr.GetNumber(), pr.GetHead().GetSHA())
	})
	for _, mark := range marks {
		contested, err := c.filedForHelpContested(hgithub.WithRESTCaller(ctx, "hive:automerge_linked_issue"), mark, fullRepo, pr.GetNumber())
		if err != nil {
			return linkedIssueReasonCheck, err
		}
		if contested {
			// The owner often answers the park on the PR rather than on the
			// issue (hivecommons/hive#27010): an approve bound to this head
			// lifts the filed-for-help park for this PR alone. The marker on
			// the issue stays, so the claim gates and any other PR still read
			// it. This gate resolves targets the linked-issue gate never
			// reads (a title or a plain mention), so the target's own labels
			// are checked before the lift: a hold or blocked label on it is
			// a hold, not a question, and no decision releases it.
			if decidedBy, decided := decision(); decided {
				reason, err := c.filedForHelpTargetHold(ctx, mark.Target)
				if err != nil {
					return linkedIssueReasonCheck, err
				}
				if reason != "" {
					return reason, nil
				}
				c.info("automerge: a person's decision on this PR's head lifts the filed-for-help park", "repo", fullRepo, "pr", pr.GetNumber(), "issue", mark.Target, "filer", mark.Filer, "head", pr.GetHead().GetSHA(), "decided_by", decidedBy)
				continue
			}
			return prstage.FiledForHelpReasonPrefix + mark.Target + ":" + mark.Filer, nil
		}
		// Nobody took the target, so the park stands down for it — but the
		// target's own hold or blocked label still stops the merge. This
		// gate resolves targets the linked-issue gate never reads (a title
		// or a plain mention), so without this check the untaken release
		// would merge the filer's PR over a hold the owner put on the issue
		// (hivecommons/hive#27005).
		reason, err := c.filedForHelpTargetHold(ctx, mark.Target)
		if err != nil {
			return linkedIssueReasonCheck, err
		}
		if reason != "" {
			return reason, nil
		}
		c.info("automerge: nobody else took the filed-for-help issue; releasing the filer's pull request",
			"repo", fullRepo, "pr", pr.GetNumber(), "issue", mark.Target, "filer", mark.Filer)
	}
	return "", nil
}

// filedForHelpTargetHold refuses the merge when the marked target itself is
// blocked or held: both the decision lift and the untaken release read it.
// filedForHelpGate resolves targets from the PR's title and
// plain mentions too (PRFiledForHelpTarget), issues the linked-issue gate
// never reads, so their labels are checked here before a decision on the PR
// lifts the park (hivecommons/hive#27010) and before an untaken target
// releases it (hivecommons/hive#26992): a hold is not a question awaiting
// an answer, and neither an approve nor the release may merge over it. The
// target's park labels
// need no check of their own — the same decision that lifts the
// filed-for-help park releases them, as it does in the linked-issue gate. A
// target that vanished or closed since PRFiledForHelpTarget read it lifts
// (the marker bound an open issue); any other read error fails closed.
func (c *Engine) filedForHelpTargetHold(ctx context.Context, target string) (string, error) {
	repo, num, ok := strings.Cut(target, "#")
	if !ok {
		return "", nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 || owner == "" || name == "" {
		return "", nil
	}
	issue, _, err := c.gh.Issues.Get(hgithub.WithRESTCaller(ctx, "hive:automerge_linked_issue"), owner, name, n)
	if err != nil {
		if isGitHubStatus(err, http.StatusNotFound) || isGitHubStatus(err, http.StatusGone) {
			return "", nil
		}
		return "", fmt.Errorf("reading filed-for-help target %s: %w", target, err)
	}
	if issue.IsPullRequest() || !strings.EqualFold(issue.GetState(), "open") {
		return "", nil
	}
	if kind, label := c.linkedIssueBlock(labelNames(issue.Labels)); kind == linkedIssueReasonHoldPrefix {
		return prstage.LinkedIssueReason(kind, n, label), nil
	}
	return "", nil
}

// linkedIssueBlock returns the reason kind and label that stop a merge.
// Blocked, configured holds, hive-pause labels and Prow do-not-merge labels
// outrank a park and cannot be released by approving the PR.
func (c *Engine) linkedIssueBlock(labels []string) (string, string) {
	for _, label := range labels {
		lower := strings.ToLower(strings.TrimSpace(label))
		if lower == "blocked" || lower == "do-not-merge" || strings.HasPrefix(lower, "do-not-merge/") || c.isHeld([]string{label}) {
			return linkedIssueReasonHoldPrefix, strings.TrimSpace(label)
		}
	}
	if label := linkedIssueParkLabel(labels); label != "" {
		return linkedIssueReasonNeedsDecisionPrefix, label
	}
	return "", ""
}

// labelsHoldingPR drops `blocked` from an issue's labels when the issue also
// carries hive/waiting-on-pr: the blocked sweep keeps that label on only while
// `blocked` is the issue's one park label and the block waits on a single open
// pull request, and lifts the block by itself when that pull request merges or
// closes. Holding a pull request for such a block deadlocks both when the
// issue waits on that very pull request (hivecommons/hive#27066), and when it
// waits on another one it parks an approved, green pull request on a person
// who has nothing to decide (hivecommons/hive#27631). Every other label still
// counts, and so does `blocked` without hive/waiting-on-pr.
func labelsHoldingPR(labels []string) []string {
	if !hasLabelFold(labels, hgithub.WaitingOnPRLabel) {
		return labels
	}
	return slices.DeleteFunc(slices.Clone(labels), func(label string) bool {
		return strings.EqualFold(strings.TrimSpace(label), hgithub.BlockedLabel)
	})
}

// linkedIssueGate refuses a merge while an open issue in the PR's own repo
// that the PR body or a commit message on its head closes is blocked, held or
// parked, or one the body only refers to is parked. The reason
// (`linked-issue:hold:#N:<label>` / `linked-issue:needs-decision:#N:<label>`)
// routes the PR to 085 naming the issue and label. It then runs
// closingKeywordPRGate: a closing keyword that names an open pull request
// refuses with `closing-keyword-targets-pr:#N`. Closed issues, closed pull
// requests and other repositories' issues never hold the PR, nor does a
// number GitHub reports missing (404/410). Any other read error fails closed with
// linkedIssueReasonCheck: no merge this tick. Lanes call it only for a
// head that would otherwise merge, so it costs one issue GET per linked
// issue per merge-ready PR.
func (c *Engine) linkedIssueGate(ctx context.Context, owner, repo string, pr *gh.PullRequest) (string, error) {
	fullRepo := owner + "/" + repo
	caller := hgithub.WithRESTCaller(ctx, "hive:automerge_linked_issue")
	readThisTick := map[int]bool{}
	decision := sync.OnceValues(func() (string, bool) {
		return c.humanDecisionForHead(ctx, owner, repo, pr.GetNumber(), pr.GetHead().GetSHA())
	})
	closing := contributorLaneLinkedIssues(pr.GetBody(), fullRepo)
	for _, n := range closing {
		issue, _, err := c.gh.Issues.Get(caller, owner, repo, n)
		if err != nil {
			if isGitHubStatus(err, http.StatusNotFound) || isGitHubStatus(err, http.StatusGone) {
				c.noteCreditIssue(owner, repo, n, nil)
				c.noteClosingTarget(owner, repo, n, nil)
				readThisTick[n] = false
				continue
			}
			return linkedIssueReasonCheck, fmt.Errorf("reading linked issue %s#%d: %w", fullRepo, n, err)
		}
		c.noteCreditIssue(owner, repo, n, issue)
		c.noteClosingTarget(owner, repo, n, issue)
		readThisTick[n] = isOpenPullRequest(issue)
		if issue.IsPullRequest() || !strings.EqualFold(issue.GetState(), "open") {
			continue
		}
		if filer := hgithub.ParseFiledForHelpMarker(issue.GetBody()); filer != "" {
			agent := hgithub.PROpeningAgent(fullRepo, pr.GetNumber(), pr.GetUser().GetLogin(), pr.GetBody(), c.transport.AppBotLogin())
			if strings.EqualFold(filer, agent) && !c.filedForHelpReleased(issue.GetCreatedAt().Time) {
				// The park holds the filer's PR for whoever takes the
				// issue. With no taker (no claim, no other open PR) there
				// is nobody to hold it for, so the PR is released on its
				// own and only the issue's own gates below still apply
				// (hivecommons/hive#26992).
				taken, err := c.withoutOwnClaimLabel(caller, issue, fullRepo, fullRepo, pr.GetNumber())
				if err != nil {
					return linkedIssueReasonCheck, err
				}
				who, err := hgithub.FiledForHelpTakenBy(caller, c.gh, owner, repo, taken, filer, c.transport.AppBotLogin(), fullRepo, pr.GetNumber(), c.logger)
				if err != nil {
					return linkedIssueReasonCheck, err
				}
				if who != "" {
					// The same answer the linked-issue park below takes: an
					// approve bound to this PR's head is the owner answering
					// on the PR, and lifts the filed-for-help park for this
					// PR while the issue is taken (hivecommons/hive#27010).
					// The issue's own gates below still apply, so a hold on
					// it is never released this way.
					if decidedBy, decided := decision(); decided {
						c.info("automerge: a person's decision on this PR's head lifts the filed-for-help park", "repo", fullRepo, "pr", pr.GetNumber(), "issue", n, "filer", filer, "head", pr.GetHead().GetSHA(), "decided_by", decidedBy)
					} else {
						c.info("automerge: filed-for-help issue taken by another; holding the filer's pull request",
							"repo", fullRepo, "pr", pr.GetNumber(), "issue", n, "filer", filer, "taken_by", who)
						return fmt.Sprintf("%s%s#%d:%s", prstage.FiledForHelpReasonPrefix, fullRepo, n, filer), nil
					}
				} else {
					c.info("automerge: nobody else took the filed-for-help issue; releasing the filer's pull request",
						"repo", fullRepo, "pr", pr.GetNumber(), "issue", n, "filer", filer)
				}
			}
		}
		if kind, label := c.linkedIssueBlock(labelsHoldingPR(labelNames(issue.Labels))); kind != "" {
			if kind == linkedIssueReasonNeedsDecisionPrefix {
				if decidedBy, decided := decision(); decided {
					c.info("automerge: a person's decision on this PR's head releases the linked issue's park", "repo", fullRepo, "pr", pr.GetNumber(), "issue", n, "label", label, "head", pr.GetHead().GetSHA(), "decided_by", decidedBy)
					continue
				}
			}
			reason := prstage.LinkedIssueReason(kind, n, label)
			c.info("automerge: linked issue blocks merge", "repo", fullRepo, "pr", pr.GetNumber(), "issue", n, "label", label, "reason", reason)
			return reason, nil
		}
	}
	// Filed-for-help stays a closing-only marker, and so does a hold: an issue
	// the PR only refers to stops it for a park alone.
	// An issue a commit message on the head closes is closed by the merge just
	// as one the body closes, whether the body only refers to it or never
	// names it, so its hold counts too (hivecommons/hive#27685).
	fromCommits, err := c.commitOnlyClosedIssues(ctx, owner, repo, pr, closing)
	if err != nil {
		return linkedIssueReasonCheck, err
	}
	issues := slices.Clone(fromCommits)
	for _, n := range referencedOnlyIssues(pr.GetBody(), fullRepo, closing) {
		if !slices.Contains(issues, n) {
			issues = append(issues, n)
		}
	}
	if reason, err := c.referencedIssueReason(ctx, owner, repo, pr.GetNumber(), issues, fromCommits, readThisTick, decision); err != nil || reason != "" {
		return reason, err
	}
	// A closing keyword that names an open pull request (in the body, or in
	// a commit message on the head) would close that PR on merge
	// (hivecommons/hive#15025); the issues read above are not read again.
	return c.closingKeywordPRGate(ctx, owner, repo, pr, readThisTick)
}

// commitOnlyClosedIssues returns the repo numbers the commit messages on the
// PR's head close that are not among bodyClosing, without duplicates. It is
// empty when the commit scan is off or the PR's base is not the default
// branch, where GitHub closes nothing. A number the body says stays open is
// left out: closingKeywordPRGate refuses that merge with the reason the author
// can act on, and once it is fixed the merge no longer closes the issue.
func (c *Engine) commitOnlyClosedIssues(ctx context.Context, owner, repo string, pr *gh.PullRequest, bodyClosing []int) ([]int, error) {
	if !c.scanCommitClosingKeywords || !closingKeywordsApply(pr) {
		return nil, nil
	}
	refs, err := c.commitClosingRefs(ctx, owner, repo, pr)
	if err != nil {
		return nil, err
	}
	staysOpen := hgithub.CommitClosingContradictions(pr.GetBody(), owner+"/"+repo, refs)
	var out []int
	for _, n := range refs {
		if !slices.Contains(bodyClosing, n) && !slices.Contains(staysOpen, n) && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out, nil
}

// referencedOnlyIssues returns the same-repo issues the PR body names after
// a relation word (hgithub.RelatedIssueNumbers) that are not among closing.
func referencedOnlyIssues(body, fullRepo string, closing []int) []int {
	var out []int
	for _, n := range hgithub.RelatedIssueNumbers(body, fullRepo) {
		if !slices.Contains(closing, n) {
			out = append(out, n)
		}
	}
	return out
}

// linkedIssueParkLabel returns the first of labels that parks an issue on a
// person's decision (linkedIssueParkLabels), or "".
func linkedIssueParkLabel(labels []string) string {
	for _, label := range labels {
		if hasLabelFold(linkedIssueParkLabels, label) {
			return strings.TrimSpace(label)
		}
	}
	return ""
}

// referencedIssueReason checks open issues, never PRs, for parks, and the
// ones in closing (the issues the PR closes) for holds as well: a hold or a
// block on an issue the PR only refers to is not the PR's
// (hivecommons/hive#27631). An approval can release a park, but the remaining
// issues are still checked. Missing issues do not block; other read errors do.
// Each number read is recorded in readThisTick (number → open pull request),
// which must be non-nil; a caller with no use for it passes an empty map.
func (c *Engine) referencedIssueReason(ctx context.Context, owner, repo string, number int, issues, closing []int, readThisTick map[int]bool, decision func() (string, bool)) (string, error) {
	fullRepo := owner + "/" + repo
	caller := hgithub.WithRESTCaller(ctx, "hive:automerge_linked_issue")
	for _, n := range issues {
		if n == number {
			continue
		}
		issue, _, err := c.gh.Issues.Get(caller, owner, repo, n)
		if err != nil {
			if isGitHubStatus(err, http.StatusNotFound) || isGitHubStatus(err, http.StatusGone) {
				c.noteClosingTarget(owner, repo, n, nil)
				readThisTick[n] = false
				continue
			}
			return linkedIssueReasonCheck, fmt.Errorf("reading referenced issue %s#%d: %w", fullRepo, n, err)
		}
		c.noteClosingTarget(owner, repo, n, issue)
		readThisTick[n] = isOpenPullRequest(issue)
		if issue.IsPullRequest() || !strings.EqualFold(issue.GetState(), "open") {
			continue
		}
		kind, label := c.linkedIssueBlock(labelsHoldingPR(labelNames(issue.Labels)))
		if kind == linkedIssueReasonHoldPrefix && !slices.Contains(closing, n) {
			// Only referred to: its park labels still count.
			kind, label = "", ""
			if park := linkedIssueParkLabel(labelNames(issue.Labels)); park != "" {
				kind, label = linkedIssueReasonNeedsDecisionPrefix, park
			}
		}
		if kind == "" {
			continue
		}
		if kind == linkedIssueReasonNeedsDecisionPrefix {
			if decidedBy, decided := decision(); decided {
				c.info("automerge: a person's decision on this PR's head releases the referenced issue's park", "repo", fullRepo, "pr", number, "issue", n, "label", label, "decided_by", decidedBy)
				continue
			}
		}
		reason := prstage.LinkedIssueReason(kind, n, label)
		c.info("automerge: referenced issue blocks merge", "repo", fullRepo, "pr", number, "issue", n, "label", label, "reason", reason)
		return reason, nil
	}
	return "", nil
}

// noteCreditIssue hands an issue this gate read (nil for one GitHub reported
// missing) to the transport's merge creditor, so the Co-authored-by trailer
// (hivecommons/hive#14581) costs no second GET for the same issue.
func (c *Engine) noteCreditIssue(owner, repo string, n int, issue *gh.Issue) {
	if mt, ok := c.transport.(mergeCreditTransport); ok {
		mt.MergeCreditor().NoteIssue(owner, repo, n, issue)
	}
}

package automerge

// Linked-issue gate. A maintainer parks work on the ISSUE, not on each PR
// that closes it, yet every lane decided from the PR's own labels: a PR
// whose body closes a held issue merged anyway (projectbluefin/utah#874,
// "Fixes #551", while #551 waited on a maintainer's test). Each lane now
// reads every open same-repo issue the PR closes, once the head is
// otherwise ready to merge, and refuses while one is held or parked on a
// person. An issue the PR only refers to ("Implements … #605") is read for
// the park as well. No state is kept: removing the label lets the next
// sweep merge.
//
// A park asks a person to decide, and that person often answers on the PR
// that closes the issue rather than on the issue (`/hive decision approve`,
// a GitHub Approve, the dashboard's Approve). That answer, bound to the PR's
// current head, releases the park for this PR; otherwise the PR-side
// decision and the issue-side park deadlock until someone removes the
// issue's label by hand (hivecommons/hive#22569). A hold is never released
// this way: it is not a question awaiting an answer.

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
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

// filedForHelpGate runs before merge admission, not only once CI is green.
// Neither approval on the PR nor a new head removes the marker on the issue;
// project.filed_for_help_release_after releases it as the claim gate does.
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
	target, filer, err := hgithub.PRFiledForHelpTarget(hgithub.WithRESTCaller(ctx, "hive:automerge_linked_issue"), c.gh, fullRepo, text, agent, c.filedForHelpReleased)
	if err != nil {
		return linkedIssueReasonCheck, err
	}
	if filer != "" {
		return prstage.FiledForHelpReasonPrefix + target + ":" + filer, nil
	}
	return "", nil
}

// linkedIssueBlock returns the reason kind prefix and the label that blocks
// a PR closing an issue with these labels, or "" when none does. The hold
// family is the engine's own predicate (configured hold substrings and the
// hive's `hive-pause/<id>`) plus prow's do-not-merge(/*), which the issue
// stage engine also reads as a hold; it outranks a park, as on the issue.
func (c *Engine) linkedIssueBlock(labels []string) (string, string) {
	for _, label := range labels {
		lower := strings.ToLower(strings.TrimSpace(label))
		if lower == "do-not-merge" || strings.HasPrefix(lower, "do-not-merge/") || c.isHeld([]string{label}) {
			return linkedIssueReasonHoldPrefix, strings.TrimSpace(label)
		}
	}
	if label := linkedIssueParkLabel(labels); label != "" {
		return linkedIssueReasonNeedsDecisionPrefix, label
	}
	return "", ""
}

// linkedIssueGate refuses a merge while an open issue in the PR's own repo
// that the PR body closes is held or parked, or one it only refers to is
// parked; the reason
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
	decided, decidedBy, decisionRead := false, "", false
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
				return fmt.Sprintf("%s%s#%d:%s", prstage.FiledForHelpReasonPrefix, fullRepo, n, filer), nil
			}
		}
		if kind, label := c.linkedIssueBlock(labelNames(issue.Labels)); kind != "" {
			if kind == linkedIssueReasonNeedsDecisionPrefix {
				if !decisionRead {
					decidedBy, decided = c.humanDecisionForHead(ctx, owner, repo, pr.GetNumber(), pr.GetHead().GetSHA())
					decisionRead = true
				}
				if decided {
					c.info("automerge: a person's decision on this PR's head releases the linked issue's park", "repo", fullRepo, "pr", pr.GetNumber(), "issue", n, "label", label, "head", pr.GetHead().GetSHA(), "decided_by", decidedBy)
					continue
				}
			}
			reason := prstage.LinkedIssueReason(kind, n, label)
			c.info("automerge: linked issue blocks merge", "repo", fullRepo, "pr", pr.GetNumber(), "issue", n, "label", label, "reason", reason)
			return reason, nil
		}
	}
	// A PR that refers to an issue without closing it ("Implements the
	// client side of #605") works on it all the same, so a park on that
	// issue stops the merge too (hivecommons/hive#23793). Only the park is
	// read there: holds and the filed-for-help marker stay with the issues
	// the PR closes.
	referenced := referencedOnlyIssues(pr.GetBody(), fullRepo, closing)
	if reason, err := c.parkedIssueReason(ctx, owner, repo, pr.GetNumber(), pr.GetHead().GetSHA(), referenced); err != nil || reason != "" {
		return reason, err
	}
	// A closing keyword that names an open pull request (in the body, or in
	// a commit message on the head) would close that PR on merge
	// (hivecommons/hive#15025); the issues read above are not read again.
	return c.closingKeywordPRGate(ctx, owner, repo, pr, readThisTick)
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

// parkedIssueReason returns `linked-issue:needs-decision:#N:<label>` for the
// first open issue among issues (in owner/repo) that is parked on a person,
// or "" when none is or a person's decision on this PR's head answers the
// park. Pull requests, closed issues, the PR itself and numbers GitHub
// reports missing never park it; any other read error returns
// linkedIssueReasonCheck with the error.
func (c *Engine) parkedIssueReason(ctx context.Context, owner, repo string, number int, head string, issues []int) (string, error) {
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
				continue
			}
			return linkedIssueReasonCheck, fmt.Errorf("reading referenced issue %s#%d: %w", fullRepo, n, err)
		}
		c.noteClosingTarget(owner, repo, n, issue)
		if issue.IsPullRequest() || !strings.EqualFold(issue.GetState(), "open") {
			continue
		}
		label := linkedIssueParkLabel(labelNames(issue.Labels))
		if label == "" {
			continue
		}
		if decidedBy, decided := c.humanDecisionForHead(ctx, owner, repo, number, head); decided {
			c.info("automerge: a person's decision on this PR's head releases the referenced issue's park", "repo", fullRepo, "pr", number, "issue", n, "label", label, "head", head, "decided_by", decidedBy)
			return "", nil
		}
		reason := prstage.LinkedIssueReason(linkedIssueReasonNeedsDecisionPrefix, n, label)
		c.info("automerge: referenced issue is parked, blocks merge", "repo", fullRepo, "pr", number, "issue", n, "label", label, "reason", reason)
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

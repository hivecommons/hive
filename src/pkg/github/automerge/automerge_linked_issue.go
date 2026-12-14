package automerge

// Linked-issue gate. A maintainer parks work on the ISSUE, not on each PR
// that closes it, yet every lane decided from the PR's own labels: a PR
// whose body closes a held issue merged anyway (projectbluefin/utah#874,
// "Fixes #551", while #551 waited on a maintainer's test). Each lane now
// reads every open same-repo issue the PR closes, once the head is
// otherwise ready to merge, and refuses while one is held or parked on a
// person. No state is kept: removing the label lets the next sweep merge.
//
// The same park is read for an issue the PR references without closing
// (hivecommons/hive#23793): "Implements #605" leaves GitHub's
// closingIssuesReferences empty, so a closing-only read never sees the
// park and the PR is reviewed, fix-queued and merged unattended. The
// referenced-issue gate below applies the identical hold/park check to
// those references, at merge time in every lane and, in the contributor
// lane, before the verdict handling that would route the PR to stage 072
// and queue a fix task for parked work.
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
	"regexp"
	"sort"
	"strconv"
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
	for _, label := range labels {
		if hasLabelFold(linkedIssueParkLabels, label) {
			return linkedIssueReasonNeedsDecisionPrefix, strings.TrimSpace(label)
		}
	}
	return "", ""
}

// implementsRefPattern reads the one reference idiom the shared reference
// parser deliberately does not: "Implements #N". It mirrors that parser's
// shape (a bounded prose gap with no '.', newline or '#', then a same-line
// reference list), because saying a PR implements an issue is saying it
// works on that issue — the reported case reads "Implements the ChairLift
// side of #605" (hivecommons/hive#23793). The idiom stays local to this
// gate: adding it to the shared weak-claim parser would widen queue
// withholding and close-on-merge readings far beyond the park check.
var implementsRefPattern = regexp.MustCompile(`(?i)\b(?:implements|implementing|implemented|implement)\b[^.\n#]{0,40}?(?:([\w.-]+/[\w.-]+))?#(\d+)(?:[ \t]*[,;]?[ \t]*(?:\band\b|&)?[ \t]*(?:[\w.-]+/[\w.-]+)?#\d+)*`)

// referencedRefScanPattern reads every reference inside one
// implementsRefPattern match, list tail included.
var referencedRefScanPattern = regexp.MustCompile(`(?:([\w.-]+/[\w.-]+))?#(\d+)`)

// referencedEntityPattern blanks numeric HTML entities ("&#8203;") before
// the implements scan, so a neutralised "[#&#8203;628]" never reads as a
// reference, exactly as the shared parsers treat it.
var referencedEntityPattern = regexp.MustCompile(`&#[0-9]+;`)

// referencedParkIssues returns the same-repo issues the PR body references
// without closing, ascending and de-duplicated: the shared reference
// idioms (Refs/Part of/Addresses…, via ParseReferencedIssues) plus the
// implements family above. An issue named with a closing keyword anywhere
// in the body is left to the closing read in linkedIssueGate, and a bare
// topical mention ("see #N", "unlike #N") is no reference at all.
func referencedParkIssues(body, fullRepo string) []int {
	seen := map[int]bool{}
	var out []int
	add := func(repo string, n int) {
		if n <= 0 || seen[n] || !strings.EqualFold(repo, fullRepo) {
			return
		}
		if _, closing := hgithub.FindClosingKeywordReference(body, fullRepo, fullRepo, n); closing {
			return
		}
		seen[n] = true
		out = append(out, n)
	}
	for _, ref := range hgithub.ParseReferencedIssues(body, fullRepo) {
		add(ref.Repo, ref.Issue)
	}
	text := referencedEntityPattern.ReplaceAllString(body, " ")
	for _, m := range implementsRefPattern.FindAllString(text, -1) {
		for _, r := range referencedRefScanPattern.FindAllStringSubmatch(m, -1) {
			repo := fullRepo
			if r[1] != "" {
				repo = r[1]
			}
			n, err := strconv.Atoi(r[2])
			if err == nil {
				add(repo, n)
			}
		}
	}
	sort.Ints(out)
	return out
}

// referencedParkGate refuses while an open same-repo issue the PR body
// references without closing is held or parked, on the same terms as the
// closing read in linkedIssueGate: a park is released by a person's
// decision on this PR's head, a hold never is, a missing or closed number
// never blocks, and any other read error fails closed. It returns the same
// `linked-issue:…` reason, so the stage pass parks the PR at 085 naming the
// issue instead of returning it to its author at 072 (where a fix task
// would be queued for work a maintainer parked).
func (c *Engine) referencedParkGate(ctx context.Context, owner, repo string, pr *gh.PullRequest) (string, error) {
	fullRepo := owner + "/" + repo
	caller := hgithub.WithRESTCaller(ctx, "hive:automerge_linked_issue")
	decided, decidedBy, decisionRead := false, "", false
	for _, n := range referencedParkIssues(pr.GetBody(), fullRepo) {
		issue, _, err := c.gh.Issues.Get(caller, owner, repo, n)
		if err != nil {
			if isGitHubStatus(err, http.StatusNotFound) || isGitHubStatus(err, http.StatusGone) {
				continue
			}
			return linkedIssueReasonCheck, fmt.Errorf("reading referenced issue %s#%d: %w", fullRepo, n, err)
		}
		if issue.IsPullRequest() || !strings.EqualFold(issue.GetState(), "open") {
			continue
		}
		kind, label := c.linkedIssueBlock(labelNames(issue.Labels))
		if kind == "" {
			continue
		}
		if kind == linkedIssueReasonNeedsDecisionPrefix {
			if !decisionRead {
				decidedBy, decided = c.humanDecisionForHead(ctx, owner, repo, pr.GetNumber(), pr.GetHead().GetSHA())
				decisionRead = true
			}
			if decided {
				c.info("automerge: a person's decision on this PR's head releases the referenced issue's park", "repo", fullRepo, "pr", pr.GetNumber(), "issue", n, "label", label, "head", pr.GetHead().GetSHA(), "decided_by", decidedBy)
				continue
			}
		}
		reason := prstage.LinkedIssueReason(kind, n, label)
		c.info("automerge: referenced issue blocks merge", "repo", fullRepo, "pr", pr.GetNumber(), "issue", n, "label", label, "reason", reason)
		return reason, nil
	}
	return "", nil
}

// linkedIssueGate refuses a merge while an open issue in the PR's own repo
// that the PR body closes is held or parked; the reason
// (`linked-issue:hold:#N:<label>` / `linked-issue:needs-decision:#N:<label>`)
// routes the PR to 085 naming the issue and label. It then runs
// referencedParkGate for issues the body references without closing, and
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
	for _, n := range contributorLaneLinkedIssues(pr.GetBody(), fullRepo) {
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
	// An issue the body references without closing (Refs/Implements/Part
	// of #N) is held or parked on the same terms: the park was placed for
	// every PR working on the issue, not only the ones that close it
	// (hivecommons/hive#23793). The closing issues above are excluded from
	// that read, so none is fetched twice.
	if reason, err := c.referencedParkGate(ctx, owner, repo, pr); err != nil || reason != "" {
		return reason, err
	}
	// A closing keyword that names an open pull request (in the body, or in
	// a commit message on the head) would close that PR on merge
	// (hivecommons/hive#15025); the issues read above are not read again.
	return c.closingKeywordPRGate(ctx, owner, repo, pr, readThisTick)
}

// noteCreditIssue hands an issue this gate read (nil for one GitHub reported
// missing) to the transport's merge creditor, so the Co-authored-by trailer
// (hivecommons/hive#14581) costs no second GET for the same issue.
func (c *Engine) noteCreditIssue(owner, repo string, n int, issue *gh.Issue) {
	if mt, ok := c.transport.(mergeCreditTransport); ok {
		mt.MergeCreditor().NoteIssue(owner, repo, n, issue)
	}
}

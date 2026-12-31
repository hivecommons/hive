package github

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	gh "github.com/google/go-github/v72/github"
)

// ClosingLinkResult reports what EnsureClosingIssueLink did for one
// issue↔PR pair.
type ClosingLinkResult struct {
	// Linked is true when this call created the GitHub closing reference.
	Linked bool
	// AlreadyLinked is true when GitHub already listed the issue in the PR's
	// closingIssuesReferences, so nothing was sent.
	AlreadyLinked bool
	// Skipped names why no link was attempted ("pr-not-open",
	// "issue-not-open", "cached", "manual-reference-limit"); empty when a mutation ran or the pair was
	// already linked.
	Skipped string
	// Base is the PR's base branch as observed by the lookup.
	Base string
}

// closingLinkCache memoises issue↔PR pairs this process has already ensured,
// so the PR-claim label sync does not spend a GraphQL query per pair per
// enumeration tick. Keys are "owner/repo#issue->pr".
type closingLinkCache struct {
	mu   sync.Mutex
	seen map[string]struct{}
}

func (c *closingLinkCache) key(owner, repo string, issue, pr int) string {
	return fmt.Sprintf("%s/%s#%d->%d", strings.ToLower(owner), strings.ToLower(repo), issue, pr)
}

func (c *closingLinkCache) has(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.seen[key]
	return ok
}

func (c *closingLinkCache) mark(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == nil {
		c.seen = map[string]struct{}{}
	}
	c.seen[key] = struct{}{}
}

func (c *closingLinkCache) forget(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.seen, key)
}

// retractKey namespaces the memo of pairs whose hive-made closing link has
// been checked for retraction, so it cannot collide with the ensure memo for
// the same pair.
func (c *closingLinkCache) retractKey(owner, repo string, issue, pr int) string {
	return "retract:" + c.key(owner, repo, issue, pr)
}

// EnsureClosingIssueLink makes GitHub's Development sidebar — and therefore
// the linked-PR glyph in the issue list — show repo#prNumber on
// repo#issueNumber whenever GitHub has not already derived that link
// (hivecommons/hive#11888).
//
// GitHub only derives closingIssuesReferences from `Fixes #N` keywords, and
// only for PRs that target the repository's default branch, so two kinds of
// PR hive labels `🐝 covered by PR` are invisible in the issue list: every
// release-line PR (`v6` fixes while `v5` is the default) and any PR whose
// claim hive recovered from evidence other than a closing keyword (the
// issue number in the branch name). The `addCloseIssueReferences` GraphQL
// mutation is the API behind the sidebar's manual "link a pull request"
// action and works for any base branch; it is idempotent on GitHub's side,
// and this client additionally memoises each pair so repeated syncs cost
// nothing. The base branch is reported but no longer gates the call: the
// lookup's closingIssuesReferences is the source of truth, so a
// default-branch PR GitHub already linked is a no-op and one it did not
// link is linked here.
//
// The call never links when either side is not open or when the lookup
// fails. Callers treat it as best-effort — a failure here must never fail a
// PR open or an enumeration tick — and failures are not memoised, so the
// next PR-claim sweep retries the pair.
func (c *Client) EnsureClosingIssueLink(ctx context.Context, repo string, prNumber, issueNumber int) (ClosingLinkResult, error) {
	if c == nil || c.client == nil {
		return ClosingLinkResult{}, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	if owner == "" || name == "" || prNumber <= 0 || issueNumber <= 0 {
		return ClosingLinkResult{}, fmt.Errorf("EnsureClosingIssueLink: repo, pr and issue are required")
	}
	key := c.closingLinks.key(owner, name, issueNumber, prNumber)
	if c.closingLinks.has(key) {
		return ClosingLinkResult{Skipped: "cached"}, nil
	}

	var out struct {
		Repository struct {
			PullRequest struct {
				ID                      string `json:"id"`
				State                   string `json:"state"`
				BaseRefName             string `json:"baseRefName"`
				ClosingIssuesReferences struct {
					Nodes []struct {
						Number     int `json:"number"`
						Repository struct {
							NameWithOwner string `json:"nameWithOwner"`
						} `json:"repository"`
					} `json:"nodes"`
				} `json:"closingIssuesReferences"`
			} `json:"pullRequest"`
			Issue struct {
				ID    string `json:"id"`
				State string `json:"state"`
			} `json:"issue"`
		} `json:"repository"`
	}
	query := `query($owner:String!, $name:String!, $pr:Int!, $issue:Int!) {
  repository(owner:$owner, name:$name) {
    pullRequest(number:$pr) {
      id
      state
      baseRefName
      closingIssuesReferences(first:50) {
        nodes { number repository { nameWithOwner } }
      }
    }
    issue(number:$issue) { id state }
  }
}`
	vars := map[string]any{"owner": owner, "name": name, "pr": prNumber, "issue": issueNumber}
	if err := c.graphQL(WithRESTCaller(ctx, "hive:ensure_closing_link"), query, vars, &out); err != nil {
		return ClosingLinkResult{}, fmt.Errorf("EnsureClosingIssueLink %s/%s#%d->#%d lookup: %w", owner, name, issueNumber, prNumber, err)
	}
	pr := out.Repository.PullRequest
	res := ClosingLinkResult{Base: strings.TrimSpace(pr.BaseRefName)}
	wantRepo := owner + "/" + name
	for _, node := range pr.ClosingIssuesReferences.Nodes {
		if node.Number == issueNumber && strings.EqualFold(node.Repository.NameWithOwner, wantRepo) {
			res.AlreadyLinked = true
			c.closingLinks.mark(key)
			// A retract memo taken before this link existed ("not-linked")
			// must not replay forever now that the pair is linked
			// (hivecommons/hive#23769): forget it so a later downgrade to
			// a reference claim re-checks and removes the link.
			c.closingLinks.forget(c.closingLinks.retractKey(owner, name, issueNumber, prNumber))
			return res, nil
		}
	}
	if !strings.EqualFold(pr.State, "OPEN") {
		res.Skipped = "pr-not-open"
		c.closingLinks.mark(key)
		return res, nil
	}
	if !strings.EqualFold(out.Repository.Issue.State, "OPEN") {
		res.Skipped = "issue-not-open"
		c.closingLinks.mark(key)
		return res, nil
	}
	if pr.ID == "" || out.Repository.Issue.ID == "" {
		return res, fmt.Errorf("EnsureClosingIssueLink %s/%s#%d->#%d: lookup returned no node ids", owner, name, issueNumber, prNumber)
	}

	mutation := `mutation($issue:ID!, $prs:[ID!]!) {
  addCloseIssueReferences(input:{issueId:$issue, pullRequestIds:$prs}) {
    issue { number }
  }
}`
	mvars := map[string]any{"issue": out.Repository.Issue.ID, "prs": []string{pr.ID}}
	if err := c.graphQL(WithRESTCaller(ctx, "hive:ensure_closing_link"), mutation, mvars, nil); err != nil {
		if isManualReferenceLimitError(err) {
			// GitHub caps manual closing references per PR and the cap never
			// lifts, so retrying only repeats the WARN/selfreport
			// (hivecommons/hive#18666). Memoise the pair and skip.
			res.Skipped = "manual-reference-limit"
			c.closingLinks.mark(key)
			return res, nil
		}
		return res, fmt.Errorf("EnsureClosingIssueLink %s/%s#%d->#%d addCloseIssueReferences: %w", owner, name, issueNumber, prNumber, err)
	}
	res.Linked = true
	c.closingLinks.mark(key)
	c.closingLinks.forget(c.closingLinks.retractKey(owner, name, issueNumber, prNumber))
	return res, nil
}

// isManualReferenceLimitError reports whether err is GitHub's permanent
// "Pull request exceeds manual reference limit" rejection.
func isManualReferenceLimitError(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "exceeds manual reference limit")
}

// linkClosingIssuesForPR runs EnsureClosingIssueLink for every same-repo
// issue the PR body closes, logging rather than returning failures. It is
// the CreatePR hook: a PR that has just been opened against a release line
// gets its issue links before anyone looks at the issue list.
func (c *Client) linkClosingIssuesForPR(ctx context.Context, owner, repo string, prNumber int, body string) {
	if c == nil || c.client == nil || prNumber <= 0 {
		return
	}
	for issue := range closingIssueRefs(body, owner, repo) {
		res, err := c.EnsureClosingIssueLink(ctx, owner+"/"+repo, prNumber, issue)
		if err != nil {
			c.logger.Warn("CreatePR: linking issue to PR failed; the PR-claim sweep will retry",
				slog.String("repo", repo), slog.Int("number", prNumber), slog.Int("issue", issue), slog.String("error", err.Error()))
			continue
		}
		if res.Linked {
			c.logger.Info("CreatePR: linked issue to PR so the issue list shows it",
				slog.String("repo", repo), slog.Int("number", prNumber), slog.Int("issue", issue), slog.String("base", res.Base))
		}
	}
}

// IssueStagePRLinkResult reports how the issue-stage lane made an open
// issue↔PR relationship visible to GitHub and operators.
type IssueStagePRLinkResult struct {
	// EditedBody is true when Hive appended a closing trailer to its own PR so
	// GitHub can derive the Development-sidebar link and issue-list glyph.
	EditedBody bool
	// StageComment is a one-time issue stage-entry comment explaining why Hive
	// did not edit the PR body and naming the covering PR. Empty means no issue
	// comment is needed.
	StageComment string
	// Skipped names the no-op reason, for logs and tests.
	Skipped string
	Base    string
}

const issueLinkFixedMarker = "<!-- hive:issue-link-fixed -->"

// EnsureIssueStagePRLink is the issue-stage lane's guardrail for open PRs that
// cover an issue. GitHub's issue-list PR glyph appears only for default-branch
// PRs whose body contains a closing keyword. For Hive-authored default-branch
// PRs that appear to fully address the issue but forgot that trailer, Hive edits
// its own PR body to append `Fixes #N`. If the PR is partial (`Refs`,
// `Part of`, or explicit leave-open wording) or targets a non-default branch,
// Hive leaves the body alone and asks the caller to post a stage-entry comment
// with the PR link and the limitation. Human-authored PR bodies are never edited.
func (c *Client) EnsureIssueStagePRLink(ctx context.Context, repo string, issueNumber int, claim *IssueClaimContext) (IssueStagePRLinkResult, error) {
	if c == nil || c.client == nil {
		return IssueStagePRLinkResult{}, ErrNoGitHubClient
	}
	if claim == nil || claim.PRNumber <= 0 || issueNumber <= 0 {
		return IssueStagePRLinkResult{}, nil
	}
	owner, name := c.splitRepo(repo)
	if owner == "" || name == "" {
		return IssueStagePRLinkResult{}, fmt.Errorf("EnsureIssueStagePRLink: repo is required")
	}
	prRepo := strings.TrimSpace(claim.PRRepo)
	if prRepo == "" {
		prRepo = owner + "/" + name
	}
	prOwner, prName := c.splitRepo(prRepo)
	if prOwner == "" || prName == "" {
		return IssueStagePRLinkResult{Skipped: "cross-repo"}, nil
	}
	if !strings.EqualFold(prOwner+"/"+prName, owner+"/"+name) {
		return c.crossRepoIssueStagePRLink(ctx, prOwner, prName, owner+"/"+name, issueNumber, claim)
	}

	var out struct {
		Repository struct {
			DefaultBranchRef struct {
				Name string `json:"name"`
			} `json:"defaultBranchRef"`
			PullRequest struct {
				State        string `json:"state"`
				BaseRefName  string `json:"baseRefName"`
				Body         string `json:"body"`
				URL          string `json:"url"`
				LastEditedAt string `json:"lastEditedAt"`
				Comments     struct {
					Nodes []struct {
						Body   string `json:"body"`
						Author struct {
							Login string `json:"login"`
						} `json:"author"`
					} `json:"nodes"`
				} `json:"comments"`
				Author struct {
					Login string `json:"login"`
				} `json:"author"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	query := `query($owner:String!, $name:String!, $pr:Int!) {
  repository(owner:$owner, name:$name) {
    defaultBranchRef { name }
    pullRequest(number:$pr) {
      state
      baseRefName
      body
      url
      lastEditedAt
      comments(last:100) { nodes { body author { login } } }
      author { login }
    }
  }
}`
	vars := map[string]any{"owner": owner, "name": name, "pr": claim.PRNumber}
	if err := c.graphQL(WithRESTCaller(ctx, "hive:issue_stage_pr_link"), query, vars, &out); err != nil {
		return IssueStagePRLinkResult{}, fmt.Errorf("EnsureIssueStagePRLink %s#%d->#%d lookup: %w", repo, issueNumber, claim.PRNumber, err)
	}
	pr := out.Repository.PullRequest
	res := IssueStagePRLinkResult{Base: strings.TrimSpace(pr.BaseRefName)}
	prURL := strings.TrimSpace(pr.URL)
	if prURL == "" {
		prURL = claim.PRURL
	}
	if prURL == "" {
		prURL = fmt.Sprintf("https://github.com/%s/%s/pull/%d", owner, name, claim.PRNumber)
	}
	if !strings.EqualFold(pr.State, "OPEN") {
		res.Skipped = "pr-not-open"
		return res, nil
	}
	// A prose-only closing match ("**Review fix — #838 stays open:**") is
	// not GitHub closing anything; when the body explicitly leaves the
	// issue open, fall through to the partial-reference handling below
	// instead of reporting already-closing (hivecommons/hive#23769).
	if _, ok := FindClosingKeywordReference(pr.Body, owner+"/"+name, owner+"/"+name, issueNumber); ok && !bodyExplicitlyLeavesIssueOpen(pr.Body, owner+"/"+name, issueNumber) {
		res.Skipped = "already-closing"
		return res, nil
	}
	if ref := strings.TrimSpace(claim.UpstreamRef); ref != "" {
		// Covered by upstream ref (hivecommons/hive#23070): never edit the
		// PR to close the issue; the stage comment is the link.
		res.Skipped = "upstream-ref"
		res.StageComment = issueStagePRLinkComment(prURL, claim.PRNumber, upstreamRefStageExplanation(ref))
		return res, nil
	}
	defaultBranch := strings.TrimSpace(out.Repository.DefaultBranchRef.Name)
	if defaultBranch == "" || !strings.EqualFold(res.Base, defaultBranch) {
		res.Skipped = "non-default-base"
		res.StageComment = issueStagePRLinkComment(prURL, claim.PRNumber, "GitHub only shows its linked-PR icon for closing-keyword PRs that target the repository default branch; this PR targets `"+res.Base+"`, so Hive cannot make GitHub display that icon for this issue.")
		return res, nil
	}
	// A human decision is stronger than a missing-closing-keyword repair.
	// Preserve the author's applied metadata even across subsequent heads.
	decided := strings.Contains(pr.Body, prDecisionHeadMarker)
	for _, comment := range pr.Comments.Nodes {
		if c.isOwnBotLogin(comment.Author.Login) && strings.Contains(comment.Body, prDecisionHeadMarker) {
			decided = true
		}
	}
	if decided {
		res.Skipped = "human-decision"
		res.StageComment = issueStagePRLinkComment(prURL, claim.PRNumber, "A recorded human decision governs this PR; Hive will not add a closing keyword over that decision.")
		return res, nil
	}
	if claim.Reference {
		// An edited Refs body may be an intentional downgrade from Closes.
		// Without edit-history proof, preserve it rather than re-arm auto-close.
		body, ok := rewriteRefsIssueLinkToClosing(pr.Body, owner+"/"+name, issueNumber)
		ok = ok && !claim.KeepReference && pr.LastEditedAt == "" && c.isOwnBotLogin(pr.Author.Login)
		if ok {
			// A parent epic is closed by its owner, never by one child PR
			// (hivecommons/hive#22850): a PR that closes a child issue and
			// only references the child's parent must keep that Refs.
			parent, err := c.prClosesChildOf(ctx, owner, name, pr.Body, issueNumber)
			if err != nil {
				return res, fmt.Errorf("EnsureIssueStagePRLink %s#%d->#%d parent check: %w", repo, issueNumber, claim.PRNumber, err)
			}
			ok = !parent
		}
		if ok {
			if _, _, err := c.client.PullRequests.Edit(WithRESTCaller(ctx, "hive:issue_stage_pr_link"), owner, name, claim.PRNumber, &gh.PullRequest{Body: gh.Ptr(body)}); err != nil {
				return res, fmt.Errorf("EnsureIssueStagePRLink %s#%d->#%d edit body: %w", repo, issueNumber, claim.PRNumber, err)
			}
			res.EditedBody = true
			return res, nil
		}
		res.Skipped = "partial-reference"
		res.StageComment = issueStagePRLinkComment(prURL, claim.PRNumber, "The PR body says this is partial/non-closing work (`Refs`/`Part of` or leave-open wording), so Hive will not add a closing keyword. GitHub will not show its issue-list PR icon without a closing keyword; the stage comment is the link.")
		return res, nil
	}
	if bodySaysIssueStaysOpen(pr.Body, owner+"/"+name, issueNumber) {
		res.Skipped = "partial-reference"
		res.StageComment = issueStagePRLinkComment(prURL, claim.PRNumber, "The PR body says this is partial/non-closing work (`Refs`/`Part of` or leave-open wording), so Hive will not add a closing keyword. GitHub will not show its issue-list PR icon without a closing keyword; the stage comment is the link.")
		return res, nil
	}
	if !c.isOwnBotLogin(pr.Author.Login) {
		res.Skipped = "not-hive-authored"
		return res, nil
	}
	body := strings.TrimRight(pr.Body, " \t\r\n")
	if body != "" {
		body += "\n\n"
	}
	body += fmt.Sprintf("Fixes #%d", issueNumber)
	if _, _, err := c.client.PullRequests.Edit(WithRESTCaller(ctx, "hive:issue_stage_pr_link"), owner, name, claim.PRNumber, &gh.PullRequest{Body: gh.Ptr(body)}); err != nil {
		return res, fmt.Errorf("EnsureIssueStagePRLink %s#%d->#%d edit body: %w", repo, issueNumber, claim.PRNumber, err)
	}
	res.EditedBody = true
	return res, nil
}

func rewriteRefsIssueLinkToClosing(body, repo string, issue int) (string, bool) {
	// A watcher downgrade is intentional, even when the caller has no issue
	// body or child ledger available. Never re-arm auto-close through repair.
	if body == "" || issue <= 0 || strings.Contains(body, issueLinkFixedMarker) || strings.Contains(body, prDecisionHeadMarker) || strings.Contains(body, closingKeywordWithheldNote) {
		return "", false
	}
	if _, ok := FindClosingKeywordReference(body, repo, repo, issue); ok {
		return "", false
	}
	// A firm `Fixes` beside a conditional close would release the
	// ClosingContradictions gate (hivecommons/hive#29126).
	if closesOnlyConditionally(body, repo, issue) {
		return "", false
	}
	repoPrefix := `(?:` + regexp.QuoteMeta(repo) + `)?`
	pattern := regexp.MustCompile(`(?i)\brefs?\b([^\n#]{0,40}?)` + repoPrefix + `#` + strconv.Itoa(issue))
	loc := pattern.FindStringSubmatchIndex(body)
	if loc == nil {
		return "", false
	}
	// Leave-open wording on the Refs line itself ("Refs #1730 (other
	// sub-issues remain open)") is the author declining auto-close for
	// that issue; rewriting it to Fixes would arm exactly that close
	// (hivecommons/hive#22850).
	lineStart := strings.LastIndex(body[:loc[0]], "\n") + 1
	lineEnd := len(body)
	if i := strings.IndexByte(body[loc[1]:], '\n'); i >= 0 {
		lineEnd = loc[1] + i
	}
	if refsLineSaysStaysOpen(body[lineStart:lineEnd], issue) {
		return "", false
	}
	out := body[:loc[0]] + "Fixes" + body[loc[2]:]
	// The marker goes above the attribution trailer when there is one, so
	// the trailer stays the last content line the PR-models count reads.
	if _, i := attributionTrailerLine(out); i >= 0 {
		lines := strings.Split(out, "\n")
		head := strings.TrimRight(strings.Join(lines[:i], "\n"), " \t\r\n")
		tail := strings.Join(lines[i:], "\n")
		if head == "" {
			return issueLinkFixedMarker + "\n\n" + tail, true
		}
		return head + "\n\n" + issueLinkFixedMarker + "\n\n" + tail, true
	}
	out = strings.TrimRight(out, " \t\r\n") + "\n\n" + issueLinkFixedMarker
	return out, true
}

// partialWorkPhrases supplement the explicit "(partial)" marker on a reference
// line. Keep in sync with partial_work_phrases in bin/gh-wrapper.sh.
const partialWorkPhrases = `still[ \t]+(?:open|to[ \t]+(?:do|come))|first[ \t]+(?:slice|part|step)|to[ \t]+do[ \t]+next|the[ \t]+rest[ \t]+of`

// refsLineLeaveOpenPattern is leave-open wording that, on the same line as
// a `Refs #N`, says the referenced issue is meant to stay open: "remain
// open", "stays open", "left open", "keep it open", "does not close",
// "partial". The issue number need not be named in it, since the line's
// own reference supplies it.
var refsLineLeaveOpenPattern = regexp.MustCompile(`(?i)\b(?:stays?|staying|remains?|remaining|left|leaves?|leaving|keeps?|keeping|kept|still)\s+(?:\w+\s+){0,2}?open\b|(?:\bnot|n't)\s+(?:auto-?)?close\b|\b(?:partial(?:ly)?|` + partialWorkPhrases + `)\b`)

// RefsNoteSaysStaysOpen reports whether a `Refs #N` line carries wording that
// leaves the issue open, such as "(partial)" or "remains open". Adoption uses
// it so a copy keeps what the original said about its issue.
func RefsNoteSaysStaysOpen(line string) bool {
	return refsLineLeaveOpenPattern.MatchString(stripClosingFalsePositiveText(line))
}

// refsLineSaysStaysOpen reports whether line, the body line carrying the
// `Refs #issue` a repair would rewrite, says the issue stays open.
func refsLineSaysStaysOpen(line string, issue int) bool {
	line = stripClosingFalsePositiveText(line)
	return refsLineLeaveOpenPattern.MatchString(line) || issueStaysOpenPhrase(line, issue)
}

// prClosesChildOf reports whether any issue body closes (GitHub's closing
// keyword form, same repo) carries a `<!-- hive:parent N -->` marker naming
// parent. Such a PR is one child's fix; adding a closing keyword for the
// parent would close the whole epic on merge (hivecommons/hive#22850).
func (c *Client) prClosesChildOf(ctx context.Context, owner, name, body string, parent int) (bool, error) {
	repoFull := owner + "/" + name
	for _, n := range GitHubClosingRefs(body, repoFull) {
		if n == parent || n <= 0 {
			continue
		}
		child, _, err := c.client.Issues.Get(WithRESTCaller(ctx, "hive:issue_stage_pr_link"), owner, name, n)
		if err != nil {
			return false, fmt.Errorf("read closing target #%d: %w", n, err)
		}
		if markerNamesParent(child.GetBody(), repoFull, parent) {
			return true, nil
		}
	}
	return false, nil
}

// crossRepoIssueStagePRLink is EnsureIssueStagePRLink for a PR that lives in
// another managed repo from the issue it references (hivecommons/hive#18676:
// hivecommons/quorum-companion#3 with `Refs hivecommons/hive#18660`). The
// PR body is never edited — GitHub draws no issue-list PR icon across repos
// for a non-closing reference, and a closing keyword in another repo is the
// author's call — so while the PR is open the result always asks the caller
// for the stage-entry comment, which names the PR in full owner/repo#N form.
func (c *Client) crossRepoIssueStagePRLink(ctx context.Context, prOwner, prName, issueRepo string, issueNumber int, claim *IssueClaimContext) (IssueStagePRLinkResult, error) {
	var out struct {
		Repository struct {
			PullRequest struct {
				State       string `json:"state"`
				BaseRefName string `json:"baseRefName"`
				URL         string `json:"url"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	query := `query($owner:String!, $name:String!, $pr:Int!) {
  repository(owner:$owner, name:$name) {
    pullRequest(number:$pr) { state baseRefName url }
  }
}`
	vars := map[string]any{"owner": prOwner, "name": prName, "pr": claim.PRNumber}
	if err := c.graphQL(WithRESTCaller(ctx, "hive:issue_stage_pr_link"), query, vars, &out); err != nil {
		return IssueStagePRLinkResult{}, fmt.Errorf("EnsureIssueStagePRLink %s#%d->%s/%s#%d lookup: %w", issueRepo, issueNumber, prOwner, prName, claim.PRNumber, err)
	}
	pr := out.Repository.PullRequest
	res := IssueStagePRLinkResult{Base: strings.TrimSpace(pr.BaseRefName)}
	if !strings.EqualFold(pr.State, "OPEN") {
		res.Skipped = "pr-not-open"
		return res, nil
	}
	prURL := strings.TrimSpace(pr.URL)
	if prURL == "" {
		prURL = strings.TrimSpace(claim.PRURL)
	}
	if prURL == "" {
		prURL = fmt.Sprintf("https://github.com/%s/%s/pull/%d", prOwner, prName, claim.PRNumber)
	}
	res.Skipped = "cross-repo"
	res.StageComment = crossRepoIssueStagePRLinkComment(prOwner+"/"+prName, prURL, claim.PRNumber)
	return res, nil
}

// crossRepoIssueStagePRLinkComment is the stage-entry comment for a PR in
// another repo. The marker carries repo= so a reader can tell
// owner/repo#N from a same-repo PR of the same number.
func crossRepoIssueStagePRLinkComment(prRepo, prURL string, prNumber int) string {
	ref := fmt.Sprintf("%s#%d", prRepo, prNumber)
	return fmt.Sprintf("<!-- hive:issue-stage-pr-link pr=%d repo=%s -->\nPR %s covers this issue: %s\n\nThe PR lives in another repo this hive manages, so GitHub shows no PR icon for it in this repo's issue list; this comment is the link. The issue follows the PR's stage on the board while it is open.", prNumber, prRepo, ref, prURL)
}

func issueStagePRLinkComment(prURL string, prNumber int, explanation string) string {
	return fmt.Sprintf("<!-- hive:issue-stage-pr-link pr=%d -->\nPR #%d covers this issue: %s\n\n%s", prNumber, prNumber, prURL, explanation)
}

// bodyExplicitlyLeavesIssueOpen reports whether the text says in so many
// words that repo#issue stays open — or is only partly done on a reference
// line — while GitHub's own closing-keyword form would not close it
// (hivecommons/hive#23769). The claim parser's prose gap matches noun
// phrases like the "fix" in "**Review fix — #838 stays open:** `Refs #838`",
// which GitHub never acts on; without this check that false closing match
// outranks the explicit stays-open statement everywhere it is read (claim
// grading, the stage-link lane, close-on-merge). A genuine `Fixes #N` next
// to stays-open wording contains the GitHub form, so it stays closing here
// and remains the ClosingContradictions merge gate's case.
func bodyExplicitlyLeavesIssueOpen(body, repo string, issue int) bool {
	if body == "" || issue <= 0 {
		return false
	}
	text := stripClosingFalsePositiveText(body)
	if !issueStaysOpenPhrase(text, issue) && !referenceLineSaysPartial(text, repo, issue) {
		return false
	}
	for _, n := range GitHubClosingRefs(body, repo) {
		if n == issue {
			return false
		}
	}
	return true
}

func bodySaysIssueStaysOpen(body, repo string, issue int) bool {
	if body == "" || issue <= 0 {
		return false
	}
	for _, ref := range ParseReferencedIssues(body, repo) {
		if ref.Issue == issue && strings.EqualFold(ref.Repo, repo) {
			return true
		}
	}
	return closesOnlyConditionally(body, repo, issue) ||
		issueStaysOpenPhrase(stripClosingFalsePositiveText(body), issue)
}

// closesOnlyConditionally reports whether every GitHub-form closing keyword
// body aims at repo#issue sits in conditional prose (conditionalClosePattern).
func closesOnlyConditionally(body, repo string, issue int) bool {
	if !slices.Contains(GitHubClosingRefs(body, repo), issue) {
		return false
	}
	firm := stripConditionalClose(stripClosingFalsePositiveText(body))
	return !slices.Contains(GitHubClosingRefs(firm, repo), issue)
}

// issueStaysOpenPhrase reports whether text (already stripped of code spans
// and URLs) says in so many words that #issue stays open: "leave #N open",
// "#N stays open", "#N remains open", "does not close #N". The number must
// end where the reference ends, so "#12 stays open" says nothing about #1.
func issueStaysOpenPhrase(text string, issue int) bool {
	if text == "" || issue <= 0 {
		return false
	}
	want := strconv.Itoa(issue)
	for _, m := range issueStaysOpenPattern.FindAllStringSubmatch(text, -1) {
		for _, n := range m[1:] {
			if n == want {
				return true
			}
		}
	}
	return false
}

// issueStaysOpenPattern is compiled once: each alternative captures the
// issue number so issueStaysOpenPhrase compares it instead of compiling a
// pattern per issue per call.
var issueStaysOpenPattern = regexp.MustCompile(`(?i)\bleav(?:e|es|ing) #(\d+)\b open\b|#(\d+)\b (?:stays|remains) open\b|(?:\bnot|n't) close #(\d+)\b`)

// gitHubClosingRefPattern matches only the closing-keyword form GitHub itself
// acts on when a PR merges: a keyword, an optional colon, whitespace, then
// the reference ("Closes #12", "fix: #12", "Apply the same fix #1036 makes").
// It is claimRefPattern without the bounded prose gap: "Fixes the bug in #12"
// is a claim for the hive's bookkeeping, but GitHub closes nothing on it, so
// the merge gates must not refuse on it.
var gitHubClosingRefPattern = regexp.MustCompile(
	`(?i)\b(` + strings.Join(closingKeywords, "|") + `)\b\s*:?\s+(?:([\w.-]+/[\w.-]+))?#(\d+)`)

// GitHubClosingRefs returns every repo issue or pull request number that text
// closes the way GitHub does on merge, de-duplicated in first-seen order.
// Code spans, fences and URLs are ignored, and references to other
// repositories are dropped.
func GitHubClosingRefs(text, repo string) []int {
	var out []int
	for _, ref := range parseRefs(gitHubClosingRefPattern, stripClosingFalsePositiveText(text), repo) {
		if strings.EqualFold(ref.Repo, repo) {
			out = append(out, ref.Issue)
		}
	}
	return out
}

// partialReferenceNotePattern is the wording that turns a reference line
// ("Refs #N — partial; two items remain") into a statement that #N stays
// open. A bare "Refs #N (reporter confirmation required)" carries none of it.
var partialReferenceNotePattern = regexp.MustCompile(`(?i)\b(?:partial(?:ly)?|remain(?:s|ing)?|deferred|follow[- ]?ups?|not (?:yet )?addressed|` + partialWorkPhrases + `)\b`)

// ClosingContradictions returns each repo issue that body both closes with a
// GitHub closing keyword and says stays open or is only partly done
// (hivecommons/hive#15025), or closes only in conditional prose
// (hivecommons/hive#29126): GitHub closes the issue when the PR merges, which
// is exactly what the rest of the body says must not happen. "Stays open or
// partial" is a phrase issueStaysOpenPhrase recognises, or a reference line
// (`Refs`, `References`, `Part of`, …) naming the issue that also says
// the work is partial or describes what is still open. A bare
// `Refs #N` next to `Closes #N` is not a contradiction (#10826). Code spans
// and fences are ignored. The result is in first-seen order; nil means none.
func ClosingContradictions(body, repo string) []int {
	closed := GitHubClosingRefs(body, repo)
	if len(closed) == 0 {
		return nil
	}
	text := stripClosingFalsePositiveText(body)
	var out []int
	for _, n := range closed {
		if issueStaysOpenPhrase(text, n) || referenceLineSaysPartial(text, repo, n) ||
			closesOnlyConditionally(body, repo, n) {
			out = append(out, n)
		}
	}
	return out
}

// CommitClosingContradictions returns each repo issue in commitRefs (the
// numbers the commit messages on a PR's head close, as GitHubClosingRefs
// returns them) that body says stays open or is only partly done, by the
// same wording ClosingContradictions reads (hivecommons/hive#26452): the
// messages land with the merge, so GitHub closes an issue the body keeps
// open. The result keeps commitRefs' order; nil means none.
func CommitClosingContradictions(body, repo string, commitRefs []int) []int {
	if body == "" || len(commitRefs) == 0 {
		return nil
	}
	text := stripClosingFalsePositiveText(body)
	var out []int
	for _, n := range commitRefs {
		if issueStaysOpenPhrase(text, n) || referenceLineSaysPartial(text, repo, n) {
			out = append(out, n)
		}
	}
	return out
}

// referenceLineSaysPartial reports whether one line of text references
// repo#issue without closing it and also says the work is partial.
func referenceLineSaysPartial(text, repo string, issue int) bool {
	for _, line := range strings.Split(text, "\n") {
		if !partialReferenceNotePattern.MatchString(line) {
			continue
		}
		for _, ref := range parseRefs(referenceRefPattern, line, repo) {
			if ref.Issue == issue && strings.EqualFold(ref.Repo, repo) {
				return true
			}
		}
	}
	return false
}

// ClosingLinkRetraction reports what RetractHiveClosingIssueLink did for one
// issue↔PR pair.
type ClosingLinkRetraction struct {
	// Retracted is true when this call removed a closing link the hive had
	// added.
	Retracted bool
	// Skipped names why nothing was removed: "not-linked" (GitHub lists no
	// closing link for the pair), "not-hive-linked" (the link exists but
	// the connecting actor is not this hive's App account, or the client
	// has no App login to compare against), or "cached".
	Skipped string
	// LinkedBy is the login that connected the pair, when GitHub recorded
	// one.
	LinkedBy string
}

// RetractHiveClosingIssueLink removes a GitHub closing link repo#prNumber →
// repo#issueNumber that this hive added itself and that its current claim no
// longer justifies (hivecommons/hive#12144). The PR-claim sweep calls it for
// every Reference claim ("Refs #N", "Part of #N"): such a PR deliberately
// does not close the issue, so a closing link — which makes GitHub close the
// issue when the PR merges — is wrong, whether it was added while the body
// still said `Closes #N` or by a sweep that graded the claim as strong (the
// #12025→#12005 case: a branch-name claim outranked the body's `Refs`).
//
// Only links the hive made are removed. GitHub records a ConnectedEvent on
// the PR for every manual link, and the sidebar's manual link and
// addCloseIssueReferences are the same action, so the most recent connect
// for the issue tells who linked it: when that actor is this hive's App
// account (Client.SetAppBotLogin, compared without the `[bot]` suffix
// GraphQL omits) the pair is unlinked with removeCloseIssueReferences;
// otherwise — a person linked it, or the hive authenticates with a PAT and
// cannot tell its own links from a person's — it is left alone and reported
// as "not-hive-linked" so the caller can log it. A link GitHub derived from
// a closing keyword never reaches this path: the body would have graded the
// claim as Closing, not Reference.
//
// Like EnsureClosingIssueLink the call is best-effort and memoised per pair,
// and failures are not memoised so the next sweep retries. A retraction also
// forgets the ensure memo for the pair, so a body edited back to `Closes #N`
// is linked again on the following sweep.
func (c *Client) RetractHiveClosingIssueLink(ctx context.Context, repo string, prNumber, issueNumber int) (ClosingLinkRetraction, error) {
	if c == nil || c.client == nil {
		return ClosingLinkRetraction{}, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	if owner == "" || name == "" || prNumber <= 0 || issueNumber <= 0 {
		return ClosingLinkRetraction{}, fmt.Errorf("RetractHiveClosingIssueLink: repo, pr and issue are required")
	}
	key := c.closingLinks.retractKey(owner, name, issueNumber, prNumber)
	if c.closingLinks.has(key) {
		return ClosingLinkRetraction{Skipped: "cached"}, nil
	}

	var out struct {
		Repository struct {
			PullRequest struct {
				ID                      string `json:"id"`
				ClosingIssuesReferences struct {
					Nodes []struct {
						Number     int `json:"number"`
						Repository struct {
							NameWithOwner string `json:"nameWithOwner"`
						} `json:"repository"`
					} `json:"nodes"`
				} `json:"closingIssuesReferences"`
				TimelineItems struct {
					Nodes []struct {
						Actor struct {
							Login string `json:"login"`
						} `json:"actor"`
						Subject struct {
							Number int `json:"number"`
						} `json:"subject"`
					} `json:"nodes"`
				} `json:"timelineItems"`
			} `json:"pullRequest"`
			Issue struct {
				ID string `json:"id"`
			} `json:"issue"`
		} `json:"repository"`
	}
	query := `query($owner:String!, $name:String!, $pr:Int!, $issue:Int!) {
  repository(owner:$owner, name:$name) {
    pullRequest(number:$pr) {
      id
      closingIssuesReferences(first:50) {
        nodes { number repository { nameWithOwner } }
      }
      timelineItems(last:100, itemTypes:[CONNECTED_EVENT]) {
        nodes { ... on ConnectedEvent { actor { login } subject { ... on Issue { number } } } }
      }
    }
    issue(number:$issue) { id }
  }
}`
	vars := map[string]any{"owner": owner, "name": name, "pr": prNumber, "issue": issueNumber}
	if err := c.graphQL(WithRESTCaller(ctx, "hive:retract_closing_link"), query, vars, &out); err != nil {
		return ClosingLinkRetraction{}, fmt.Errorf("RetractHiveClosingIssueLink %s/%s#%d->#%d lookup: %w", owner, name, issueNumber, prNumber, err)
	}
	pr := out.Repository.PullRequest
	res := ClosingLinkRetraction{}
	wantRepo := owner + "/" + name
	linked := false
	for _, node := range pr.ClosingIssuesReferences.Nodes {
		if node.Number == issueNumber && strings.EqualFold(node.Repository.NameWithOwner, wantRepo) {
			linked = true
			break
		}
	}
	if !linked {
		res.Skipped = "not-linked"
		c.closingLinks.mark(key)
		return res, nil
	}
	// timelineItems(last:N) is oldest→newest, so the last matching node is
	// the connect that produced the current link.
	for _, node := range pr.TimelineItems.Nodes {
		if node.Subject.Number == issueNumber {
			res.LinkedBy = node.Actor.Login
		}
	}
	if res.LinkedBy == "" || !c.isOwnBotLogin(res.LinkedBy) {
		res.Skipped = "not-hive-linked"
		c.closingLinks.mark(key)
		return res, nil
	}
	if pr.ID == "" || out.Repository.Issue.ID == "" {
		return res, fmt.Errorf("RetractHiveClosingIssueLink %s/%s#%d->#%d: lookup returned no node ids", owner, name, issueNumber, prNumber)
	}

	mutation := `mutation($issue:ID!, $prs:[ID!]!) {
  removeCloseIssueReferences(input:{issueId:$issue, pullRequestIds:$prs}) {
    issue { number }
  }
}`
	mvars := map[string]any{"issue": out.Repository.Issue.ID, "prs": []string{pr.ID}}
	if err := c.graphQL(WithRESTCaller(ctx, "hive:retract_closing_link"), mutation, mvars, nil); err != nil {
		return res, fmt.Errorf("RetractHiveClosingIssueLink %s/%s#%d->#%d removeCloseIssueReferences: %w", owner, name, issueNumber, prNumber, err)
	}
	res.Retracted = true
	c.closingLinks.mark(key)
	c.closingLinks.forget(c.closingLinks.key(owner, name, issueNumber, prNumber))
	return res, nil
}

// isOwnBotLogin reports whether login is this hive's App bot account.
// GraphQL actor logins omit the `[bot]` suffix REST appends, so both
// spellings compare equal.
func (c *Client) isOwnBotLogin(login string) bool {
	login = strings.TrimPrefix(strings.TrimSpace(login), "app/")
	login = strings.TrimSuffix(strings.TrimSpace(login), "[bot]")
	if login == "" {
		return false
	}
	for _, own := range c.hiveBotLogins() {
		if strings.EqualFold(strings.TrimSuffix(own, "[bot]"), login) {
			return true
		}
	}
	return false
}

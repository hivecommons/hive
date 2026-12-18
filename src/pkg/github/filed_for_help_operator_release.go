package github

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// ErrNotFiledForHelp is returned when a maintainer releases an issue that
// carries no filed-for-help marker: there is nothing to hand back.
var ErrNotFiledForHelp = errors.New("issue carries no filed-for-help marker")

// ErrFiledForHelpIssueClosed is returned when the issue to release is
// closed: no agent claims a closed issue, so the release would change nothing.
var ErrFiledForHelpIssueClosed = errors.New("issue is closed")

// ErrFiledForHelpMarkerKept is returned when GitHub accepted the body edit
// but the issue it echoes still carries the marker: the release did not take
// effect, so the dashboard must say so rather than report a release.
var ErrFiledForHelpMarkerKept = errors.New("GitHub accepted the edit but the issue still carries the filed-for-help marker")

// readyBranchRe finds the branch a filer named in a comment such as "Tests
// are ready on branch `quality/x`".
var readyBranchRe = regexp.MustCompile("(?i)\\bbranch\\s+`([^`\\s]+)`")

// filerReadyBranch returns the branch the filer's own latest comment that
// names one points at ("" when none): the work the filer already pushed and
// could not open a pull request for (hivecommons/hive#24893). A comment
// counts as the filer's only when its `-- hive: agent=` trailer names filer,
// because every agent posts under the same forge login and a maintainer or
// another agent may mention a branch too. It reads every page of comments so
// a busy issue does not push the filer's comment out of view. Best effort.
func (c *Client) filerReadyBranch(ctx context.Context, owner, name string, number int, filer string) string {
	var all []*gh.IssueComment
	opts := &gh.IssueListCommentsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	for page := 0; page < 10; page++ {
		comments, resp, err := c.client.Issues.ListComments(ctx, owner, name, number, opts)
		if err != nil {
			break
		}
		all = append(all, comments...)
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	for i := len(all) - 1; i >= 0; i-- {
		comment := all[i]
		if comment == nil || !c.isHiveAccount(comment.GetUser()) {
			continue
		}
		body := comment.GetBody()
		meta, ok := ParseAttributionTrailer(body)
		if !ok || !strings.EqualFold(meta.Agent, filer) {
			continue
		}
		if m := readyBranchRe.FindStringSubmatch(body); m != nil && validPushBranchName(m[1]) {
			return m[1]
		}
	}
	return ""
}

// ReleaseFiledForHelpByOperator is a maintainer's "Let <filer> work on this"
// from the dashboard (hivecommons/hive#24141): it posts one note naming the
// maintainer and the filer, then drops the filed-for-help marker from the
// issue body, the same strip project.filed_for_help_release_after makes on
// its own (releaseFiledForHelp). The note goes first so the release is never
// unrecorded: a refused note leaves the marker in place. It returns the agent
// the marker named. The caller has verified that actor holds write access on
// repo, which is the bar for editing the issue body on GitHub by hand.
func (c *Client) ReleaseFiledForHelpByOperator(ctx context.Context, repo string, number int, actor, comment string) (string, error) {
	if c == nil || c.client == nil {
		return "", ErrNoGitHubClient
	}
	actor = strings.TrimSpace(actor)
	if actor == "" {
		return "", fmt.Errorf("ReleaseFiledForHelpByOperator: actor is required")
	}
	owner, name := c.splitRepo(repo)
	if err := validateRepoRef(owner, name); err != nil {
		return "", fmt.Errorf("ReleaseFiledForHelpByOperator: %w", err)
	}
	if number <= 0 {
		return "", fmt.Errorf("ReleaseFiledForHelpByOperator: issue number is required")
	}
	issue, _, err := c.client.Issues.Get(ctx, owner, name, number)
	if err != nil {
		return "", fmt.Errorf("reading %s/%s#%d before releasing it: %w", owner, name, number, err)
	}
	if issue.IsPullRequest() {
		return "", ErrDecisionTargetIsPR
	}
	filer := ParseFiledForHelpMarker(issue.GetBody())
	if filer == "" {
		return "", ErrNotFiledForHelp
	}
	if strings.EqualFold(issue.GetState(), "closed") {
		return "", ErrFiledForHelpIssueClosed
	}
	note := FiledForHelpOperatorReleaseNote(actor, filer, comment)
	if branch := c.filerReadyBranch(ctx, owner, name, number, filer); branch != "" {
		note += fmt.Sprintf("\n\n`%s` already pushed its fix to branch `%s`: open the pull request from it on your next pass instead of redoing the work.", filer, branch)
	}
	if err := c.CreateIssueComment(ctx, owner+"/"+name, number, note); err != nil { // writeback:solicited a maintainer's dashboard release of this issue
		return "", fmt.Errorf("posting the release note: %w", err)
	}
	body := stripFiledForHelpMarker(issue.GetBody())
	edited, _, err := c.client.Issues.Edit(ctx, owner, name, number, &gh.IssueRequest{Body: gh.Ptr(body)}) // writeback:solicited a maintainer's dashboard release of this issue
	if err != nil {
		c.retractFiledForHelpReleaseNote(ctx, owner, name, number, filer)
		return "", fmt.Errorf("the release note is posted (with a correction) but dropping the filed-for-help marker failed: %w", err)
	}
	if ParseFiledForHelpMarker(edited.GetBody()) != "" {
		c.retractFiledForHelpReleaseNote(ctx, owner, name, number, filer)
		return "", fmt.Errorf("the release note is posted (with a correction) but %w", ErrFiledForHelpMarkerKept)
	}
	return filer, nil
}

// retractFiledForHelpReleaseNote posts a one-line correction after a release
// whose marker removal failed, so the filer is not left reading "may claim it
// now" while the marker still refuses its claim. Best effort: the maintainer
// already gets the error.
func (c *Client) retractFiledForHelpReleaseNote(ctx context.Context, owner, name string, number int, filer string) {
	_ = c.CreateIssueComment(ctx, owner+"/"+name, number, FiledForHelpReleaseFailedNote(filer)) // writeback:solicited corrects the release note a maintainer's dashboard release just posted
}

// FiledForHelpReleaseFailedNote is the correction posted when the marker could
// not be removed after the release note went out.
func FiledForHelpReleaseFailedNote(filer string) string {
	return fmt.Sprintf("Correction: the release note above did not take effect. The filed-for-help marker is still on this issue, so `%s` cannot claim it yet. A maintainer can retry the release from the Hive dashboard.", filer)
}

// FiledForHelpOperatorReleaseNote is the note a maintainer's release posts on
// the issue: who released it, to which agent, and what that changes.
func FiledForHelpOperatorReleaseNote(actor, filer, comment string) string {
	by := "A maintainer"
	if a := strings.TrimPrefix(strings.TrimSpace(actor), "@"); a != "" {
		by = "@" + a
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s released this issue to `%s` from the Hive dashboard. `%s` filed it without `--claim`, which kept it off the issue; the filed-for-help marker is removed, so `%s` may claim it now.", by, filer, filer, filer)
	if c := strings.TrimSpace(comment); c != "" {
		fmt.Fprintf(&b, "\n\n%s", c)
	}
	return b.String()
}

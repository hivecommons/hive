package github

import (
	"context"
	"errors"
	"fmt"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// ErrNotFiledForHelp is returned when a maintainer releases an issue that
// carries no filed-for-help marker: there is nothing to hand back.
var ErrNotFiledForHelp = errors.New("issue carries no filed-for-help marker")

// ErrFiledForHelpIssueClosed is returned when the issue to release is
// closed: no agent claims a closed issue, so the release would change nothing.
var ErrFiledForHelpIssueClosed = errors.New("issue is closed")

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
	if err := c.CreateIssueComment(ctx, owner+"/"+name, number, note); err != nil { // writeback:solicited a maintainer's dashboard release of this issue
		return "", fmt.Errorf("posting the release note: %w", err)
	}
	body := stripFiledForHelpMarker(issue.GetBody())
	if _, _, err := c.client.Issues.Edit(ctx, owner, name, number, &gh.IssueRequest{Body: gh.Ptr(body)}); err != nil { // writeback:solicited a maintainer's dashboard release of this issue
		return "", fmt.Errorf("dropping the filed-for-help marker: %w", err)
	}
	return filer, nil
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

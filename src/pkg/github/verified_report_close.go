package github

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Reads for closing an issue on a worker's verified "nothing is left" report
// (hivecommons/hive#27312). The decision is the dashboard's
// (contribute_verdict_close_verified.go); this file only reads what it needs.

// CitedItem is what one number a report cites is on the forge.
type CitedItem struct {
	Repo   string
	Number int
	// Found is false when the number names nothing readable (a 404).
	Found bool
	// PullRequest is false for an issue. Merged and State ("open", "closed")
	// say where a pull request stands.
	PullRequest bool
	Merged      bool
	State       string
	// MergedAt, PRAuthor and PRURL are read only for a pull request; the claim
	// the close records in the ledger carries them, and MergedAt anchors the
	// issue check-run hold ("a later run failed after the merge").
	MergedAt time.Time
	PRAuthor string
	PRURL    string
	// Title and Body are the pull request's own text, read for
	// PRTextReferencesIssue. Empty for an issue.
	Title string
	Body  string
}

// String is owner/repo#N.
func (i CitedItem) String() string { return fmt.Sprintf("%s#%d", i.Repo, i.Number) }

// CitedItem reads one cited number: whether it is a pull request and whether
// that pull request is merged.
func (c *Client) CitedItem(ctx context.Context, repo string, number int) (CitedItem, error) {
	if c == nil || c.client == nil {
		return CitedItem{}, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	out := CitedItem{Repo: owner + "/" + name, Number: number}
	ctx = WithRESTCaller(ctx, "hive:verified_report_close")
	issue, resp, err := c.client.Issues.Get(ctx, owner, name, number)
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			return out, nil
		}
		return out, fmt.Errorf("reading %s: %w", out, err)
	}
	if issue == nil {
		return out, nil
	}
	out.Found, out.State = true, strings.ToLower(strings.TrimSpace(issue.GetState()))
	if !issue.IsPullRequest() {
		return out, nil
	}
	out.PullRequest = true
	pr, _, err := c.client.PullRequests.Get(ctx, owner, name, number)
	if err != nil {
		return out, fmt.Errorf("reading pull request %s: %w", out, err)
	}
	out.Merged = pr.GetMerged() || !pr.GetMergedAt().IsZero()
	out.MergedAt = pr.GetMergedAt().Time
	out.PRAuthor = safeGetLogin(pr.GetUser())
	out.PRURL = pr.GetHTMLURL()
	out.Title, out.Body = pr.GetTitle(), pr.GetBody()
	return out, nil
}

// PRTextReferencesIssue reports whether a pull request's title or body names
// the issue: the same reading the Activity Monitor uses to link a pull request
// to the issues it talks about (PRReferencedIssues: a closing keyword, a
// reference keyword, a parenthesised title reference, or a mention in the
// first paragraph). From another repository only the full spelling counts,
// `owner/repo#N` or the issue's URL, because a bare `#N` there is that
// repository's own number.
func PRTextReferencesIssue(title, body, prRepo string, prNumber int, issueRepo string, issue int) bool {
	if issue <= 0 || strings.TrimSpace(issueRepo) == "" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(prRepo), strings.TrimSpace(issueRepo)) {
		for _, ref := range PRReferencedIssues(title, body, issueRepo, prNumber) {
			if ref.Number == issue {
				return true
			}
		}
		return false
	}
	full := regexp.MustCompile(`(?i)(?:^|[^\w/.-]|github\.com/)` + regexp.QuoteMeta(issueRepo) + `(?:#|/issues/)` + strconv.Itoa(issue) + `(?:[^0-9]|$)`)
	return full.MatchString(title) || full.MatchString(body)
}

// IssueCloseFacts is what an issue says about itself before the hive closes it
// on a report.
type IssueCloseFacts struct {
	State  string
	Title  string
	Body   string
	Labels []string
	// PullRequest is true when the number is a pull request, which is never
	// closed this way.
	PullRequest bool
}

// IssueCloseFacts reads the issue's state, body and labels.
func (c *Client) IssueCloseFacts(ctx context.Context, repo string, number int) (IssueCloseFacts, error) {
	if c == nil || c.client == nil {
		return IssueCloseFacts{}, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	issue, _, err := c.client.Issues.Get(WithRESTCaller(ctx, "hive:verified_report_close"), owner, name, number)
	if err != nil {
		return IssueCloseFacts{}, fmt.Errorf("reading %s/%s#%d: %w", owner, name, number, err)
	}
	if issue == nil {
		return IssueCloseFacts{}, fmt.Errorf("reading %s/%s#%d: no issue returned", owner, name, number)
	}
	out := IssueCloseFacts{State: strings.ToLower(strings.TrimSpace(issue.GetState())), Title: issue.GetTitle(), Body: issue.GetBody(), PullRequest: issue.IsPullRequest()}
	for _, l := range issue.Labels {
		if n := strings.TrimSpace(l.GetName()); n != "" {
			out.Labels = append(out.Labels, n)
		}
	}
	return out, nil
}

// uncheckedTaskBoxRE is one unticked task-list box at the start of a list item.
var uncheckedTaskBoxRE = regexp.MustCompile(`(?m)^[ \t>]*(?:[-*+]|\d+[.)])[ \t]+\[ \]`)

// UncheckedTaskBoxes counts the unticked task-list boxes in an issue body.
// Unlike TrackerTaskProgress it counts every box, not only the ones that name
// another issue: any open box says the author still expects something.
func UncheckedTaskBoxes(body string) int {
	return len(uncheckedTaskBoxRE.FindAllStringIndex(body, -1))
}

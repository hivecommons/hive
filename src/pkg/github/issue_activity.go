package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/config"
)

// IssueActivity is one issue's open and close times as GitHub records them,
// for the evidence card's work-balance panel (hivecommons/hive#12517): the
// hive's audit log only sees the issue writes the hive mediated, so humans
// and third-party bots were invisible there. This is GitHub truth for every
// author.
type IssueActivity struct {
	Repo      string    `json:"repo"`
	Number    int       `json:"number"`
	Author    string    `json:"author"`
	Kind      string    `json:"kind"`
	CreatedAt time.Time `json:"created_at"`
	ClosedAt  time.Time `json:"closed_at,omitzero"`
	// The rest is for the work flow chart (hivecommons/hive#28087), read from
	// the same listing. A record written before it exists has none of it; the
	// rollup's per-repository coverage says from when on every record does.
	//
	// StateReason is GitHub's reason for a closed issue: "completed",
	// "not_planned" or "duplicate"; "" while it is open.
	StateReason string `json:"state_reason,omitempty"`
	// Labels are only the labels that say who filed the issue or why it was
	// closed (issueActivityKeepsLabel).
	Labels []string `json:"labels,omitempty"`
	// Human and Trusted are isHumanAuthor and issueAuthorTrusted, the answers
	// the Activity monitor's own issue rows carry.
	Human   bool   `json:"human,omitempty"`
	Trusted bool   `json:"trusted,omitempty"`
	Title   string `json:"title,omitempty"`
	// Merged and Stage are not GitHub's: the dashboard's collector stamps them
	// from the hive's own records, which forget sooner than this one does.
	// Merged: a merged pull request worked on the issue. Stage: the furthest
	// stage it is known to have reached.
	Merged bool   `json:"merged,omitempty"`
	Stage  string `json:"stage,omitempty"`
	// Parent is the issue this one is a sub-issue of, as owner/name#number:
	// GitHub's own link, else the marker the hive writes into a split issue
	// (hivecommons/hive#28299).
	Parent string `json:"parent,omitempty"`
	// Workers and MergedBy are stamped like Merged and Stage: who opened a
	// pull request for the issue, and who merged one, in the dashboard's own
	// ids (work_flow_people.go).
	Workers  []string `json:"workers,omitempty"`
	MergedBy []string `json:"merged_by,omitempty"`
}

// Detailed reports a record that carries the work flow chart's facts. Every
// issue has a title, so a record without one was written before they were kept.
func (a IssueActivity) Detailed() bool { return a.Title != "" }

// DuplicateLabel marks an issue or pull request closed as a duplicate.
const DuplicateLabel = "duplicate"

// issueActivityKeepsLabel reports a label worth keeping in the rollup.
func issueActivityKeepsLabel(name string) bool {
	return config.IsOriginLabel(name) || config.IsAgentLaneLabel(name) ||
		strings.EqualFold(strings.TrimSpace(name), DuplicateLabel) ||
		strings.EqualFold(strings.TrimSpace(name), SupersededLabel) ||
		strings.EqualFold(strings.TrimSpace(name), rfcLabel)
}

// rfcLabel marks an RFC (rfcnotify.RFCLabel, a package that imports this one).
const rfcLabel = "rfc"

var issueActivityParentURL = regexp.MustCompile(`/repos/([^/]+/[^/]+)/issues/(\d+)$`)

// issueActivityParent is the parent of an issue in repo, "" for none.
func issueActivityParent(repo, parentURL, body string) string {
	if m := issueActivityParentURL.FindStringSubmatch(parentURL); m != nil {
		return m[1] + "#" + m[2]
	}
	parentRepo, n := ParseParentMarkerRef(body)
	if n <= 0 {
		return ""
	}
	if parentRepo == "" {
		parentRepo = repo
	}
	return parentRepo + "#" + strconv.Itoa(n)
}

// IssueActivityListing is one repository's listing. CompleteSince is the
// instant from which it holds every issue updated in the repository: the
// requested start, or later when the page cap cut the listing short.
type IssueActivityListing struct {
	Repo          string
	Issues        []IssueActivity
	CompleteSince time.Time
	// NextPage is where the page cap stopped the listing, 0 when it did not.
	// MoreIssueActivity goes on from there.
	NextPage int
}

// IssueActivityKey is the owner/repo#number key the durable rollup uses.
func IssueActivityKey(repo string, number int) string {
	return strings.ToLower(repo) + "#" + fmt.Sprint(number)
}

const (
	issueActivityPerPage  = 100
	issueActivityMaxPages = 20
	// issueActivityMorePages is how far one MoreIssueActivity call goes.
	issueActivityMorePages = 10
	// Author kinds; the same vocabulary as evidence.Author.Kind.
	issueActivityKindHuman = "human"
	issueActivityKindAgent = "agent"
	issueActivityKindBot   = "bot"
)

// IssueActivityAuthorKind classifies an issue author the way the evidence
// backfill classifies PR authors: an attribution trailer or hive identity
// footer in the body is an agent, a GitHub Bot account (or [bot] login) is a
// bot, everything else is a human. The hive's own App account files agent
// issues, so the body must be checked before the account type.
func IssueActivityAuthorKind(login, accountType, body string) string {
	if _, ok := ParseAttributionTrailer(body); ok {
		return issueActivityKindAgent
	}
	if authorkind.HasIdentityFooter(body) {
		return issueActivityKindAgent
	}
	if strings.EqualFold(accountType, "Bot") || strings.HasSuffix(strings.ToLower(login), "[bot]") {
		return issueActivityKindBot
	}
	return issueActivityKindHuman
}

// IssueActivitySince lists every issue in repo updated at or after since
// (opening and closing both bump updated_at, so this is every issue opened
// or closed in the window) and returns their open/close times. Pull
// requests are skipped. Sheds under REST budget pressure like the MTTR
// lookups, returning an error so the caller keeps its last rollup.
func (c *Client) IssueActivitySince(ctx context.Context, repo string, since time.Time) ([]IssueActivity, error) {
	listing, err := c.ListIssueActivity(ctx, repo, since)
	if err != nil {
		return nil, err
	}
	return listing.Issues, nil
}

// ListIssueActivity is IssueActivitySince that also says how far back the
// listing really reaches.
func (c *Client) ListIssueActivity(ctx context.Context, repo string, since time.Time) (IssueActivityListing, error) {
	return c.listIssueActivity(ctx, repo, since, 0, issueActivityMaxPages)
}

// MoreIssueActivity is the next few pages of a listing the cap cut short. The
// list is sorted by update time, newest first, so whatever changes between two
// calls only pushes rows down it: a row can come twice, never be skipped.
func (c *Client) MoreIssueActivity(ctx context.Context, repo string, since time.Time, page int) (IssueActivityListing, error) {
	return c.listIssueActivity(ctx, repo, since, page, issueActivityMorePages)
}

// listIssueActivity reads pages pages from page on; page 0 is the start.
func (c *Client) listIssueActivity(ctx context.Context, repo string, since time.Time, page, pages int) (IssueActivityListing, error) {
	listing := IssueActivityListing{Repo: repo, CompleteSince: since.UTC()}
	if c == nil || c.client == nil {
		return listing, fmt.Errorf("github client not configured")
	}
	if c.shouldShedMTTRIssueFetches() {
		return listing, fmt.Errorf("github REST budget below reserve %d; skipping issue activity for %s", lowValueRESTBudgetFloor, repo)
	}
	owner, name := c.splitRepo(repo)
	q := url.Values{"state": {"all"}, "since": {since.UTC().Format(time.RFC3339)}, "sort": {"updated"}, "direction": {"desc"},
		"per_page": {strconv.Itoa(issueActivityPerPage)}}
	next := page
	var oldest time.Time
	for range pages {
		if next > 0 {
			q.Set("page", strconv.Itoa(next))
		}
		// Issues.ListByRepo drops the parent link, so the rows are decoded here.
		req, err := c.client.NewRequest(http.MethodGet, fmt.Sprintf("repos/%s/%s/issues?%s", owner, name, q.Encode()), nil)
		if err != nil {
			return listing, err
		}
		var issues []*issueWithDependencies
		resp, err := c.client.Do(ctx, req, &issues)
		if err != nil {
			return listing, fmt.Errorf("listing issues for %s since %s: %w", repo, since.Format(time.RFC3339), err)
		}
		for _, is := range issues {
			if is == nil {
				continue
			}
			// Sorted by update time, newest first; pull requests count too.
			oldest = is.GetUpdatedAt().Time.UTC()
			if is.IsPullRequest() || is.GetNumber() <= 0 {
				continue
			}
			a := IssueActivity{
				Repo:      repo,
				Number:    is.GetNumber(),
				Author:    is.GetUser().GetLogin(),
				Kind:      IssueActivityAuthorKind(is.GetUser().GetLogin(), is.GetUser().GetType(), is.GetBody()),
				CreatedAt: is.GetCreatedAt().Time.UTC(),
				Title:     is.GetTitle(),
				Human:     c.isHumanAuthor(is.GetUser()),
				Trusted:   c.issueAuthorTrusted(&is.Issue),
				Parent:    issueActivityParent(owner+"/"+name, is.ParentIssueURL, is.GetBody()),
			}
			for _, l := range is.Labels {
				if name := l.GetName(); issueActivityKeepsLabel(name) {
					a.Labels = append(a.Labels, name)
				}
			}
			if !is.GetClosedAt().IsZero() && strings.EqualFold(is.GetState(), "closed") {
				a.ClosedAt = is.GetClosedAt().Time.UTC()
				a.StateReason = strings.ToLower(strings.TrimSpace(is.GetStateReason()))
			}
			listing.Issues = append(listing.Issues, a)
		}
		if resp == nil || resp.NextPage == 0 {
			return listing, nil
		}
		next = resp.NextPage
	}
	listing.NextPage = next
	// The page cap ended the listing: it is complete only down to its last row.
	if oldest.After(listing.CompleteSince) {
		listing.CompleteSince = oldest
	}
	return listing, nil
}

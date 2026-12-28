package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// A pushed branch with no pull request is finished work
// (hivecommons/hive#27695). A worker pushes its branch and then asks the hive
// before it opens the pull request; when that create is refused or fails, the
// branch is the whole result of the turn. The hive finds it here, from the
// pushes GitHub recorded, and opens the pull request itself. A branch in a
// contributor's own fork is not in that record and is not found.

// pushedBranchRESTCaller tags the pushed-branch reads.
const pushedBranchRESTCaller = "hive:pushed_branch"

// IssueBranchPush is the newest push to a branch whose name carries an issue's
// number. The zero value is "none".
type IssueBranchPush struct {
	Branch string
	Pusher string
	At     time.Time
}

// NewestIssueBranchPush returns the newest push after since, within the last
// day, that login made to a branch of repo whose name carries number.
// viaHive also counts a push under the hive App's login: a relay pushes with a
// token of the App. A repository whose pushes cannot be found has none; any
// other failed read is an error.
func (c *Client) NewestIssueBranchPush(ctx context.Context, repo string, number int, login string, viaHive bool, since time.Time) (IssueBranchPush, error) {
	var newest IssueBranchPush
	owner, name := c.splitRepo(strings.TrimSpace(repo))
	if owner == "" || name == "" || number <= 0 || c.client == nil {
		return newest, nil
	}
	ctx = WithRESTCaller(ctx, pushedBranchRESTCaller)
	logins := []string{strings.TrimSpace(login)}
	if viaHive && !strings.EqualFold(c.appBotLogin, logins[0]) {
		logins = append(logins, c.appBotLogin)
	}
	for _, actor := range logins {
		if actor == "" {
			continue
		}
		req, err := c.client.NewRequest(http.MethodGet, fmt.Sprintf("repos/%s/%s/activity?actor=%s&time_period=day&per_page=100", owner, name, url.QueryEscape(actor)), nil)
		if err != nil {
			return IssueBranchPush{}, err
		}
		var pushes []struct {
			Ref       string    `json:"ref"`
			Type      string    `json:"activity_type"`
			Timestamp time.Time `json:"timestamp"`
			Actor     *gh.User  `json:"actor"`
		}
		if resp, err := c.client.Do(ctx, req, &pushes); err != nil {
			if resp != nil && resp.StatusCode == http.StatusNotFound {
				continue
			}
			return IssueBranchPush{}, err
		}
		for _, p := range pushes {
			switch p.Type {
			case "", "push", "force_push", "branch_creation":
			default:
				continue
			}
			branch, ok := strings.CutPrefix(p.Ref, "refs/heads/")
			if !ok || !strings.EqualFold(p.Actor.GetLogin(), actor) || !p.Timestamp.After(since) || !p.Timestamp.After(newest.At) {
				continue
			}
			if n, ok := issueFromBranchName(branch); !ok || n != number || DependencyBotBranch(branch, "") {
				continue
			}
			newest = IssueBranchPush{Branch: branch, Pusher: p.Actor.GetLogin(), At: p.Timestamp}
		}
	}
	return newest, nil
}

// ErrPushedBranchNotOpened wraps every reason OpenPRForPushedBranch declines a
// branch it found: the branch or the issue does not allow it.
var ErrPushedBranchNotOpened = errors.New("the pushed branch gets no pull request")

// OpenPRForPushedBranch opens the pull request for the branch login pushed for
// repo#number since then, and returns it with the branch. A zero result with
// no error means there is nothing to open: no such branch, or an open pull
// request already covers the issue. login must be a known contributor, and the
// branch must pass the rule for every branch the hive opens for a worker
// (blockedOwnerBranchRefusal).
//
// ownTask says that since is when the hive gave login this issue and that no
// other worker got it later. Every relay pushes under the hive App's one login,
// so such a push names no worker: it counts as login's only with ownTask, and
// only when every push to the branch came after since. Without ownTask only
// pushes under login's own account count. base picks the base branch from the issue; ""
// is the repository's default branch.
func (c *Client) OpenPRForPushedBranch(ctx context.Context, repo string, number int, login string, since time.Time, ownTask bool, base func(title, body string, labels []string) string) (CreatePRResult, string, error) {
	if c == nil || c.client == nil {
		return CreatePRResult{}, "", ErrNoGitHubClient
	}
	login = strings.TrimSpace(login)
	repo = c.qualifyRepoName(repo)
	if number <= 0 || login == "" || !c.isManagedRepo(repo) || !c.isParkTextContributor(login) {
		return CreatePRResult{}, "", nil
	}
	push, err := c.NewestIssueBranchPush(ctx, repo, number, login, ownTask, since)
	if err != nil || push.Branch == "" {
		return CreatePRResult{}, "", err
	}
	declined := func(why string) (CreatePRResult, string, error) {
		return CreatePRResult{}, push.Branch, fmt.Errorf("%w: %s", ErrPushedBranchNotOpened, why)
	}
	owner, name := c.splitRepo(repo)
	ctx = WithRESTCaller(ctx, pushedBranchRESTCaller)
	issue, _, err := c.client.Issues.Get(ctx, owner, name, number)
	if err != nil {
		return CreatePRResult{}, push.Branch, fmt.Errorf("read %s#%d: %w", repo, number, err)
	}
	if issue.IsPullRequest() || strings.EqualFold(issue.GetState(), "closed") {
		return declined("the issue is not open")
	}
	target := blockedIssueTarget{repo: repo, number: number}
	if _, _, _, _, covered := c.blockedOwnerCoveringPR(ctx, target); covered {
		return CreatePRResult{}, "", nil
	}
	// In any state: a branch whose pull request was closed was answered, and
	// the hive does not open it again.
	prior, _, err := c.client.PullRequests.List(ctx, owner, name, &gh.PullRequestListOptions{
		State: "all", Head: owner + ":" + push.Branch, ListOptions: gh.ListOptions{PerPage: 1}})
	if err != nil {
		return CreatePRResult{}, push.Branch, fmt.Errorf("read the branch's pull requests: %w", err)
	}
	if len(prior) > 0 {
		return declined("the branch already had pull request #" + strconv.Itoa(prior[0].GetNumber()))
	}
	ask := &blockedStepAsk{login: push.Pusher, at: time.Now()}
	if !strings.EqualFold(push.Pusher, login) {
		ask.since = since
	}
	if refusal := c.blockedOwnerBranchRefusal(ctx, target, push.Branch, ask); refusal != "" {
		return declined(refusal)
	}
	labels := make([]string, 0, len(issue.Labels))
	for _, l := range issue.Labels {
		labels = append(labels, l.GetName())
	}
	baseBranch := ""
	if base != nil {
		baseBranch = base(issue.GetTitle(), issue.GetBody(), labels)
	}
	title := strings.TrimSpace(issue.GetTitle())
	if title == "" {
		title = "Work from branch " + push.Branch + " for #" + strconv.Itoa(number)
	}
	create, body := c.draftFirstCreate(repo, "Closes #"+strconv.Itoa(number)+"\n\n"+
		"Opened by the hive from branch `"+push.Branch+"`: `"+login+"` pushed this branch for the issue and no pull request was opened for it (hivecommons/hive#27695).")
	res, err := create(ctx, repo, push.Branch, baseBranch, title, body)
	return res, push.Branch, err
}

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
	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/writeback"
)

// A pushed branch with no pull request is finished work
// (hivecommons/hive#27695). A worker pushes its branch and then asks the hive
// before it opens the pull request; when that create is refused or fails, the
// branch is the whole result of the turn. The hive finds it here, from the
// pushes GitHub recorded, and opens the pull request itself. A branch in a
// contributor's own fork is not in that record and is not found.

// pushedBranchRESTCaller tags the pushed-branch reads.
const pushedBranchRESTCaller = "hive:pushed_branch"

// pushedBranchAgent names contributor work to the gates that ask which agent
// opens a pull request, and pushedBranchVia names this path to the open_prs
// gate.
const (
	pushedBranchAgent = "contributor"
	pushedBranchVia   = "pushed-branch"
)

// The level hold is retried here because no queued request brings it back.
const (
	pushedBranchHoldAttempts = 3
	pushedBranchHoldTimeout  = 30 * time.Second
)

// pushedBranchHoldRetryWait is a variable so tests can shrink the wait.
var pushedBranchHoldRetryWait = 2 * time.Second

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
// (blockedOwnerBranchRefusal). A paused repository and one whose open_prs mode
// refuses it get none, and at a hold-gated ACMM level the pull request carries
// the ready-for-review label, as on the relay path (processPRRequestFile).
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
	if c.RepoIsPaused(repo) {
		return declined(RepoPausedReason(repo))
	}
	if reason, refused := c.refuseOpenPRs(pushedBranchAgent, repo, []int{number}, pushedBranchVia); refused {
		return declined(reason)
	}
	// Check the required hold before creating the PR. A refusal after creation
	// would leave the new PR open without its level hold.
	holdByLevel := c.prHoldLabel != nil && c.prHoldLabel(pushedBranchAgent, repo)
	if holdByLevel {
		item := writeback.Item{IsPR: true, HiveAuthored: true}
		if d := c.WritebackAllowed(repo, item, writeback.KindHoldGateNotice, ReadyForReviewLabelName()); !d.Allowed {
			return declined("the required level hold is blocked by writeback: " + d.Detail)
		}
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
		"Opened by the hive from branch `"+strings.ReplaceAll(push.Branch, "`", "")+"`: `"+login+"` pushed this branch for the issue and no pull request was opened for it (hivecommons/hive#27695).")
	res, err := create(ctx, repo, push.Branch, baseBranch, title, body)
	if err == nil && !res.AlreadyExisted && !res.IsDuplicate() && holdByLevel {
		if herr := c.holdPushedBranchPR(ctx, repo, res.Number); herr != nil {
			err = fmt.Errorf("pull request #%d was opened but its level hold could not be applied: %w", res.Number, herr)
		}
	}
	return res, push.Branch, err
}

// holdPushedBranchPR puts the ACMM level hold on a pull request this path just
// opened: the ready-for-review label, its recorded source and the notice that
// explains it, as the pull request relay does.
func (c *Client) holdPushedBranchPR(ctx context.Context, repo string, number int) error {
	// The pull request exists, so the hold gets its own time.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pushedBranchHoldTimeout)
	defer cancel()
	ctx = WithParkIntent(ctx, ParkIntent{
		Producer: "pr-open-hold",
		Facts:    askpolicy.Facts{Kind: askpolicy.KindPR, Author: askpolicy.TrustHive},
	})
	var err error
	for attempt := 1; attempt <= pushedBranchHoldAttempts; attempt++ {
		if attempt > 1 {
			select {
			case <-ctx.Done():
				return err
			case <-time.After(pushedBranchHoldRetryWait):
			}
		}
		if err = c.AddLabels(ctx, repo, number, []string{ReadyForReviewLabelName()}); err != nil { // writeback:gated: OpenPRForPushedBranch checks KindHoldGateNotice before creation
			continue
		}
		owner, name := c.splitRepo(repo)
		if serr := RecordHoldSource(HoldKindPR, owner+"/"+name, number, HoldSourceLevelGate); serr != nil {
			c.logger.Debug("pushed branch: level-gate hold source not recorded", "repo", repo, "number", number, "error", serr)
		}
		if err = c.ensureLevelHoldNotice(ctx, repo, number, pushedBranchAgent); err == nil {
			return nil
		}
	}
	return err
}

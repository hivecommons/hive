package automerge

// Fork-PR automation (operator plan P0-2).
//
// Two stalls happened repeatedly on fork pull requests and both needed a
// person:
//
//   - Prow's trigger plugin runs presubmits only for a trusted user or a PR
//     wearing `ok-to-test`. Sixteen fork PRs arrived in two weeks and eleven
//     waited for someone to add the label by hand. Part A applies it
//     automatically, once per head, after a short soak and only on a PR that
//     is not a draft, not held and not authored by a bot — except the hive
//     App's own fork PRs, which the opt-in
//     auto_merge.fork_prs.ok_to_test.app_own admits (hivecommons/hive#24266):
//     the App cannot release its own PR's presubmits any other way.
//
// The structural `native-queue-policy` failure on a fork head is not
// automated: re-homing would publish fork code into the base repository, which
// v6 refuses on every supersede path (supersedeAdoptedPR), so such a PR stays
// with its author and escalates to a person.
//
// The label asks the write-back gate (writeback.KindCIRerun); a refused write
// is logged and skipped, never forced.

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/effects"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

const (
	// forkPRReasonOKToTest is the audit reason for an automatic label.
	forkPRReasonOKToTest = "fork-pr:ok-to-test"
)

// ForkPRAutomationPolicy is the live auto_merge.fork_prs.* policy. The zero
// value is OFF, so a hive that does not wire it sees no behaviour change.
type ForkPRAutomationPolicy struct {
	OKToTestEnabled bool
	OKToTestMinAge  time.Duration
	OKToTestRepos   map[string]bool
	// OKToTestAppOwn is auto_merge.fork_prs.ok_to_test.app_own (default
	// off): the App's own fork PRs get the label too. The App cannot run
	// its PR's presubmits without it, and Prow's trigger plugin holds them
	// for a person's ok-to-test exactly as it does for anyone else's.
	OKToTestAppOwn bool
}

// forkOKToTestRepoAllowed reports whether repo (owner/name) may be labelled.
// An empty allow-list means every watched repository.
func (p ForkPRAutomationPolicy) forkOKToTestRepoAllowed(repo string) bool {
	if !p.OKToTestEnabled {
		return false
	}
	if len(p.OKToTestRepos) == 0 {
		return true
	}
	repo = strings.ToLower(strings.TrimSpace(repo))
	if p.OKToTestRepos[repo] {
		return true
	}
	_, name, ok := strings.Cut(repo, "/")
	return ok && p.OKToTestRepos[name]
}

func (c *Engine) currentForkPRAutomationPolicy() ForkPRAutomationPolicy {
	if c == nil || c.forkPRAutomation == nil {
		return ForkPRAutomationPolicy{}
	}
	return c.forkPRAutomation()
}

// ForkPRAutomationResult counts one pass.
type ForkPRAutomationResult struct {
	Seen     int
	OKToTest int
	Skipped  int
}

// SweepForkPRAutomation runs the fork-PR ok-to-test action over every watched
// repository. It is independent of the merge lanes: a fork PR that cannot
// merge yet still deserves its presubmits.
//
// A repository whose open-PR listing fails is skipped for this pass so it
// cannot stop the others (one repo timing out used to abort the whole pass);
// the first such error is still returned once every repository was visited
// so the caller's warning and transient classification keep seeing it.
func (c *Engine) SweepForkPRAutomation(ctx context.Context, targets SweepTargets) (ForkPRAutomationResult, error) {
	var result ForkPRAutomationResult
	if !c.ready() {
		return result, hgithub.ErrNoGitHubClient
	}
	var firstErr error
	policy := c.currentForkPRAutomationPolicy()
	if !policy.OKToTestEnabled {
		return result, nil
	}
	for _, displayRepo := range c.activeRepos() {
		owner, repo := c.transport.SplitRepo(displayRepo)
		if !targets.selectsRepo(owner + "/" + repo) {
			continue
		}
		prs, skipReason, err := c.openPullRequests(ctx, owner, repo, targets)
		if err != nil {
			if isGitHubStatus(err, http.StatusNotFound) {
				continue
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if skipReason != "" {
			c.info("fork-pr automation skipped repo", "repo", displayRepo, "reason", skipReason)
			continue
		}
		for _, pr := range prs {
			if pr == nil || !c.isForkPR(pr) {
				continue
			}
			if !targets.selects(owner+"/"+repo, pr.GetNumber()) {
				continue
			}
			result.Seen++
			if policy.forkOKToTestRepoAllowed(displayRepo) {
				applied, err := c.reconcileForkOKToTest(ctx, displayRepo, owner, repo, pr, policy)
				switch {
				case err != nil:
					c.warn("fork-pr ok-to-test failed", "repo", displayRepo, "pr", pr.GetNumber(), "error", err)
					result.Skipped++
				case applied:
					result.OKToTest++
				default:
					result.Skipped++
				}
			}
		}
	}
	return result, firstErr
}

// forkOKToTestInput is the eligibility picture for one PR. It is separated
// from the GitHub payload so the matrix is a table test.
type forkOKToTestInput struct {
	FromFork    bool
	Draft       bool
	State       string
	HeadSHA     string
	Author      string
	AuthorType  string
	AppLogin    string
	Labels      []string
	Title       string
	CreatedAt   time.Time
	AppliedHead string
	Now         time.Time
	MinAge      time.Duration
	// AppOwnAllowed is the live auto_merge.fork_prs.ok_to_test.app_own
	// switch: the App's own login is the one bot author it may label.
	AppOwnAllowed bool
}

// forkOKToTestEligible reports whether the label may be applied and, when
// not, a short stable reason for the log.
func forkOKToTestEligible(in forkOKToTestInput) (bool, string) {
	if !in.FromFork {
		return false, "not-fork"
	}
	if in.Draft {
		return false, "draft"
	}
	if state := strings.ToLower(strings.TrimSpace(in.State)); state != "" && state != "open" {
		return false, "not-open"
	}
	if strings.TrimSpace(in.HeadSHA) == "" {
		return false, "head-unknown"
	}
	if forkBotAuthor(in.Author, in.AuthorType, in.AppLogin) {
		// The App's own fork PR is the one bot exception, and only when the
		// operator opted in (#24266): every other bot keeps waiting.
		if !in.AppOwnAllowed || !forkIsAppOwn(in.Author, in.AppLogin) {
			return false, "bot-author"
		}
	}
	if label := forkHoldLabel(in.Labels); label != "" {
		return false, "held:" + label
	}
	if forkWIPTitle(in.Title) {
		return false, "wip-title"
	}
	if hasLabel(in.Labels, prowOkToTestLabel) {
		return false, "already-labelled"
	}
	if in.AppliedHead != "" && strings.EqualFold(in.AppliedHead, in.HeadSHA) {
		return false, "already-applied-head"
	}
	if in.CreatedAt.IsZero() {
		return false, "age-unknown"
	}
	if in.Now.Sub(in.CreatedAt) < in.MinAge {
		return false, "soaking"
	}
	return true, ""
}

// forkBotAuthor reports whether login is a bot: GitHub's Bot type, the
// `[bot]` suffix REST reports, or this hive's App.
func forkBotAuthor(login, userType, appLogin string) bool {
	login = strings.TrimSpace(login)
	if strings.EqualFold(strings.TrimSpace(userType), "Bot") {
		return true
	}
	if strings.HasSuffix(strings.ToLower(login), "[bot]") {
		return true
	}
	return appLogin != "" && normalizeBotLogin(login) == normalizeBotLogin(appLogin)
}

// forkIsAppOwn reports whether login is this hive's App account (compared
// the way forkBotAuthor compares, so `app/acme-hive[bot]` and the REST
// suffix form both match). The App authoring a fork PR is the case
// auto_merge.fork_prs.ok_to_test.app_own admits.
func forkIsAppOwn(login, appLogin string) bool {
	login, appLogin = strings.TrimSpace(login), strings.TrimSpace(appLogin)
	return appLogin != "" && login != "" && normalizeBotLogin(login) == normalizeBotLogin(appLogin)
}

// forkHoldLabel returns the label that holds the PR, "" when none does.
func forkHoldLabel(labels []string) string {
	for _, label := range labels {
		key := strings.ToLower(strings.TrimSpace(label))
		switch {
		case key == "hold", key == "needs-human", key == "wip", key == "do-not-merge/wip",
			strings.HasPrefix(key, "do-not-merge/"):
			return key
		}
	}
	return ""
}

// forkWIPTitle reports a title GitHub does not treat as draft but a
// maintainer marked as work in progress.
func forkWIPTitle(title string) bool {
	t := strings.ToUpper(strings.TrimSpace(title))
	return strings.HasPrefix(t, "WIP") || strings.HasPrefix(t, "[WIP]") || strings.HasPrefix(t, "DRAFT:")
}

// reconcileForkOKToTest applies `ok-to-test` when eligible. The head is
// remembered only after a successful write, so a failed API call retries.
func (c *Engine) reconcileForkOKToTest(ctx context.Context, displayRepo, owner, repo string, pr *gh.PullRequest, policy ForkPRAutomationPolicy) (bool, error) {
	number := pr.GetNumber()
	head := strings.TrimSpace(pr.GetHead().GetSHA())
	in := forkOKToTestInput{
		FromFork:    true,
		Draft:       pr.GetDraft(),
		State:       pr.GetState(),
		HeadSHA:     head,
		Author:      hgithub.SafeGetLogin(pr.GetUser()),
		AuthorType:  pr.GetUser().GetType(),
		AppLogin:    c.transport.AppBotLogin(),
		Labels:      labelNames(pr.Labels),
		Title:       pr.GetTitle(),
		CreatedAt:   pr.GetCreatedAt().Time,
		AppliedHead: c.forkOKToTestHead(owner, repo, number),
		Now:         c.now(),
		MinAge:      policy.OKToTestMinAge,

		AppOwnAllowed: policy.OKToTestAppOwn,
	}
	eligible, reason := forkOKToTestEligible(in)
	if !eligible {
		c.debug("fork-pr ok-to-test skipped", "repo", displayRepo, "pr", number, "head", head, "reason", reason)
		return false, nil
	}
	item := writeback.Item{
		Number:    number,
		IsPR:      true,
		Author:    in.Author,
		Labels:    in.Labels,
		CreatedAt: in.CreatedAt,
	}
	if d := c.writebackAllowed(displayRepo, item, writeback.KindCIRerun, prowOkToTestLabel); !d.Allowed {
		c.info("fork-pr ok-to-test withheld by the write-back gate", "repo", displayRepo, "pr", number, "head", head, "reason", d.Reason, "detail", d.Detail)
		return false, nil
	}
	_, err := effects.Execute(ctx, c.mutation, effects.Claim{
		Repo:   owner + "/" + repo,
		Kind:   effects.KindLabelMutation,
		Target: strconv.Itoa(number),
		Actor:  "automerge",
		Inputs: map[string]string{
			"label":    prowOkToTestLabel,
			"head_sha": head,
			"action":   "fork_ok_to_test",
		},
	}, func(ctx context.Context) (effects.Result, error) {
		_, _, apiErr := c.gh.Issues.AddLabelsToIssue(ctx, owner, repo, number, []string{prowOkToTestLabel}) // writeback:gated
		if apiErr != nil {
			return effects.Result{}, effects.NotApplied(apiErr)
		}
		return effects.Result{Provenance: prowOkToTestLabel + "@" + head}, nil
	})
	if err != nil {
		return false, err
	}
	c.rememberForkOKToTestHead(owner, repo, number, head)
	c.info("fork-pr ok-to-test label applied", "repo", displayRepo, "pr", number, "head", head, "author", in.Author, "reason", forkPRReasonOKToTest)
	return true, nil
}

func forkOKToTestKey(owner, repo string, number int) string {
	return strings.ToLower(owner+"/"+repo) + "#" + strconv.Itoa(number)
}

func (c *Engine) forkOKToTestHead(owner, repo string, number int) string {
	c.forkOKToTestMu.Lock()
	defer c.forkOKToTestMu.Unlock()
	return c.forkOKToTestApplied[forkOKToTestKey(owner, repo, number)]
}

func (c *Engine) rememberForkOKToTestHead(owner, repo string, number int, head string) {
	c.forkOKToTestMu.Lock()
	defer c.forkOKToTestMu.Unlock()
	if c.forkOKToTestApplied == nil {
		c.forkOKToTestApplied = make(map[string]string)
	}
	c.forkOKToTestApplied[forkOKToTestKey(owner, repo, number)] = head
}

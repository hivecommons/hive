package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/askpolicy"
	itemblocker "github.com/hivecommons/hive/pkg/blocker"
	"github.com/hivecommons/hive/pkg/forgestate"
	"github.com/hivecommons/hive/pkg/gfi"
)

var ErrReporterConfirmationRequired = errors.New("reporter confirmation required before closing human-filed bug issue")

// ErrClosesOnNextRun is returned by CloseIssue for a self-closing workflow
// issue (gfi.ClosesOnNextRun) unless the caller set
// IssueCloseOptions.AllowTrackingIssue.
var ErrClosesOnNextRun = errors.New("a bot or App opened this issue with the <!-- hive:closes-on-next-run --> marker; its workflow closes it after the next run passes, so the hive does not close it")

type IssueCloseOptions struct {
	OverrideReason          string
	SuppressOverrideComment bool
	// CloseComment is a note posted on the item right before it closes, when
	// the reporter-confirmation override comment below did not already carry
	// the reason. The agent close relay sets it from the agent's reason, so
	// a close never happens without the explanation the agent wrote
	// (hivecommons/hive#25711). Empty posts nothing.
	CloseComment string
	// StateReason, when set, is sent as GitHub's state_reason ("completed" or
	// "not_planned"). Empty leaves GitHub's default.
	StateReason string
	// AllowTrackingIssue lets an explicit human decision close a
	// tracking/archive issue (hivecommons/hive#14613) or a self-closing
	// workflow issue (ErrClosesOnNextRun). Every automated
	// path (close-on-merge, already-done, stale and advisory sweeps) leaves
	// it unset and gets ErrTrackingIssue (or ErrClosesOnNextRun) instead.
	AllowTrackingIssue bool
}

// IssueStateReasonCompleted is GitHub's state_reason for an issue closed
// because it was resolved.
const IssueStateReasonCompleted = "completed"

// IssueStateReasonNotPlanned is GitHub's state_reason for an issue closed
// as not planned: the dedupe-action sweep uses it for an issue closed as a
// duplicate of its survivor (hivecommons/hive#26376).
const IssueStateReasonNotPlanned = "not_planned"

// issueStateReasonReopened is GitHub's state_reason for an open issue that
// was closed before and opened again.
const issueStateReasonReopened = "reopened"

func ReporterConfirmationCloseGateReason(issue *gh.Issue) string {
	return humanFiledBugReason(issue, false)
}

// ReporterConfirmationCloseGateReasonFor is the reporter-confirmation close
// gate for an issue read from another forge (the forge request relay,
// hivecommons/hive#22074): the same human-filed-bug detection and the same
// opt-in markers as ReporterConfirmationCloseGateReason, over the neutral
// fields a forge adapter reports. authorIsHive stands in for GitHub's "the
// author is a Bot" signal: an issue the hive's own account filed is not a
// human report, whatever the forge calls the account. reporterConfirmationOn
// is the operator switch (issues.reporter_confirmation).
func ReporterConfirmationCloseGateReasonFor(labels []string, body, author string, authorIsHive, reporterConfirmationOn bool) string {
	issue := &gh.Issue{Body: gh.Ptr(body), Labels: make([]*gh.Label, 0, len(labels)), User: &gh.User{Login: gh.Ptr(strings.TrimSpace(author))}}
	if authorIsHive {
		// The GitHub detector reads User.Type == "Bot"; a forge reports no
		// account type, so the hive-identity answer is mapped onto it.
		issue.User.Type = gh.Ptr("Bot")
	}
	for _, l := range labels {
		issue.Labels = append(issue.Labels, &gh.Label{Name: gh.Ptr(l)})
	}
	return humanFiledBugReason(issue, reporterConfirmationOn)
}

func (c *Client) reporterConfirmationCloseGateReason(issue *gh.Issue) string {
	return humanFiledBugReason(issue, c.reporterConfirmationGateDefaultEnabled())
}

func (c *Client) CloseIssue(ctx context.Context, repo string, number int, opts IssueCloseOptions) error {
	_, err := c.closeIssue(ctx, repo, number, opts)
	return err
}

// closeIssue is CloseIssue that also reports whether the closed number was a
// pull request (GitHub's issues API closes PRs too), so the issue-request
// watcher can audit a PR close as pr_closed rather than agent_issue_closed.
func (c *Client) closeIssue(ctx context.Context, repo string, number int, opts IssueCloseOptions) (bool, error) {
	if c == nil || c.client == nil {
		return false, ErrNoGitHubClient
	}
	owner, repoName := c.splitRepo(repo)
	if err := validateRepoRef(owner, repoName); err != nil {
		return false, fmt.Errorf("CloseIssue: %w", err)
	}
	if number <= 0 {
		return false, fmt.Errorf("CloseIssue: issue number is required")
	}
	if err := CheckIrreversible(ctx, owner+"/"+repoName, number, false); err != nil {
		return false, fmt.Errorf("CloseIssue: %w", err)
	}

	issue, _, err := c.client.Issues.Get(ctx, owner, repoName, number)
	if err != nil {
		return false, fmt.Errorf("reading issue %s/%s#%d before close: %w", owner, repoName, number, err)
	}
	isPR := issue.IsPullRequest()
	if why, ok := isTrackingIssue(issue); ok && !isPR && !opts.AllowTrackingIssue {
		c.logger.Info("issue close refused: tracking/archive issue",
			"repo", owner+"/"+repoName, "issue", number, "why", why)
		return false, fmt.Errorf("closing issue %s/%s#%d: %w", owner, repoName, number, ErrTrackingIssue)
	}
	// A self-closing workflow issue is closed by the repository's own
	// workflow after its next passing run, never by the hive
	// (hivecommons/hive#21670). An explicit human close still may.
	if !isPR && !opts.AllowTrackingIssue && gfi.ClosesOnNextRun(safeGetLogin(issue.GetUser()), issue.GetBody()) {
		c.logger.Info("issue close refused: its workflow closes it after the next run passes",
			"repo", owner+"/"+repoName, "issue", number)
		return false, fmt.Errorf("closing issue %s/%s#%d: %w", owner, repoName, number, ErrClosesOnNextRun)
	}
	reason := c.reporterConfirmationCloseGateReason(issue)
	overrideReason := strings.TrimSpace(opts.OverrideReason)
	if reason != "" && overrideReason == "" {
		// Ask ONCE. A blocked close is not necessarily a one-shot event: an
		// agent that retries, or several agents converging on the same issue,
		// would otherwise re-notify the reporter on every attempt. Spamming the
		// reporter of a human-filed bug is the same discourtesy this gate
		// exists to prevent, just in the opposite direction.
		if c.hasReporterConfirmationRequest(ctx, owner, repoName, number) {
			if labelErr := c.applyReporterConfirmationLabels(ctx, owner, repoName, number, issue); labelErr != nil {
				return false, fmt.Errorf("%w: %s; additionally failed to label confirmation request: %v", ErrReporterConfirmationRequired, reason, labelErr)
			}
			c.warn("issue close still blocked pending reporter confirmation; request already posted",
				"repo", owner+"/"+repoName,
				"issue", number,
				"reason", reason)
			return false, fmt.Errorf("%w: %s", ErrReporterConfirmationRequired, reason)
		}
		body := reporterConfirmationRequestComment(issue)
		if _, _, commentErr := c.client.Issues.CreateComment(ctx, owner, repoName, number, &gh.IssueComment{Body: gh.Ptr(body)}); commentErr != nil {
			return false, fmt.Errorf("%w: %s; additionally failed to post confirmation request: %v", ErrReporterConfirmationRequired, reason, commentErr)
		}
		if labelErr := c.applyReporterConfirmationLabels(ctx, owner, repoName, number, issue); labelErr != nil {
			return false, fmt.Errorf("%w: %s; additionally failed to label confirmation request: %v", ErrReporterConfirmationRequired, reason, labelErr)
		}
		c.warn("issue close blocked pending reporter confirmation",
			"repo", owner+"/"+repoName,
			"issue", number,
			"reason", reason)
		return false, fmt.Errorf("%w: %s", ErrReporterConfirmationRequired, reason)
	}
	if reason != "" {
		if !opts.SuppressOverrideComment {
			body := fmt.Sprintf("Reporter-confirmation close override used for this human-filed bug-family issue.\n\nReason: %s", overrideReason)
			if _, _, err := c.client.Issues.CreateComment(ctx, owner, repoName, number, &gh.IssueComment{Body: gh.Ptr(body)}); err != nil {
				return false, fmt.Errorf("posting reporter-confirmation override on %s/%s#%d: %w", owner, repoName, number, err)
			}
		}
		c.warn("issue close override used",
			"repo", owner+"/"+repoName,
			"issue", number,
			"reason", reason,
			"override_reason", overrideReason)
	}
	if note := strings.TrimSpace(opts.CloseComment); note != "" && reason == "" {
		if _, _, err := c.client.Issues.CreateComment(ctx, owner, repoName, number, &gh.IssueComment{Body: gh.Ptr(note)}); err != nil { // writeback:solicited the agent asked to close this item with this reason
			return false, fmt.Errorf("posting the close reason on %s/%s#%d: %w", owner, repoName, number, err)
		}
	}

	req := &gh.IssueRequest{State: gh.Ptr("closed")}
	if sr := strings.TrimSpace(opts.StateReason); !isPR && sr != "" {
		req.StateReason = gh.Ptr(sr)
	}
	if _, _, err := c.client.Issues.Edit(ctx, owner, repoName, number, req); err != nil {
		return false, fmt.Errorf("closing issue %s/%s#%d: %w", owner, repoName, number, err)
	}
	if !isPR {
		l := itemblocker.Shared()
		l.Clear(owner+"/"+repoName, number)
		if repo != owner+"/"+repoName {
			l.Clear(repo, number)
		}
	}
	closedKind := forgestate.KindIssue
	if isPR {
		closedKind = forgestate.KindPR
	}
	c.forgeWriteThrough(repo, number, forgestate.Mutation{Op: forgestate.OpClose, Kind: closedKind})
	if _, err := c.client.Issues.RemoveLabelForIssue(ctx, owner, repoName, number, issueNeedsReporterConfirmationLabel); err != nil && !githubStatusError(err, http.StatusNotFound) {
		// Best-effort: the issue is already closed, so a stale label must not fail the close.
		c.logger.Warn("removing reporter-confirmation label after close failed",
			"repo", owner+"/"+repoName, "issue", number, "error", err)
	}
	return isPR, nil
}

// reporterConfirmationRequestMarker identifies a confirmation request the hive
// has already posted. It is the literal opening of the request body, so the
// two cannot drift apart without this file changing.
const reporterConfirmationRequestMarker = "Reporter-confirmation gate:"

// ReporterConfirmationRequestMarker is the marker that identifies a
// confirmation request the hive already posted, for the relays outside this
// package (the forge request relay, hivecommons/hive#22074) that check the
// item's comments before asking again.
func ReporterConfirmationRequestMarker() string {
	return reporterConfirmationRequestMarker
}

// ReporterConfirmationRequestCommentFor renders the ask-once confirmation
// request for an issue read from another forge, with the same text the
// GitHub close path posts.
func ReporterConfirmationRequestCommentFor(reporter string) string {
	return reporterConfirmationRequestComment(&gh.Issue{User: &gh.User{Login: gh.Ptr(strings.TrimSpace(reporter))}})
}

// NeedsReporterConfirmationLabel is the label the close path parks a gated
// issue on while the reporter's confirmation is outstanding.
func NeedsReporterConfirmationLabel() string {
	return issueNeedsReporterConfirmationLabel
}

func (c *Client) applyReporterConfirmationLabels(ctx context.Context, owner, repo string, number int, issue *gh.Issue) error {
	if err := c.EnsureIssueLabel(ctx, owner+"/"+repo, issueNeedsReporterConfirmationLabel, "", ""); err != nil {
		return fmt.Errorf("ensuring %s label: %w", issueNeedsReporterConfirmationLabel, err)
	}
	labels := issueLabelNames(issue.Labels)
	toAdd := make([]string, 0, 2)
	if !labelPresent(labels, issueNeedsReporterConfirmationLabel) {
		toAdd = append(toAdd, issueNeedsReporterConfirmationLabel)
	}
	// A reporter who is a maintainer is asked to confirm the fix: a question
	// for a person, admitted by the one rule as a plain wait
	// (hivecommons/hive#27691), never a decision.
	if reporterHasWriteAccess(ctx, c, owner, repo, safeGetLogin(issue.GetUser())) && !labelPresent(labels, issueNeedsHumanLabel) {
		if _, _, admitted := c.ParkForPerson(ctx, owner+"/"+repo, number, ParkIntent{
			Producer: "reporter-confirmation",
			Facts:    askpolicy.Facts{Kind: askpolicy.KindIssue, OwnerQuestion: reporterConfirmationQuestion},
		}); admitted {
			toAdd = append(toAdd, issueNeedsHumanLabel)
		}
	}
	if len(toAdd) == 0 {
		return nil
	}
	if _, _, err := c.client.Issues.AddLabelsToIssue(ctx, owner, repo, number, toAdd); err != nil {
		return fmt.Errorf("adding labels %v: %w", toAdd, err)
	}
	return nil
}

func reporterHasWriteAccess(ctx context.Context, c *Client, owner, repo, login string) bool {
	login = strings.TrimSpace(login)
	if c == nil || c.client == nil || login == "" {
		return false
	}
	perm, _, err := c.client.Repositories.GetPermissionLevel(ctx, owner, repo, login)
	if err != nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(perm.GetPermission())) {
	case "admin", "maintain", "write":
		return true
	default:
		return false
	}
}

// hasReporterConfirmationRequest reports whether the hive has already asked the
// reporter to confirm. It deliberately fails OPEN (false) when the comments
// cannot be read: a duplicate request is a far smaller harm than silently
// closing with no explanation, and the caller still returns the gate error
// either way. Mirrors checkCommentsForSHA's handling in client.go.
func (c *Client) hasReporterConfirmationRequest(ctx context.Context, owner, repo string, number int) bool {
	opts := &gh.IssueListCommentsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	for {
		comments, resp, err := c.client.Issues.ListComments(ctx, owner, repo, number, opts)
		if err != nil {
			c.warn("failed to list comments for reporter-confirmation check",
				"repo", owner+"/"+repo, "issue", number, "error", err)
			return false
		}
		for _, comment := range comments {
			if strings.Contains(comment.GetBody(), reporterConfirmationRequestMarker) {
				return true
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return false
		}
		opts.Page = resp.NextPage
	}
}

func reporterConfirmationRequestComment(issue *gh.Issue) string {
	reporter := strings.TrimSpace(issue.GetUser().GetLogin())
	if reporter != "" {
		reporter = " @" + reporter
	}
	return reporterConfirmationRequestMarker + " this human-filed bug-family issue opted into reporter verification, so the hive is leaving it open until the reporter confirms the symptom is gone." +
		reporter + ", please confirm when you have verified the fix. A maintainer can still close deliberately by recording an explicit override reason."
}

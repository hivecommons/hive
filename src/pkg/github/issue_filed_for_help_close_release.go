package github

// Filed-for-help close release (hivecommons/hive#24307 change 1, RFC #24265).
//
// The issue-request watcher puts a `hive:filed-for-help <agent>` marker on an
// issue an agent filed without --claim, so the filer does not start it later
// and race a contributor who took it up (hivecommons/hive#17299). The marker
// outlives its reason: every gate that enforces it re-reads the issue body
// live on each pass, and none of them checks whether the issue is still
// open, so after the issue CLOSES the marker still parks a PR at
// stage/085 (kubestellar/docs#8018: green, mergeable, fixing an issue that
// had already closed, held for a maintainer decision that nothing blocked)
// and still refuses the filer's own PR-open request. The decision the marker
// asks for is already made: a closed issue waits for no outside help.
//
// SweepFiledForHelpOnClosedIssues is the fix. For every closed issue whose
// body still carries the marker it strips the marker from the body and posts
// ONE release note under this sweep's own marker. Nothing else: the PRs the
// marker held at stage/085 un-park on their own next pass (the merge gates
// read the issue body live and keep no state), and the claim refusals fall
// away with the marker. The strip and the note go through the write-back
// gate as gate_comment, the same kind project.filed_for_help_release_after's
// claim release uses; a refusal is counted for the dashboard drill-down and
// logged once per reason, and every release is audited as
// filed_for_help_close_released. The caller gates the pass on
// decisions.filed_for_help.release_on_close (default off), so nothing runs
// until an operator opts in.

import (
	"context"
	"fmt"
	"strings"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

// filedForHelpCloseMarker opens the sweep's one release note per issue.
const filedForHelpCloseMarker = "<!-- hive:filed-for-help-released-on-close -->"

// filedForHelpCloseMaxPages bounds the closed-issue listing per repository
// per pass. Issues are listed most-recently-updated first, so an issue that
// just closed - the case the sweep exists for - is at the head of the
// listing whatever else the repository did since. A marker on an issue that
// closed long before the sweep was enabled is reached only as the window
// advances past more recently updated issues, and a maintainer can still
// remove it by hand, as before.
const filedForHelpCloseMaxPages = 10

// FiledForHelpCloseSweepConfig scopes one pass.
type FiledForHelpCloseSweepConfig struct {
	// Repos are the repositories to sweep, as the other reconcile sweeps
	// list them.
	Repos []string
}

// FiledForHelpCloseSweepResult reports one pass.
type FiledForHelpCloseSweepResult struct {
	// Released counts the issues whose marker was stripped.
	Released int `json:"released"`
	// Held counts the releases the write-back gate refused.
	Held int `json:"held"`
	// Skipped counts the closed issues with no marker (the steady state),
	// reopened ones, pull requests and per-issue failures.
	Skipped int `json:"skipped"`
	// Items names the issues released, as owner/repo#number.
	Items []string `json:"items,omitempty"`
}

// SweepFiledForHelpOnClosedIssues strips the filed-for-help marker from
// every closed issue that still carries one and posts the one release note.
// See the file comment.
func (c *Client) SweepFiledForHelpOnClosedIssues(ctx context.Context, cfg FiledForHelpCloseSweepConfig) (*FiledForHelpCloseSweepResult, error) {
	if c == nil {
		return nil, ErrNoGitHubClient
	}
	result := &FiledForHelpCloseSweepResult{}
	var firstErr error
	for _, repoRef := range cfg.Repos {
		owner, repo := c.splitRepo(repoRef)
		if owner == "" || repo == "" {
			continue
		}
		issues, err := c.listClosedIssues(ctx, owner, repo)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, issue := range issues {
			if issue == nil {
				continue
			}
			if err := c.releaseFiledForHelpOnClosedIssue(ctx, owner, repo, issue, result); err != nil {
				if c.logger != nil {
					c.logger.Warn("filed-for-help close release skipped issue", "repo", repo, "issue", issue.GetNumber(), "error", err)
				}
				result.Skipped++
			}
		}
	}
	return result, firstErr
}

// releaseFiledForHelpOnClosedIssue handles one closed issue: skip everything
// that carries no live marker, then strip it and post the note once.
func (c *Client) releaseFiledForHelpOnClosedIssue(ctx context.Context, owner, repo string, issue *gh.Issue, result *FiledForHelpCloseSweepResult) error {
	number := issue.GetNumber()
	if issue.IsPullRequest() || strings.EqualFold(strings.TrimSpace(issue.GetState()), "open") {
		// A pull request never carries the issue-family marker, and an issue
		// reopened since the listing means the marker binds again: both are
		// not this sweep's business.
		result.Skipped++
		return nil
	}
	filer := ParseFiledForHelpMarker(issue.GetBody())
	if filer == "" {
		// The steady state: a closed issue with no marker binds nobody.
		result.Skipped++
		return nil
	}
	comments, err := c.listIssueComments(ctx, owner, repo, number)
	if err != nil {
		return err
	}
	alreadyNoted := false
	for _, cm := range comments {
		if cm != nil && c.isHiveAccount(cm.GetUser()) && strings.Contains(cm.GetBody(), filedForHelpCloseMarker) {
			alreadyNoted = true
			break
		}
	}
	note := filedForHelpCloseNote(filer)
	item := c.WritebackItemForIssue(Issue{Number: number, Author: safeGetLogin(issue.GetUser()), Labels: issueLabelNames(issue.Labels), CreatedAt: issue.GetCreatedAt().Time})
	if d := c.WritebackAllowed(owner+"/"+repo, item, writeback.KindGateComment, note); !d.Allowed {
		c.noteFiledForHelpCloseHeld(owner, repo, number, d)
		result.Held++
		return nil
	}
	body := stripFiledForHelpMarker(issue.GetBody())
	if _, _, err := c.client.Issues.Edit(ctx, owner, repo, number, &gh.IssueRequest{Body: gh.Ptr(body)}); err != nil { // writeback:gated
		return fmt.Errorf("dropping the filed-for-help marker on %s/%s#%d: %w", owner, repo, number, err)
	}
	if !alreadyNoted {
		// Best effort, like the claim release: the strip is what releases
		// the parked PRs, so a note that fails to post is logged and not
		// retried (the next pass finds no marker and skips the issue).
		if _, _, err := c.client.Issues.CreateComment(ctx, owner, repo, number, &gh.IssueComment{Body: gh.Ptr(note)}); err != nil { // writeback:gated
			if c.logger != nil {
				c.logger.Warn("filed-for-help close release: posting the note failed", "repo", repo, "issue", number, "error", err)
			}
		}
	}
	result.Released++
	result.Items = append(result.Items, fmt.Sprintf("%s/%s#%d", owner, repo, number))
	c.recordWriteAudit(AuditActionFiledForHelpCloseReleased, hiveWriteMeta(),
		WriteTarget{Repo: owner + "/" + repo, Number: number},
		"filer", filer)
	if c.logger != nil {
		c.logger.Info("FILED-FOR-HELP-CLOSE-RELEASE", "repo", repo, "issue", number, "filer", filer)
	}
	return nil
}

// noteFiledForHelpCloseHeld logs that the write-back gate refused the
// release, once per issue and reason (the same hold memory the park re-check
// and the stale gate-proposal sweep use).
func (c *Client) noteFiledForHelpCloseHeld(owner, repo string, number int, d writeback.Decision) {
	if c.WritebackGate() != nil && c.WritebackGate().NoteHeld(owner+"/"+repo, number, writeback.KindGateComment, d.Reason) && c.logger != nil {
		c.logger.Log(context.Background(), writebackHoldLevel(d.Reason), "filed-for-help close release held by writeback gate",
			"repo", repo, "issue", number, "reason", d.Reason, "detail", d.Detail)
	}
}

// listClosedIssues lists a repository's closed issues, most recently updated
// first, bounded by filedForHelpCloseMaxPages.
func (c *Client) listClosedIssues(ctx context.Context, owner, repo string) ([]*gh.Issue, error) {
	opts := &gh.IssueListByRepoOptions{
		State:       "closed",
		Sort:        "updated",
		Direction:   "desc",
		ListOptions: gh.ListOptions{PerPage: 100},
	}
	var out []*gh.Issue
	for page := 0; page < filedForHelpCloseMaxPages; page++ {
		issues, resp, err := c.client.Issues.ListByRepo(ctx, owner, repo, opts)
		if err != nil {
			return out, fmt.Errorf("listing closed issues for %s/%s: %w", owner, repo, err)
		}
		out = append(out, issues...)
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.ListOptions.Page = resp.NextPage
	}
	return out, nil
}

// filedForHelpCloseNote renders the release note. It names the filer the
// marker carried and says why the marker is moot, so a person reading the
// closed issue knows what the hive did and why. Deterministic per filer, so
// an unchanged pass posts nothing new.
func filedForHelpCloseNote(filer string) string {
	var b strings.Builder
	b.WriteString(filedForHelpCloseMarker)
	fmt.Fprintf(&b, "\nThis issue is closed, so the hive removed the filed-for-help marker `%s` that was left on it when it was filed without `--claim`.\n\n", FiledForHelpMarker(filer))
	b.WriteString("The marker bound the filer out while the issue waited for outside help; a closed issue waits for nothing, so the marker was moot. Any pull request the marker still held at stage/085 releases on its next pass, and the filer's own claim refusal falls away with the marker.\n\n")
	b.WriteString("The marker is not put back if the issue is reopened; a claim another holder has on a reopened issue is the claim ledger's business, as ever.")
	return b.String()
}

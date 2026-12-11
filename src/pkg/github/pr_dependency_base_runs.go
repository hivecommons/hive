package github

import (
	"context"
	"fmt"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

type dependencyBuildStatus struct {
	wait   bool
	passed []string
	failed []string
}

// Cache the evidence, not the verdict: two repositories can depend on the
// same target but require different workflows.
type dependencyBaseRuns map[string]*gh.WorkflowRun

func (c *Client) dependencyBuildStatus(ctx context.Context, target blockedPRTarget, checks []string, cache map[string]blockedPRTargetState, res *BlockedPRSweepResult) dependencyBuildStatus {
	if len(checks) == 0 {
		return dependencyBuildStatus{}
	}
	st := cache[target.key()]
	if st.baseRuns == nil {
		runs, err := c.readDependencyBaseRuns(ctx, target)
		if err != nil {
			res.Errors++
			c.logger.Warn("blocked PR sweep: dependency builds unreadable; keeping hold", "target", target.ref(), "error", err)
			runs = dependencyBaseRuns{} // no evidence; retry next pass
		}
		st.baseRuns = runs
		cache[target.key()] = st
	}
	return st.baseRuns.status(checks)
}

func (c *Client) readDependencyBaseRuns(ctx context.Context, target blockedPRTarget) (dependencyBaseRuns, error) {
	owner, repo := c.splitRepo(target.repo)
	pr, _, err := c.client.PullRequests.Get(ctx, owner, repo, target.number)
	if err != nil {
		return nil, err
	}
	branch, sha := pr.GetBase().GetRef(), pr.GetMergeCommitSHA()
	if !pr.GetMerged() || branch == "" || sha == "" {
		return nil, fmt.Errorf("merge commit and base branch not confirmed for %s", target.ref())
	}
	opts := &gh.ListWorkflowRunsOptions{Branch: branch, HeadSHA: sha, Event: "push", ListOptions: gh.ListOptions{PerPage: 100}}
	latest := dependencyBaseRuns{}
	for {
		page, resp, err := c.client.Actions.ListRepositoryWorkflowRuns(ctx, owner, repo, opts)
		if err != nil {
			return nil, err
		}
		if page == nil {
			return nil, fmt.Errorf("empty workflow run response for %s", target.ref())
		}
		for _, run := range page.WorkflowRuns {
			if run.GetHeadSHA() != sha || run.GetHeadBranch() != branch || run.GetEvent() != "push" {
				continue
			}
			old := latest[run.GetName()]
			if old == nil || run.GetID() > old.GetID() || (run.GetID() == old.GetID() && run.GetRunAttempt() > old.GetRunAttempt()) {
				latest[run.GetName()] = run
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return latest, nil
		}
		opts.Page = resp.NextPage
	}
}

func (runs dependencyBaseRuns) status(checks []string) dependencyBuildStatus {
	var result dependencyBuildStatus
	for _, name := range checks {
		run := runs[name]
		if run.GetStatus() != "completed" {
			result.wait = true
			continue
		}
		ref := fmt.Sprintf("run %d", run.GetID())
		if url := run.GetHTMLURL(); url != "" {
			ref = "[" + ref + "](" + url + ")"
		}
		ref = name + " (" + ref + ")"
		if run.GetConclusion() == "success" {
			result.passed = append(result.passed, ref)
		} else {
			result.wait = true
			result.failed = append(result.failed, ref+": "+run.GetConclusion())
		}
	}
	return result
}

func dependencyFailureNote(body string, target blockedPRTarget, failed []string) string {
	if len(failed) == 0 {
		return body
	}
	prefix := "\n\nHive: base-branch push runs for " + target.ref() + " did not succeed: "
	before, after, found := strings.Cut(body, prefix)
	summary := before + prefix + strings.Join(failed, "; ")
	if i := strings.IndexByte(after, '\n'); found && i >= 0 {
		summary += after[i:]
	}
	return summary
}

// Edit only the App's own marker, in place; a still-running build or a repeat
// observation of the same failed run should not produce a notification.
func (c *Client) noteDependencyBuildFailure(ctx context.Context, repo string, pr *gh.PullRequest, labels []string, target blockedPRTarget, comments []*gh.IssueComment, failed []string, res *BlockedPRSweepResult) {
	marker := BlockedOnMarker(target.repo, target.number)
	for _, cm := range comments {
		if !strings.EqualFold(safeGetLogin(cm.GetUser()), c.appBotLogin) || !strings.Contains(cm.GetBody(), marker) {
			continue
		}
		body := dependencyFailureNote(cm.GetBody(), target, failed)
		if body == cm.GetBody() || !c.blockedPRWriteAllowed(repo, pr, labels, body, res) {
			return
		}
		owner, name := c.splitRepo(repo)
		if _, _, err := c.client.Issues.EditComment(ctx, owner, name, cm.GetID(), &gh.IssueComment{Body: &body}); err != nil { // writeback:gated
			res.Errors++
			c.logger.Warn("blocked PR sweep: could not update dependency marker", "repo", repo, "pr", pr.GetNumber(), "error", err)
		} else {
			c.noteCommentEdited()
		}
		return
	}
}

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
	// missing names required workflows with no push run at all on the merge
	// commit: a path-filtered or renamed workflow, or one past retention,
	// never gets one, so the marker says what the hold is waiting for.
	missing []string
	// unread: the runs could not be listed, so there is no evidence to note.
	unread bool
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
			st.baseRunsUnread = true
		}
		st.baseRuns = runs
		cache[target.key()] = st
	}
	if st.baseRunsUnread {
		return dependencyBuildStatus{wait: true, unread: true}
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
		if run == nil {
			result.wait = true
			result.missing = append(result.missing, name)
			continue
		}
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

// dependencyBuildNote brings the marker's notes for target up to date. A
// failed-run note is replaced while runs still fail; the missing-workflow
// note is also dropped once every required workflow has a run, since a push
// run often appears a little after the merge.
func dependencyBuildNote(body string, target blockedPRTarget, build dependencyBuildStatus) string {
	if build.unread {
		return body
	}
	if len(build.failed) > 0 {
		body = replaceDependencyNote(body, "\n\nHive: base-branch push runs for "+target.ref()+" did not succeed: ", strings.Join(build.failed, "; "))
	}
	missing := ""
	if len(build.missing) > 0 {
		missing = strings.Join(build.missing, ", ") + ". A workflow that does not run on this push (path filters, a renamed workflow, expired run history) keeps this hold until it is dropped from `wait_for_base_checks` or the `blocked` label is removed."
	}
	return replaceDependencyNote(body, "\n\nHive: no base-branch push run has appeared for "+target.ref()+" from: ", missing)
}

// replaceDependencyNote sets the one-line note after prefix to text, adding
// it when absent and removing it when text is empty.
func replaceDependencyNote(body, prefix, text string) string {
	before, after, found := strings.Cut(body, prefix)
	if !found {
		if text == "" {
			return body
		}
		return body + prefix + text
	}
	rest := ""
	if i := strings.IndexByte(after, '\n'); i >= 0 {
		rest = after[i:]
	}
	if text == "" {
		return before + rest
	}
	return before + prefix + text + rest
}

// Edit only the App's own marker, in place; a still-running build or a repeat
// observation of the same failed run or missing workflow should not produce a
// notification.
func (c *Client) noteDependencyBuild(ctx context.Context, repo string, pr *gh.PullRequest, labels []string, target blockedPRTarget, comments []*gh.IssueComment, build dependencyBuildStatus, res *BlockedPRSweepResult) {
	marker := BlockedOnMarker(target.repo, target.number)
	for _, cm := range comments {
		if !strings.EqualFold(safeGetLogin(cm.GetUser()), c.appBotLogin) || !strings.Contains(cm.GetBody(), marker) {
			continue
		}
		body := dependencyBuildNote(cm.GetBody(), target, build)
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

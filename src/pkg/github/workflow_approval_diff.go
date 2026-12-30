package github

import (
	"context"
	"errors"
	"slices"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/intent"
	"github.com/hivecommons/hive/pkg/sentinel"
)

// What the hive checks before it lets a held workflow run start by itself,
// and what it tells the person it asks instead (hivecommons/hive#27841).

// The reasons a person must allow a head's held runs.
const (
	// WorkflowApprovalWhyAuthor: neither the author nor the actor is trusted.
	WorkflowApprovalWhyAuthor = "untrusted-author"
	// WorkflowApprovalWhyOff: governor.ci.auto_approve_workflows is off.
	WorkflowApprovalWhyOff = "auto-approval-off"
	// WorkflowApprovalWhyWorkflowFiles: the head changes what CI runs.
	WorkflowApprovalWhyWorkflowFiles = "workflow-files"
	// WorkflowApprovalWhySensitive: the head changes a sensitive path.
	WorkflowApprovalWhySensitive = "sensitive-paths"
	// WorkflowApprovalWhyUnread: the changed files could not be read.
	WorkflowApprovalWhyUnread = "files-not-read"
	// WorkflowApprovalWhyRefused: GitHub refused the hive's approval.
	WorkflowApprovalWhyRefused = "refused-by-github"
)

// The outcomes of WorkflowApprovalDecision.
const (
	WorkflowApprovalApproved     = "approved"
	WorkflowApprovalRefused      = "refused"
	WorkflowApprovalLeftToPerson = "left-to-a-person"
)

const (
	// workflowApprovalDiffShown is how many changed paths Diff carries.
	workflowApprovalDiffShown = 5
	// workflowApprovalDiffMost is where GitHub cuts a file list: one that
	// long may be incomplete, so nothing is concluded from it.
	workflowApprovalDiffMost = 3000
	// workflowApprovalDiffReads is how often a head's files are asked for
	// before a person is asked without them.
	workflowApprovalDiffReads = 3
)

// WorkflowDefinitionPaths are the files that define what CI executes. The
// workflow-approval ask classifies with it, and so does the standing-rules
// feed's change shape (hivecommons/hive#28824).
var WorkflowDefinitionPaths = []string{".github/workflows/**", "**/.github/workflows/**", ".github/actions/**", "**/.github/actions/**", "action.yml", "action.yaml", "**/action.yml", "**/action.yaml"}

// WorkflowApprovalDiff is what a head changes, as the ask states it.
type WorkflowApprovalDiff struct {
	// Files are the first changed paths and Total how many there are.
	Files []string `json:"files,omitempty"`
	Total int      `json:"total"`
	// WorkflowFiles and SensitiveFiles are the changed paths of those kinds.
	WorkflowFiles  []string `json:"workflow_files,omitempty"`
	SensitiveFiles []string `json:"sensitive_files,omitempty"`
}

// WorkflowApprovalDecision is one entry for the audit log.
type WorkflowApprovalDecision struct {
	Repo, Head, Author string
	Number             int
	RunIDs             []int64
	Outcome, Why       string
}

// WorkflowApprovalTrust is what the approval sweep takes from the hive's
// other policies.
type WorkflowApprovalTrust struct {
	// TrustedBots is auto_merge.trusted_bot_authors, lower-cased. It counts
	// only for a branch in the base repository.
	TrustedBots map[string]bool
	// SensitivePaths are the sensitive-path globs of one repository; nil
	// means the shipped defaults (sentinel.DefaultSensitivePaths).
	SensitivePaths func(repo string) []string
	// Audit records a decision; nil records nothing.
	Audit func(WorkflowApprovalDecision)
}

func (t WorkflowApprovalTrust) audit(d WorkflowApprovalDecision) {
	if t.Audit != nil {
		t.Audit(d)
	}
}

// workflowApprovalDiffOf sorts the changed files into the ask's facts. The
// sensitive ones are those the sentinel flags: a sensitive path under the
// repository's globs, or a change one of its other rules reports.
func workflowApprovalDiffOf(files []intent.ChangedFile, sensitivePaths []string) *WorkflowApprovalDiff {
	d := &WorkflowApprovalDiff{Total: len(files)}
	pr := sentinel.PR{}
	for _, f := range files {
		if len(d.Files) < workflowApprovalDiffShown {
			d.Files = append(d.Files, f.Filename)
		}
		for _, p := range []string{f.Filename, f.PreviousFilename} {
			if p != "" && intent.PathMatchesAny(p, WorkflowDefinitionPaths) && !slices.Contains(d.WorkflowFiles, p) {
				d.WorkflowFiles = append(d.WorkflowFiles, p)
			}
		}
		pr.Files = append(pr.Files, sentinel.File{Path: f.Filename, PreviousPath: f.PreviousFilename, Status: f.Status, Additions: f.Additions, Deletions: f.Deletions, Patch: f.Patch})
	}
	for _, finding := range sentinel.Evaluate(pr, sentinel.Config{SensitivePaths: sensitivePaths}) {
		for _, p := range finding.Paths {
			if !slices.Contains(d.SensitiveFiles, p) {
				d.SensitiveFiles = append(d.SensitiveFiles, p)
			}
		}
	}
	return d
}

// readWorkflowApprovalDiff returns what the head changes, read from GitHub
// once per head; nil when it could not be read, at most
// workflowApprovalDiffReads times.
func (c *Client) readWorkflowApprovalDiff(ctx context.Context, pr *PullRequest, key workflowApprovalKey, trust WorkflowApprovalTrust) *WorkflowApprovalDiff {
	attempt := c.workflowApprovals.get(key)
	if attempt.diff != nil || attempt.diffReads >= workflowApprovalDiffReads {
		return attempt.diff
	}
	return c.fetchWorkflowApprovalDiff(ctx, key, trust)
}

func (c *Client) fetchWorkflowApprovalDiff(ctx context.Context, key workflowApprovalKey, trust WorkflowApprovalTrust) *WorkflowApprovalDiff {
	owner, name, _ := strings.Cut(key.repo, "/")
	files, err := ListPRChangedFiles(WithRESTCaller(ctx, workflowApprovalRESTCaller), c.client, owner, name, &gh.PullRequest{Number: gh.Ptr(key.number)})
	if err != nil || len(files) == 0 || len(files) >= workflowApprovalDiffMost {
		c.logger.Warn("could not read the files of a pull request whose workflow runs are held", "repo", key.repo, "pr", key.number, "head", key.head, "error", err)
		c.workflowApprovals.noteDiff(key, nil)
		return nil
	}
	var globs []string
	if trust.SensitivePaths != nil {
		globs = trust.SensitivePaths(key.repo)
	}
	diff := workflowApprovalDiffOf(files, globs)
	c.workflowApprovals.noteDiff(key, diff)
	return diff
}

// workflowApprovalDiffBlocks says why the head's diff keeps the hive from
// allowing its runs, "" when nothing does. A head already found to be a
// person's is not read again; one that is about to run is always read afresh.
// retry is true when the files could not be read and a later pass may.
func (c *Client) workflowApprovalDiffBlocks(ctx context.Context, pr *PullRequest, key workflowApprovalKey, trust WorkflowApprovalTrust) (why string, retry bool) {
	attempt := c.workflowApprovals.get(key)
	diff := attempt.diff
	if diff == nil || len(diff.WorkflowFiles)+len(diff.SensitiveFiles) == 0 {
		if attempt.diffReads >= workflowApprovalDiffReads {
			return WorkflowApprovalWhyUnread, false
		}
		if diff = c.fetchWorkflowApprovalDiff(ctx, key, trust); diff == nil {
			if c.workflowApprovals.get(key).diffReads >= workflowApprovalDiffReads {
				return WorkflowApprovalWhyUnread, false
			}
			return "", true
		}
	}
	switch {
	case len(diff.WorkflowFiles) > 0:
		return WorkflowApprovalWhyWorkflowFiles, false
	case len(diff.SensitiveFiles) > 0:
		return WorkflowApprovalWhySensitive, false
	}
	return "", false
}

func (l *workflowApprovalLedger) get(key workflowApprovalKey) workflowApprovalAttempt {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.attempts[key]
}

// noteDiff keeps the head's diff; nil counts a failed read.
func (l *workflowApprovalLedger) noteDiff(key workflowApprovalKey, diff *WorkflowApprovalDiff) {
	l.mu.Lock()
	defer l.mu.Unlock()
	attempt, ok := l.attempts[key]
	if !ok {
		return
	}
	attempt.diff = diff
	if diff == nil {
		attempt.diffReads++
	} else {
		attempt.diffReads = 0
	}
	l.attempts[key] = attempt
}

func (l *workflowApprovalLedger) setWhy(key workflowApprovalKey, why string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	attempt := l.attempts[key]
	attempt.why = why
	l.attempts[key] = attempt
}

// noteAllowed records that a person let the head's runs start.
func (l *workflowApprovalLedger) noteAllowed(key workflowApprovalKey) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.attempts == nil {
		l.attempts = map[workflowApprovalKey]workflowApprovalAttempt{}
	}
	attempt := l.attempts[key]
	attempt.attempted, attempt.allowed, attempt.policyDenied, attempt.permissionDenied, attempt.why = true, true, false, false, ""
	l.attempts[key] = attempt
}

// HeldRunsAllowed reports that a person let this head's held runs start from
// the dashboard: until GitHub shows them running, nobody is asked again.
func (c *Client) HeldRunsAllowed(repo string, number int, head string) bool {
	return c != nil && c.workflowApprovals.get(c.workflowApprovalKey(repo, number, head)).allowed
}

// The refusals of AllowHeldWorkflowRuns.
var (
	// ErrHeldRunsHeadMoved: the pull request has another head than the one
	// the person was shown.
	ErrHeldRunsHeadMoved = errors.New("a new commit was pushed since this row was drawn; look at it before allowing CI")
	// ErrNoHeldRuns: GitHub holds no run on this head any more.
	ErrNoHeldRuns = errors.New("GitHub holds no CI run on this head any more")
	// ErrHeldRunsRefused: GitHub refused the hive's App.
	ErrHeldRunsRefused = errors.New("GitHub refused: the hive's App may not approve workflow runs here (Actions: write). Click Approve and run on the pull request")
)

// AllowHeldWorkflowRuns approves every workflow run GitHub holds on head, as
// a person decided on the dashboard. head is the commit that person was shown
// and is required: a head pushed since is refused.
func (c *Client) AllowHeldWorkflowRuns(ctx context.Context, repo string, number int, head string) ([]int64, error) {
	if c == nil || c.client == nil {
		return nil, errors.New("no GitHub client")
	}
	owner, name := c.splitRepo(repo)
	ctx = WithRESTCaller(ctx, workflowApprovalRESTCaller)
	pr, _, err := c.client.PullRequests.Get(ctx, owner, name, number)
	if err != nil {
		return nil, err
	}
	if pr.GetState() != "open" {
		return nil, ErrPullRequestClosed
	}
	if head = strings.TrimSpace(head); head == "" || !strings.EqualFold(pr.GetHead().GetSHA(), head) {
		return nil, ErrHeldRunsHeadMoved
	}
	list, _, err := c.client.Actions.ListRepositoryWorkflowRuns(ctx, owner, name, &gh.ListWorkflowRunsOptions{HeadSHA: head, ListOptions: gh.ListOptions{PerPage: 100}})
	if err != nil {
		return nil, err
	}
	var allowed []int64
	var refused error
	held := 0
	for _, run := range list.WorkflowRuns {
		if run.GetID() <= 0 || !strings.EqualFold(run.GetHeadSHA(), head) || (run.GetStatus() != WorkflowApprovalStatus && run.GetConclusion() != WorkflowApprovalStatus) {
			continue
		}
		held++
		if err := c.approveWorkflowRun(ctx, owner, name, run.GetID()); err != nil {
			refused = err
			continue
		}
		allowed = append(allowed, run.GetID())
	}
	if held == 0 {
		forgetWorkflowApproval(repo, head)
		return nil, ErrNoHeldRuns
	}
	if refused != nil {
		if workflowApprovalPermissionRefused(refused) {
			return allowed, ErrHeldRunsRefused
		}
		return allowed, refused
	}
	c.workflowApprovals.noteAllowed(c.workflowApprovalKey(repo, number, head))
	forgetWorkflowApproval(repo, head)
	return allowed, nil
}

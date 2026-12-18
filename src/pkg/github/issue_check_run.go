package github

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/gfi"
	"github.com/hivecommons/hive/pkg/writeback"
)

// IssueCheckRunRef is a GitHub Actions workflow run URL referenced in an issue
// body (for example "Last seen: https://github.com/o/r/actions/runs/123").
type IssueCheckRunRef struct {
	Owner string
	Repo  string
	RunID int64
	URL   string
}

// RepoFull returns "owner/repo" for the referenced run.
func (r IssueCheckRunRef) RepoFull() string {
	if r.Owner == "" || r.Repo == "" {
		return ""
	}
	return r.Owner + "/" + r.Repo
}

// IssueCheckRunState is the observed status of an issue's referenced check
// workflow after a fix merged or a verdict was recorded (hivecommons/hive#23245).
type IssueCheckRunState string

const (
	// IssueCheckRunNone: the issue body references no GitHub Actions run.
	IssueCheckRunNone IssueCheckRunState = ""
	// IssueCheckRunPending: a run is referenced, but no completed decisive run
	// after the cutoff has been observed yet.
	IssueCheckRunPending IssueCheckRunState = "pending"
	// IssueCheckRunGreen: the newest completed decisive run of the workflow
	// after the cutoff succeeded.
	IssueCheckRunGreen IssueCheckRunState = "green"
	// IssueCheckRunFailed: the newest completed decisive run of the workflow
	// after the cutoff failed, proving the issue's failure still reproduces.
	IssueCheckRunFailed IssueCheckRunState = "failed"
	// IssueCheckRunUnknown: the workflow run lookup failed.
	IssueCheckRunUnknown IssueCheckRunState = "unknown"
)

// IssueCheckRunOutcome is the result of checking the newest run of the
// workflow referenced by an issue body after a cutoff timestamp.
type IssueCheckRunOutcome struct {
	State          IssueCheckRunState
	Ref            IssueCheckRunRef
	LatestRunID    int64
	LatestURL      string
	WorkflowName   string
	Conclusion     string
	RunAt          time.Time
	BodySelfCloses bool
}

var (
	// issueActionsRunURLRe matches GitHub Actions workflow run URLs (with or
	// without a trailing /job/<id> or /attempts/<n> segment).
	issueActionsRunURLRe = regexp.MustCompile(`https?://[^/\s)"'` + "`" + `]+/([\w.-]+)/([\w.-]+)/actions/runs/(\d+)\b`)

	// awaitsNextGreenRunRe matches a verdict reason or issue body saying the
	// issue closes itself or awaits a future green/passing build or workflow
	// run (hivecommons/hive#23245). Such a claim must not become verified_done
	// until a later run of the check is actually observed green.
	awaitsNextGreenRunRe = regexp.MustCompile(`(?i)\b(?:` +
		`(?:will\s+)?(?:self[- ]?close[sd]?|close[sd]?\s+(?:itself|on\s+its\s+own|automatically)|auto[- ]?close[sd]?)|` +
		`(?:will\s+)?close[sd]?\s+(?:on|after|once|with|when)\b[^.\n]{0,60}\b(?:next|first|new|scheduled|green|passing)\s+(?:workflow\s+|package\s+|scheduled\s+|green\s+|passing\s+)?(?:run|build|publish|check)|` +
		`(?:pending|awaiting|awaits|waiting\s+(?:on|for)|until|after|once)\s+(?:the\s+|a\s+)?(?:next|first|new|upcoming|scheduled)\s+(?:green\s+|passing\s+|scheduled\s+|workflow\s+|package\s+)?(?:run|build|publish|check)` +
		`)\b`)
)

// AwaitsNextGreenRun reports whether text (a contributor's no_work_needed
// reason or an issue body) indicates the issue waits on a future green/passing
// workflow run or build to close itself (hivecommons/hive#23245).
func AwaitsNextGreenRun(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	return gfi.HasClosesOnNextRunMarker(text) || awaitsNextGreenRunRe.MatchString(text)
}

// ParseIssueCheckRunRef extracts the most relevant GitHub Actions workflow run
// reference from body. When multiple run URLs appear (for instance "First
// seen" followed by "Last seen"), it prefers the last URL belonging to
// defaultRepo, falling back to the last run URL overall.
func ParseIssueCheckRunRef(body, defaultRepo string) (IssueCheckRunRef, bool) {
	matches := issueActionsRunURLRe.FindAllStringSubmatch(body, -1)
	if len(matches) == 0 {
		return IssueCheckRunRef{}, false
	}
	defaultRepo = strings.Trim(strings.TrimSpace(defaultRepo), "/")
	var lastAny, lastSameRepo IssueCheckRunRef
	var hasAny, hasSameRepo bool
	for _, m := range matches {
		id, err := strconv.ParseInt(m[3], 10, 64)
		if err != nil || id <= 0 {
			continue
		}
		ref := IssueCheckRunRef{
			Owner: m[1],
			Repo:  m[2],
			RunID: id,
			URL:   m[0],
		}
		lastAny, hasAny = ref, true
		if defaultRepo != "" && strings.EqualFold(ref.RepoFull(), defaultRepo) {
			lastSameRepo, hasSameRepo = ref, true
		}
	}
	if hasSameRepo {
		return lastSameRepo, true
	}
	return lastAny, hasAny
}

func workflowRunTime(r *gh.WorkflowRun) time.Time {
	if r == nil {
		return time.Time{}
	}
	if t := r.GetRunStartedAt().Time; !t.IsZero() {
		return t
	}
	if t := r.GetCreatedAt().Time; !t.IsZero() {
		return t
	}
	return r.GetUpdatedAt().Time
}

func classifyCheckRunConclusion(conclusion string) (IssueCheckRunState, bool) {
	switch strings.ToLower(strings.TrimSpace(conclusion)) {
	case "success":
		return IssueCheckRunGreen, true
	case "failure", "timed_out", "startup_failure", "action_required":
		return IssueCheckRunFailed, true
	default:
		return "", false
	}
}

func workflowRunURL(owner, repo string, r *gh.WorkflowRun) string {
	if r != nil {
		if u := strings.TrimSpace(r.GetHTMLURL()); u != "" {
			return u
		}
		if id := r.GetID(); id > 0 && owner != "" && repo != "" {
			return fmt.Sprintf("https://github.com/%s/%s/actions/runs/%d", owner, repo, id)
		}
	}
	return ""
}

// CheckWorkflowRunSince inspects the GitHub Actions workflow of ref and
// returns the state of its newest completed decisive run started after since.
// When since is zero, runs strictly newer than ref itself are considered.
func (c *Client) CheckWorkflowRunSince(ctx context.Context, ref IssueCheckRunRef, since time.Time) (IssueCheckRunOutcome, error) {
	out := IssueCheckRunOutcome{State: IssueCheckRunUnknown, Ref: ref}
	if c == nil || c.client == nil {
		return out, ErrNoGitHubClient
	}
	if ref.Owner == "" || ref.Repo == "" || ref.RunID <= 0 {
		out.State = IssueCheckRunNone
		return out, nil
	}
	callCtx := WithRESTCaller(ctx, "hive:issue_check_run")
	run, _, err := c.client.Actions.GetWorkflowRunByID(callCtx, ref.Owner, ref.Repo, ref.RunID)
	if err != nil {
		return out, err
	}
	if run == nil {
		out.State = IssueCheckRunPending
		return out, nil
	}
	out.WorkflowName = strings.TrimSpace(run.GetName())
	cutoff := since
	if cutoff.IsZero() {
		cutoff = workflowRunTime(run)
	}
	workflowID := run.GetWorkflowID()
	if workflowID <= 0 {
		rt := workflowRunTime(run)
		if !since.IsZero() && rt.After(since) && (strings.EqualFold(run.GetStatus(), "completed") || run.GetConclusion() != "") {
			if st, decisive := classifyCheckRunConclusion(run.GetConclusion()); decisive {
				out.State = st
				out.LatestRunID = run.GetID()
				out.LatestURL = workflowRunURL(ref.Owner, ref.Repo, run)
				out.Conclusion = strings.ToLower(strings.TrimSpace(run.GetConclusion()))
				out.RunAt = rt
				return out, nil
			}
		}
		out.State = IssueCheckRunPending
		return out, nil
	}

	opts := &gh.ListWorkflowRunsOptions{
		Branch:      strings.TrimSpace(run.GetHeadBranch()),
		ListOptions: gh.ListOptions{PerPage: 10},
	}
	list, _, err := c.client.Actions.ListWorkflowRunsByID(callCtx, ref.Owner, ref.Repo, workflowID, opts)
	if err != nil {
		return out, err
	}
	var latest *gh.WorkflowRun
	var latestTime time.Time
	var latestState IssueCheckRunState
	if list != nil {
		for _, r := range list.WorkflowRuns {
			if r == nil {
				continue
			}
			if !strings.EqualFold(r.GetStatus(), "completed") && strings.TrimSpace(r.GetConclusion()) == "" {
				continue
			}
			st, decisive := classifyCheckRunConclusion(r.GetConclusion())
			if !decisive {
				continue
			}
			rt := workflowRunTime(r)
			if since.IsZero() && r.GetID() == ref.RunID {
				continue
			}
			if !cutoff.IsZero() && !rt.After(cutoff) {
				continue
			}
			if latest == nil || rt.After(latestTime) || (rt.Equal(latestTime) && r.GetID() > latest.GetID()) {
				latest = r
				latestTime = rt
				latestState = st
			}
		}
	}
	if latest == nil {
		out.State = IssueCheckRunPending
		return out, nil
	}
	out.State = latestState
	out.LatestRunID = latest.GetID()
	out.LatestURL = workflowRunURL(ref.Owner, ref.Repo, latest)
	if name := strings.TrimSpace(latest.GetName()); name != "" {
		out.WorkflowName = name
	}
	out.Conclusion = strings.ToLower(strings.TrimSpace(latest.GetConclusion()))
	out.RunAt = latestTime
	return out, nil
}

// VerifyIssueCheckRun reads repo#number's body and, when it references a
// GitHub Actions run, checks whether a later run of that workflow after since
// passed or still failed (hivecommons/hive#23245). Issues whose body links no
// Actions run return IssueCheckRunNone without making any Actions API call.
func (c *Client) VerifyIssueCheckRun(ctx context.Context, repo string, number int, since time.Time) (IssueCheckRunOutcome, error) {
	if c == nil || c.client == nil {
		return IssueCheckRunOutcome{State: IssueCheckRunUnknown}, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	if owner == "" || name == "" || number <= 0 {
		return IssueCheckRunOutcome{State: IssueCheckRunNone}, nil
	}
	issue, _, err := c.client.Issues.Get(WithRESTCaller(ctx, "hive:issue_check_run"), owner, name, number)
	if err != nil {
		return IssueCheckRunOutcome{State: IssueCheckRunUnknown}, err
	}
	body := issue.GetBody()
	bodySelfCloses := AwaitsNextGreenRun(body)
	ref, ok := ParseIssueCheckRunRef(body, owner+"/"+name)
	if !ok {
		return IssueCheckRunOutcome{State: IssueCheckRunNone, BodySelfCloses: bodySelfCloses}, nil
	}
	out, err := c.CheckWorkflowRunSince(ctx, ref, since)
	out.BodySelfCloses = bodySelfCloses
	return out, err
}

// AlreadyDoneCheckFailedMarker tags the comment Hive posts when it drops or
// refuses the already-done label because a later run of the issue's check
// still failed.
func AlreadyDoneCheckFailedMarker(runID int64) string {
	return fmt.Sprintf("<!-- hive:already-done-check-failed run=%d -->", runID)
}

// DropAlreadyDoneForFailingCheck removes the already-done label (and
// hive/likely-done if present) from repo#number and posts an explanatory note
// citing the failing later run. It consults the write-back gate before writing
// and deduplicates its comment by the failing run ID. Returns whether the
// already-done label was removed.
func (c *Client) DropAlreadyDoneForFailingCheck(ctx context.Context, repo string, number int, label string, outcome IssueCheckRunOutcome) (bool, error) {
	if c == nil || c.client == nil {
		return false, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	if owner == "" || name == "" || number <= 0 {
		return false, nil
	}
	if strings.TrimSpace(label) == "" {
		label = c.configuredAlreadyDoneLabel()
	}
	issue, _, err := c.client.Issues.Get(WithRESTCaller(ctx, "hive:issue_check_run"), owner, name, number)
	if err != nil {
		return false, err
	}
	labels := issueLabelNames(issue.Labels)
	item := writeback.Item{
		Number:       number,
		Author:       safeGetLogin(issue.GetUser()),
		Labels:       labels,
		CreatedAt:    issue.GetCreatedAt().Time,
		HiveAuthored: c.IsHiveAuthorLogin(safeGetLogin(issue.GetUser())),
	}
	if d := c.WritebackAllowed(owner+"/"+name, item, writeback.KindStageLabel, label); !d.Allowed {
		return false, nil
	}
	var toRemove []string
	droppedAlreadyDone := false
	if issueHasLabel(labels, label) {
		toRemove = append(toRemove, label)
		droppedAlreadyDone = true
	} else if !strings.EqualFold(label, AlreadyDoneLabel) && issueHasLabel(labels, AlreadyDoneLabel) {
		label = AlreadyDoneLabel
		toRemove = append(toRemove, AlreadyDoneLabel)
		droppedAlreadyDone = true
	}
	if issueHasLabel(labels, LikelyDoneLabel) {
		toRemove = append(toRemove, LikelyDoneLabel)
	}
	if len(toRemove) > 0 {
		if err := c.RemoveLabelsFresh(ctx, owner+"/"+name, number, toRemove...); err != nil { // writeback:gated
			return false, err
		}
	}
	marker := AlreadyDoneCheckFailedMarker(outcome.LatestRunID)
	posted, err := c.IssueCommentsContain(ctx, owner+"/"+name, number, marker)
	if err != nil {
		return droppedAlreadyDone, err
	}
	if !posted {
		runRef := strings.TrimSpace(outcome.LatestURL)
		if runRef == "" && outcome.LatestRunID > 0 {
			runRef = fmt.Sprintf("run %d", outcome.LatestRunID)
		}
		if runRef == "" {
			runRef = "a later run"
		}
		conclusion := strings.TrimSpace(outcome.Conclusion)
		if conclusion == "" {
			conclusion = "failure"
		}
		var body string
		if droppedAlreadyDone {
			body = fmt.Sprintf("%s\nHive: dropped `%s` because a later run of this issue's check (%s) still failed (`%s`).",
				marker, label, runRef, conclusion)
		} else {
			body = fmt.Sprintf("%s\nHive: not marking this issue `%s` because a later run of this issue's check (%s) still failed (`%s`).",
				marker, label, runRef, conclusion)
		}
		if err := c.CreateIssueCommentBudgeted(ctx, owner+"/"+name, number, body); err != nil {
			return droppedAlreadyDone, err
		}
	}
	return droppedAlreadyDone, nil
}

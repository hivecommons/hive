package forge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The GitLab half of ReadAPI (hivecommons/hive#22107, #22110): the merge
// request, issue, pipeline status, review, comment and job log reads that
// work discovery and the forge read relay take from a GitLab project.
//
// GitLab differs from Forgejo in ways the mapping below hides:
//   - Merge requests and issues are numbered apart (!7 and #7 are different
//     objects), so PullView, PullReviews and PullComments read the merge
//     request and IssueView and IssueComments the issue.
//   - States are "opened", "closed", "merged" and "locked"; they are
//     reported as Forgejo's "open" and "closed", with Merged set on a merged
//     merge request.
//   - There are no review objects: an approval is an APPROVED review and an
//     inline (diff) note a COMMENT review with that one comment.
//   - CI is the commit statuses of a sha: one per pipeline job (plus any
//     external status), mapped onto the Forgejo states the callers know.
//   - A "run" is a pipeline and its jobs are the pipeline's jobs.

var _ ReadAPI = (*gitLabForge)(nil)
var _ PullCommentsReader = (*gitLabForge)(nil)

// PullCommentsReader is implemented by an adapter whose pull requests and
// issues are numbered apart (GitLab), so IssueComments cannot serve a pull
// request's comments. A caller holding a ReadAPI that also implements it
// reads a pull request's conversation through PullComments.
type PullCommentsReader interface {
	// PullComments lists the general (not inline) comments of a pull
	// request.
	PullComments(ctx context.Context, repo string, number int) ([]IssueComment, error)
}

// glMergeRequestView is a merge request with the fields PullView needs on
// top of what the listing reads.
type glMergeRequestView struct {
	glMergeRequest
	Description  string    `json:"description"`
	UpdatedAt    time.Time `json:"updated_at"`
	HasConflicts bool      `json:"has_conflicts"`
	MergeStatus  string    `json:"merge_status"`
}

// glNote is one note (comment) on an issue or merge request.
type glNote struct {
	ID        int64     `json:"id"`
	Body      string    `json:"body"`
	Author    glUser    `json:"author"`
	System    bool      `json:"system"`
	Type      string    `json:"type"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Position  *struct {
		HeadSHA string `json:"head_sha"`
		NewPath string `json:"new_path"`
		OldPath string `json:"old_path"`
		NewLine int    `json:"new_line"`
		OldLine int    `json:"old_line"`
	} `json:"position"`
}

// gitLabState maps a GitLab issue or merge request state onto the Forgejo
// states ReadAPI callers compare against ("open", "closed"), and reports
// whether it was merged. A locked object is still open; only its discussion
// is locked.
func gitLabState(state string) (string, bool) {
	switch strings.ToLower(state) {
	case "opened", "locked":
		return "open", false
	case "merged":
		return "closed", true
	}
	return strings.ToLower(state), false
}

// gitLabCheckState maps a GitLab job or commit status onto a Forgejo commit
// status state (success, failure, error, warning, pending), the vocabulary
// fillForgePRState and the read relay's check buckets read.
//
// A failure GitLab is told to allow (allow_failure) does not fail the
// pipeline, so it is a warning, as is a skipped job: neither blocks a
// merge on GitLab. A manual job that may fail is optional and a warning; one
// that may not blocks the pipeline until someone runs it, so it is pending.
// A canceled job is an error. Every other status (created, pending,
// running, scheduled, preparing, waiting_for_resource, ...) is pending.
func gitLabCheckState(status string, allowFailure bool) string {
	switch strings.ToLower(status) {
	case "success":
		return "success"
	case "failed":
		if allowFailure {
			return "warning"
		}
		return "failure"
	case "canceled", "cancelled":
		if allowFailure {
			return "warning"
		}
		return "error"
	case "skipped":
		return "warning"
	case "manual":
		if allowFailure {
			return "warning"
		}
	}
	return "pending"
}

// gitLabCombinedState combines per-check states the way the callers read a
// Forgejo combined state: failure if any check failed or errored, else
// pending if any is still pending (or there is none), else success.
func gitLabCombinedState(statuses []CommitStatus) string {
	if len(statuses) == 0 {
		return "pending"
	}
	pending := false
	for _, s := range statuses {
		switch s.State {
		case "failure", "error":
			return "failure"
		case "pending":
			pending = true
		}
	}
	if pending {
		return "pending"
	}
	return "success"
}

// gitLabJobStatus maps a GitLab job status onto the Forgejo Actions job
// status and conclusion RunJobs reports: a finished job is "completed" with
// a conclusion, a running one "in_progress", a manual one "waiting" and the
// rest "queued", all without a conclusion.
func gitLabJobStatus(status string, allowFailure bool) (string, string) {
	switch strings.ToLower(status) {
	case "success", "failed", "canceled", "cancelled", "skipped":
		return "completed", gitLabCheckState(status, allowFailure)
	case "running":
		return "in_progress", ""
	case "manual":
		return "waiting", ""
	}
	return "queued", ""
}

// noteURL is the web URL of a note on an issue or merge request; GitLab's
// notes API does not return one.
func (f *gitLabForge) noteURL(slug, tree string, number int, noteID int64) string {
	return fmt.Sprintf("%s/%s/-/%s/%d#note_%d", f.baseURL, slug, tree, number, noteID)
}

func (f *gitLabForge) PullView(ctx context.Context, repo string, number int) (PullView, error) {
	slug := f.projectSlug(repo)
	var mr glMergeRequestView
	if err := f.getJSON(ctx, fmt.Sprintf("/projects/%s/merge_requests/%d", url.PathEscape(slug), number), nil, &mr); err != nil {
		return PullView{}, fmt.Errorf("gitlab: read merge request %s!%d: %w", slug, number, err)
	}
	state, merged := gitLabState(mr.State)
	return PullView{
		Number: mr.IID,
		Title:  mr.Title,
		Body:   mr.Description,
		State:  state,
		Draft:  mr.Draft || mr.WorkInProg,
		Merged: merged,
		// Like Forgejo's mergeable, this says only whether the branch
		// merges without conflicts; CI is read from CommitStatuses.
		Mergeable: !mr.HasConflicts && !strings.EqualFold(mr.MergeStatus, "cannot_be_merged"),
		Author:    mr.Author.Username,
		Labels:    normalizeLabels(mr.Labels),
		HeadRef:   mr.SourceBranch,
		HeadSHA:   mr.SHA,
		Base:      mr.TargetBranch,
		URL:       mr.WebURL,
		UpdatedAt: mr.UpdatedAt,
	}, nil
}

func (f *gitLabForge) IssueView(ctx context.Context, repo string, number int) (IssueView, error) {
	slug := f.projectSlug(repo)
	var is glIssue
	if err := f.getJSON(ctx, fmt.Sprintf("/projects/%s/issues/%d", url.PathEscape(slug), number), nil, &is); err != nil {
		return IssueView{}, fmt.Errorf("gitlab: read issue %s#%d: %w", slug, number, err)
	}
	state, _ := gitLabState(is.State)
	return IssueView{
		Number:    is.IID,
		Title:     is.Title,
		Body:      is.Description,
		State:     state,
		Author:    is.Author.Username,
		Labels:    normalizeLabels(is.Labels),
		Assignees: usernames(is.Assignees),
		URL:       is.WebURL,
		// A GitLab issue is never a merge request: they are numbered apart.
		IsPull:    false,
		CreatedAt: is.CreatedAt,
		UpdatedAt: is.UpdatedAt,
	}, nil
}

func (f *gitLabForge) CommitStatuses(ctx context.Context, repo, sha string) (string, []CommitStatus, error) {
	if strings.TrimSpace(sha) == "" {
		return "", nil, fmt.Errorf("gitlab: commit statuses: sha is required")
	}
	slug := f.projectSlug(repo)
	endpoint := fmt.Sprintf("/projects/%s/repository/commits/%s/statuses", url.PathEscape(slug), url.PathEscape(sha))
	// Without all=true GitLab returns only the latest status of each name,
	// so a retried job is reported by its last run.
	statuses := []CommitStatus{}
	err := f.paginate(ctx, endpoint, nil, func(body []byte) error {
		var page []struct {
			Name         string `json:"name"`
			Status       string `json:"status"`
			Description  string `json:"description"`
			TargetURL    string `json:"target_url"`
			AllowFailure bool   `json:"allow_failure"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("decoding commit statuses: %w", err)
		}
		for _, s := range page {
			statuses = append(statuses, CommitStatus{
				Context: s.Name, State: gitLabCheckState(s.Status, s.AllowFailure),
				Description: s.Description, TargetURL: s.TargetURL,
			})
		}
		return nil
	})
	if err != nil {
		return "", nil, fmt.Errorf("gitlab: commit statuses %s@%s: %w", slug, sha, err)
	}
	return gitLabCombinedState(statuses), statuses, nil
}

// PullReviews reports each approval of a merge request as an APPROVED
// review and each inline (diff) note as a COMMENT review holding that one
// comment. GitLab returns every note in one listing, so every review's
// comments are read whatever maxCommentReads is.
func (f *gitLabForge) PullReviews(ctx context.Context, repo string, number, _ int) ([]Review, error) {
	slug := f.projectSlug(repo)
	mrPath := fmt.Sprintf("/projects/%s/merge_requests/%d", url.PathEscape(slug), number)
	var approvals struct {
		ApprovedBy []struct {
			User struct {
				ID       int64  `json:"id"`
				Username string `json:"username"`
			} `json:"user"`
		} `json:"approved_by"`
	}
	if err := f.getJSON(ctx, mrPath+"/approvals", nil, &approvals); err != nil {
		return nil, fmt.Errorf("gitlab: approvals %s!%d: %w", slug, number, err)
	}
	reviews := []Review{}
	for _, a := range approvals.ApprovedBy {
		reviews = append(reviews, Review{ID: a.User.ID, Author: a.User.Username, State: "APPROVED", Official: true, CommentsRead: true})
	}
	notes, err := f.notes(ctx, mrPath+"/notes")
	if err != nil {
		return nil, fmt.Errorf("gitlab: notes %s!%d: %w", slug, number, err)
	}
	for _, n := range notes {
		if n.Position == nil || !strings.EqualFold(n.Type, "DiffNote") {
			continue
		}
		path, line := n.Position.NewPath, n.Position.NewLine
		if path == "" {
			path = n.Position.OldPath
		}
		if line == 0 {
			line = n.Position.OldLine
		}
		u := f.noteURL(slug, "merge_requests", number, n.ID)
		reviews = append(reviews, Review{
			ID: n.ID, Author: n.Author.Username, State: "COMMENT", CommitID: n.Position.HeadSHA,
			SubmittedAt: n.CreatedAt, URL: u, CommentCount: 1, CommentsRead: true,
			Comments: []ReviewComment{{
				ID: n.ID, Author: n.Author.Username, Path: path, Line: line, Body: n.Body,
				CommitID: n.Position.HeadSHA, URL: u, CreatedAt: n.CreatedAt,
			}},
		})
	}
	return reviews, nil
}

// IssueComments lists the comments of a GitLab issue. A merge request's
// comments are read with PullComments: the two are numbered apart.
func (f *gitLabForge) IssueComments(ctx context.Context, repo string, number int) ([]IssueComment, error) {
	slug := f.projectSlug(repo)
	notes, err := f.notes(ctx, fmt.Sprintf("/projects/%s/issues/%d/notes", url.PathEscape(slug), number))
	if err != nil {
		return nil, fmt.Errorf("gitlab: comments %s#%d: %w", slug, number, err)
	}
	return f.generalComments(notes, slug, "issues", number), nil
}

// PullComments lists the general comments of a merge request; its inline
// notes are reviews (PullReviews).
func (f *gitLabForge) PullComments(ctx context.Context, repo string, number int) ([]IssueComment, error) {
	slug := f.projectSlug(repo)
	notes, err := f.notes(ctx, fmt.Sprintf("/projects/%s/merge_requests/%d/notes", url.PathEscape(slug), number))
	if err != nil {
		return nil, fmt.Errorf("gitlab: comments %s!%d: %w", slug, number, err)
	}
	return f.generalComments(notes, slug, "merge_requests", number), nil
}

// notes lists every note at endpoint, oldest first.
func (f *gitLabForge) notes(ctx context.Context, endpoint string) ([]glNote, error) {
	var notes []glNote
	q := url.Values{"sort": {"asc"}, "order_by": {"created_at"}}
	err := f.paginate(ctx, endpoint, q, func(body []byte) error {
		var page []glNote
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("decoding notes: %w", err)
		}
		notes = append(notes, page...)
		return nil
	})
	return notes, err
}

// generalComments keeps the notes people wrote outside the diff: GitLab's
// system notes (label, assignee and push events) and inline notes are left
// out.
func (f *gitLabForge) generalComments(notes []glNote, slug, tree string, number int) []IssueComment {
	comments := []IssueComment{}
	for _, n := range notes {
		if n.System || strings.EqualFold(n.Type, "DiffNote") {
			continue
		}
		comments = append(comments, IssueComment{
			ID: n.ID, Author: n.Author.Username, Body: n.Body, URL: f.noteURL(slug, tree, number, n.ID),
			CreatedAt: n.CreatedAt, UpdatedAt: n.UpdatedAt,
		})
	}
	return comments
}

// RunJobs lists the jobs of a GitLab pipeline; runID is the pipeline ID.
func (f *gitLabForge) RunJobs(ctx context.Context, repo string, runID int64) ([]ActionJob, error) {
	slug := f.projectSlug(repo)
	jobs := []ActionJob{}
	err := f.paginate(ctx, fmt.Sprintf("/projects/%s/pipelines/%d/jobs", url.PathEscape(slug), runID), nil, func(body []byte) error {
		var page []struct {
			ID           int64  `json:"id"`
			Name         string `json:"name"`
			Status       string `json:"status"`
			AllowFailure bool   `json:"allow_failure"`
			WebURL       string `json:"web_url"`
			Commit       struct {
				ID string `json:"id"`
			} `json:"commit"`
			Pipeline struct {
				ID  int64  `json:"id"`
				SHA string `json:"sha"`
			} `json:"pipeline"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("decoding jobs: %w", err)
		}
		for _, j := range page {
			status, conclusion := gitLabJobStatus(j.Status, j.AllowFailure)
			sha := j.Pipeline.SHA
			if sha == "" {
				sha = j.Commit.ID
			}
			run := j.Pipeline.ID
			if run == 0 {
				run = runID
			}
			jobs = append(jobs, ActionJob{ID: j.ID, RunID: run, Name: j.Name, Status: status, Conclusion: conclusion, HeadSHA: sha, URL: j.WebURL})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("gitlab: jobs of pipeline %d on %s: %w", runID, slug, err)
	}
	return jobs, nil
}

// JobLog returns the last limit bytes of a job's trace, starting on a whole
// line, and whether the trace was longer.
func (f *gitLabForge) JobLog(ctx context.Context, repo string, jobID int64, limit int) (string, bool, error) {
	if limit <= 0 {
		return "", false, fmt.Errorf("gitlab: job log: limit must be > 0")
	}
	slug := f.projectSlug(repo)
	endpoint := fmt.Sprintf("/projects/%s/jobs/%d/trace", url.PathEscape(slug), jobID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.baseURL+gitLabAPIPath+endpoint, nil)
	if err != nil {
		return "", false, fmt.Errorf("gitlab: log of job %d on %s: building request: %w", jobID, slug, err)
	}
	if f.token != "" {
		req.Header.Set(gitLabTokenHeader, f.token)
	}
	req.Header.Set("Accept", "text/plain, */*")
	resp, err := f.http.Do(req)
	if err != nil {
		return "", false, fmt.Errorf("gitlab: log of job %d on %s: request to %s: %w", jobID, slug, endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", false, fmt.Errorf("gitlab: log of job %d on %s: gitlab API %s returned status %d: %s", jobID, slug, endpoint, resp.StatusCode, truncate(string(data), 200))
	}
	log, truncated, err := readTail(resp.Body, limit)
	if err != nil {
		return "", false, fmt.Errorf("gitlab: log of job %d on %s: reading body from %s: %w", jobID, slug, endpoint, err)
	}
	return log, truncated, nil
}

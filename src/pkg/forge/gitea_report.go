package forge

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// The advisory report seam for the Gitea family (Gitea and Forgejo),
// hivecommons/hive#22122: upsert one marked comment on the report issue and
// tell whether a person closed that issue.

// markedCommentScanMaxPages bounds the comment scan of UpsertMarkedComment to
// the first markedCommentScanMaxPages x giteaPerPage comments, matching the
// 1,000-comment cap of the GitHub digest path. When the cap is hit the scan
// reports "not found" and a fresh comment is created, which every later
// upsert then finds and edits.
const markedCommentScanMaxPages = 20

// giteaStateClosed is the state a closed issue reports.
const giteaStateClosed = "closed"

// gtIssueState is the subset of an issue the state read decodes.
type gtIssueState struct {
	State string `json:"state"`
}

// gtComment is the subset of an issue comment the marker scan reads.
type gtComment struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
}

// gtRepoUnits is the subset of a repo the issues-disabled probe reads.
type gtRepoUnits struct {
	HasIssues *bool `json:"has_issues"`
}

// IssueOpen reads GET /repos/{owner}/{repo}/issues/{index}. A closed issue
// is false; a 404 is false too unless the repo has issues turned off, which
// is ErrIssuesDisabled.
func (f *giteaForge) IssueOpen(ctx context.Context, repo string, number int) (bool, error) {
	owner, name := f.ownerRepo(repo)
	endpoint := fmt.Sprintf("/repos/%s/%s/issues/%d", url.PathEscape(owner), url.PathEscape(name), number)
	var is gtIssueState
	if err := f.getJSON(ctx, endpoint, nil, &is); err != nil {
		if isGiteaStatus(err, http.StatusNotFound) {
			if f.issuesDisabled(ctx, owner, name) {
				return false, fmt.Errorf("%s: read issue %s/%s#%d: %w", f.label, owner, name, number, ErrIssuesDisabled)
			}
			return false, nil
		}
		return false, fmt.Errorf("%s: read issue %s/%s#%d: %w", f.label, owner, name, number, err)
	}
	return is.State != giteaStateClosed, nil
}

// UpsertMarkedComment edits the first comment on the issue carrying marker
// via PATCH /repos/{owner}/{repo}/issues/comments/{id}, or posts a new one
// when the bounded scan finds none. A closed issue is refused with
// ErrReportClosed before anything is written.
func (f *giteaForge) UpsertMarkedComment(ctx context.Context, repo string, number int, marker, body string) error {
	owner, name := f.ownerRepo(repo)
	slug := fmt.Sprintf("%s/%s#%d", owner, name, number)
	if marker == "" {
		return fmt.Errorf("%s: upsert comment on %s: a marker is required", f.label, slug)
	}
	if !strings.Contains(body, marker) {
		return fmt.Errorf("%s: upsert comment on %s: the body must carry the marker so the next upsert finds it", f.label, slug)
	}
	open, err := f.IssueOpen(ctx, repo, number)
	if err != nil {
		return err
	}
	if !open {
		return fmt.Errorf("%s: upsert comment on %s: %w", f.label, slug, ErrReportClosed)
	}
	id, found, err := f.findMarkedComment(ctx, owner, name, number, marker)
	if err != nil {
		return fmt.Errorf("%s: upsert comment on %s: %w", f.label, slug, err)
	}
	payload := map[string]string{"body": body}
	if found {
		endpoint := fmt.Sprintf("/repos/%s/%s/issues/comments/%d", url.PathEscape(owner), url.PathEscape(name), id)
		if err := f.doWrite(ctx, http.MethodPatch, endpoint, payload, nil); err != nil {
			return fmt.Errorf("%s: edit comment %d on %s: %w", f.label, id, slug, err)
		}
		return nil
	}
	return f.CreateIssueComment(ctx, repo, number, body) // writeback:solicited the caller's own report comment
}

// findMarkedComment pages the issue's comments, oldest first, for the first
// one whose body contains marker. The scan stops at a short page, at a page
// with no unseen comment (a server that ignores paging returns everything on
// every page), or at markedCommentScanMaxPages.
func (f *giteaForge) findMarkedComment(ctx context.Context, owner, name string, number int, marker string) (int64, bool, error) {
	endpoint := fmt.Sprintf("/repos/%s/%s/issues/%d/comments", url.PathEscape(owner), url.PathEscape(name), number)
	q := url.Values{}
	q.Set("limit", strconv.Itoa(giteaPerPage))
	seen := map[int64]bool{}
	for page := 1; page <= markedCommentScanMaxPages; page++ {
		q.Set("page", strconv.Itoa(page))
		var comments []gtComment
		if err := f.getJSON(ctx, endpoint, q, &comments); err != nil {
			if isGiteaStatus(err, http.StatusNotFound) && f.issuesDisabled(ctx, owner, name) {
				return 0, false, ErrIssuesDisabled
			}
			return 0, false, fmt.Errorf("list comments: %w", err)
		}
		fresh := 0
		for _, c := range comments {
			if seen[c.ID] {
				continue
			}
			seen[c.ID] = true
			fresh++
			if strings.Contains(c.Body, marker) {
				return c.ID, true, nil
			}
		}
		if fresh == 0 || len(comments) < giteaPerPage {
			break
		}
	}
	return 0, false, nil
}

// issuesDisabled reports whether the repo says its issue tracker is off. It
// fails open: a probe error or a missing field is "not disabled", so the
// caller keeps its original answer.
func (f *giteaForge) issuesDisabled(ctx context.Context, owner, name string) bool {
	endpoint := fmt.Sprintf("/repos/%s/%s", url.PathEscape(owner), url.PathEscape(name))
	var r gtRepoUnits
	if err := f.getJSON(ctx, endpoint, nil, &r); err != nil {
		return false
	}
	return r.HasIssues != nil && !*r.HasIssues
}

var (
	_ CommentUpserter  = (*giteaForge)(nil)
	_ IssueStateReader = (*giteaForge)(nil)
	_ CommentUpserter  = (*forgejoForge)(nil)
	_ IssueStateReader = (*forgejoForge)(nil)
)

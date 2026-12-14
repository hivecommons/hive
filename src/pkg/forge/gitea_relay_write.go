package forge

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// The write seams the forge request relay's remaining request kinds need
// (hivecommons/hive#22074): closing an issue, editing a change request the
// relay itself opened, and posting a review. Like IssueCreator and
// ChangeRequestCreator they are OPTIONAL interfaces, kept off the core Forge
// so a caller depends on them only when it serves the matching request kind;
// the Gitea family (Gitea and Forgejo) implements all of them, and a caller
// that gets an adapter without the capability refuses the request with a
// reason instead of waiting on it.

// IssueCloser is the optional seam for closing an issue (or the issue side of
// a change request) through the relay's `close` request.
type IssueCloser interface {
	// CloseIssue closes the item numbered number in repo. Closing an already
	// closed item is a no-op that reaches the same end state.
	CloseIssue(ctx context.Context, repo string, number int) error
}

// ChangeRequestEditor is the optional seam for replacing the title and/or
// body of a change request through the relay's `edit_pr` request. A nil field
// is left as it is; at least one must be set.
type ChangeRequestEditor interface {
	EditChangeRequest(ctx context.Context, repo string, number int, title, body *string) error
}

// ReviewEvent is the forge-neutral verdict of a posted review.
type ReviewEvent string

const (
	// ReviewEventApprove approves the change request.
	ReviewEventApprove ReviewEvent = "approve"
	// ReviewEventRequestChanges asks the author for changes.
	ReviewEventRequestChanges ReviewEvent = "request_changes"
	// ReviewEventComment posts a review comment without a verdict.
	ReviewEventComment ReviewEvent = "comment"
)

// ReviewPoster is the optional seam for the review requests that post to the
// forge: a PR-level review (approve, request changes, comment) and a reply in
// one of the change request's review threads.
type ReviewPoster interface {
	// PostChangeRequestReview submits a review with event and body on the
	// change request numbered number in repo. A body is required for
	// ReviewEventRequestChanges and ReviewEventComment.
	PostChangeRequestReview(ctx context.Context, repo string, number int, event ReviewEvent, body string) error
	// ReplyToChangeRequestReviewComment posts body as a reply in the review
	// thread of the comment numbered commentID on the change request numbered
	// number in repo. The comment must be a review comment of that change
	// request.
	ReplyToChangeRequestReviewComment(ctx context.Context, repo string, number int, commentID int64, body string) error
}

// giteaReviewEvent maps the forge-neutral review event onto Gitea's review
// state values, or "" when the event is not one of the three posting verbs.
func giteaReviewEvent(event ReviewEvent) string {
	switch ReviewEvent(strings.ToLower(strings.TrimSpace(string(event)))) {
	case ReviewEventApprove:
		return "APPROVED"
	case ReviewEventRequestChanges:
		return "REQUEST_CHANGES"
	case ReviewEventComment:
		return "COMMENT"
	}
	return ""
}

// CloseIssue closes an issue via PATCH /repos/{owner}/{repo}/issues/{index}
// with state=closed. The issues endpoint also covers the issue side of a pull
// request, so a `close` request on a change request number works the same way.
func (f *giteaForge) CloseIssue(ctx context.Context, repo string, number int) error {
	owner, name := f.ownerRepo(repo)
	if number <= 0 {
		return fmt.Errorf("%s: close issue in %s/%s: a number is required", f.label, owner, name)
	}
	endpoint := fmt.Sprintf("/repos/%s/%s/issues/%d", url.PathEscape(owner), url.PathEscape(name), number)
	payload := map[string]string{"state": "closed"}
	var out gtIssue
	if err := f.doWriteJSON(ctx, http.MethodPatch, endpoint, payload, &out); err != nil {
		return fmt.Errorf("%s: close issue %s/%s#%d: %w", f.label, owner, name, number, err)
	}
	return nil
}

// EditChangeRequest replaces the title and/or body of a pull request via
// PATCH /repos/{owner}/{repo}/pulls/{index}. A nil field is left as it is.
func (f *giteaForge) EditChangeRequest(ctx context.Context, repo string, number int, title, body *string) error {
	owner, name := f.ownerRepo(repo)
	slug := owner + "/" + name
	if number <= 0 {
		return fmt.Errorf("%s: edit pull request in %s: a number is required", f.label, slug)
	}
	if title == nil && body == nil {
		return nil
	}
	payload := map[string]string{}
	if title != nil {
		payload["title"] = *title
	}
	if body != nil {
		payload["body"] = *body
	}
	endpoint := fmt.Sprintf("/repos/%s/%s/pulls/%d", url.PathEscape(owner), url.PathEscape(name), number)
	var out gtPull
	if err := f.doWriteJSON(ctx, http.MethodPatch, endpoint, payload, &out); err != nil {
		return fmt.Errorf("%s: edit pull request %s#%d: %w", f.label, slug, number, err)
	}
	return nil
}

// PostChangeRequestReview submits a review via POST
// /repos/{owner}/{repo}/pulls/{index}/reviews. Gitea submits the review in
// the same call when the event is one of the three verbs; an empty event
// would create a pending review, which the relay never wants, so it is
// refused here rather than sent.
func (f *giteaForge) PostChangeRequestReview(ctx context.Context, repo string, number int, event ReviewEvent, body string) error {
	owner, name := f.ownerRepo(repo)
	slug := owner + "/" + name
	apiEvent := giteaReviewEvent(event)
	if number <= 0 || apiEvent == "" {
		return fmt.Errorf("%s: review %s#%d: a number and one of the events approve, request_changes, comment are required", f.label, slug, number)
	}
	if apiEvent != "APPROVED" && strings.TrimSpace(body) == "" {
		return fmt.Errorf("%s: review %s#%d: a body is required for request_changes and comment", f.label, slug, number)
	}
	endpoint := fmt.Sprintf("/repos/%s/%s/pulls/%d/reviews", url.PathEscape(owner), url.PathEscape(name), number)
	payload := map[string]string{"event": apiEvent, "body": body}
	var out struct {
		ID int64 `json:"id"`
	}
	if err := f.doWriteJSON(ctx, http.MethodPost, endpoint, payload, &out); err != nil {
		return fmt.Errorf("%s: review %s#%d: %w", f.label, slug, number, err)
	}
	return nil
}

// ReplyToChangeRequestReviewComment posts a reply in a review thread via
// POST /repos/{owner}/{repo}/pulls/{index}/comments/{id}/replies. Gitea
// refuses the call when the comment is not a review comment of that change
// request, which is the binding the relay wants.
func (f *giteaForge) ReplyToChangeRequestReviewComment(ctx context.Context, repo string, number int, commentID int64, body string) error {
	owner, name := f.ownerRepo(repo)
	slug := owner + "/" + name
	if number <= 0 || commentID <= 0 {
		return fmt.Errorf("%s: reply in a review thread on %s: a pull request number and a comment id are required", f.label, slug)
	}
	if strings.TrimSpace(body) == "" {
		return fmt.Errorf("%s: reply in a review thread on %s#%d: a body is required", f.label, slug, number)
	}
	endpoint := fmt.Sprintf("/repos/%s/%s/pulls/%d/comments/%s/replies", url.PathEscape(owner), url.PathEscape(name), number, strconv.FormatInt(commentID, 10))
	payload := map[string]string{"body": body}
	var out struct {
		ID int64 `json:"id"`
	}
	if err := f.doWriteJSON(ctx, http.MethodPost, endpoint, payload, &out); err != nil {
		return fmt.Errorf("%s: reply in a review thread on %s#%d: %w", f.label, slug, number, err)
	}
	return nil
}

var (
	_ IssueCloser         = (*giteaForge)(nil)
	_ ChangeRequestEditor = (*giteaForge)(nil)
	_ ReviewPoster        = (*giteaForge)(nil)
	_ IssueCloser         = (*forgejoForge)(nil)
	_ ChangeRequestEditor = (*forgejoForge)(nil)
	_ ReviewPoster        = (*forgejoForge)(nil)
)

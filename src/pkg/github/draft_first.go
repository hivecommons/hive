package github

import (
	"context"
	"fmt"
	"strings"
)

// Draft-first PRs (hivecommons/hive#22937). On a repository that opts in
// (project.draft_first / repo_policies[].draft_first) the pr-request watcher
// and the sandbox path open the hive's PR as a draft and stamp
// DraftFirstMarker on its body. The marker is what the ready sweep keys on:
// it only ever marks ready a draft the App opened under draft-first, never a
// person's draft and never an App draft opened for another reason.
//
// The marker is not a proof of ownership (a body is editable); the sweep also
// requires the App to be the author, and MarkDraftFirstReady refuses a PR
// someone already moved between draft and ready, so a person who converts
// the PR back to draft keeps it that way.

// DraftFirstMarker is the hidden body line a draft-first PR carries.
const DraftFirstMarker = "<!-- hive:draft-first -->"

// HasDraftFirstMarker reports whether body carries DraftFirstMarker.
func HasDraftFirstMarker(body string) bool {
	return strings.Contains(body, DraftFirstMarker)
}

// withDraftFirstMarker appends the marker once.
func withDraftFirstMarker(body string) string {
	if HasDraftFirstMarker(body) {
		return body
	}
	body = strings.TrimRight(body, "\n")
	if body == "" {
		return DraftFirstMarker
	}
	return body + "\n\n" + DraftFirstMarker
}

// SetDraftFirst installs the per-repo draft-first switch read before every
// PR the hive opens. A func so a config reload is honoured on the next
// request. nil (the default) opens every PR ready for review, as before.
func (c *Client) SetDraftFirst(fn func(repo string) bool) {
	if c == nil {
		return
	}
	c.prDraftFirst = fn
}

// draftFirstFor reports whether a PR opened in repo starts as a draft.
func (c *Client) draftFirstFor(repo string) bool {
	return c != nil && c.prDraftFirst != nil && c.prDraftFirst(c.qualifyRepoName(repo))
}

// qualifyRepoName returns repo as owner/name, defaulting the owner to the
// hive org.
func (c *Client) qualifyRepoName(repo string) string {
	owner, name := c.splitRepo(strings.TrimSpace(repo))
	if owner == "" {
		return name
	}
	return owner + "/" + name
}

// draftFirstCreate picks the create call and body for a PR opened in repo:
// a draft carrying the marker on a draft-first repo, CreatePR and the body
// unchanged otherwise.
func (c *Client) draftFirstCreate(repo, body string) (createPRFunc, string) {
	if c.draftFirstFor(repo) {
		return c.CreateDraftPR, withDraftFirstMarker(body)
	}
	return c.CreatePR, body
}

// Outcomes of MarkDraftFirstReady that are not errors.
const (
	DraftFirstReadied      = "readied"
	DraftFirstNotDraft     = "not a draft"
	DraftFirstNotOpen      = "not open"
	DraftFirstHeadMoved    = "head moved"
	DraftFirstPersonToggle = "already moved between draft and ready"
)

const draftFirstReadyQuery = `query($owner: String!, $repo: String!, $number: Int!) {
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $number) {
      id state isDraft headRefOid
      timelineItems(itemTypes: [READY_FOR_REVIEW_EVENT, CONVERT_TO_DRAFT_EVENT]) { totalCount }
    }
  }
}`

// MarkDraftFirstReady marks repo#number ready for review when it is still an
// open draft that nobody has moved between draft and ready, and, when
// expectHead is set, its head is still expectHead (so a push that landed
// after the caller decided restarts the settle window). It returns
// DraftFirstReadied when it marked the PR, or one of the other DraftFirst*
// outcomes when it left it alone.
func (c *Client) MarkDraftFirstReady(ctx context.Context, repo string, number int, expectHead string) (string, error) {
	if c == nil {
		return "", ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	var data struct {
		Repository struct {
			PullRequest *struct {
				ID            string `json:"id"`
				State         string `json:"state"`
				IsDraft       bool   `json:"isDraft"`
				HeadRefOid    string `json:"headRefOid"`
				TimelineItems struct {
					TotalCount int `json:"totalCount"`
				} `json:"timelineItems"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	vars := map[string]any{"owner": owner, "repo": name, "number": number}
	if err := c.graphQL(ctx, draftFirstReadyQuery, vars, &data); err != nil {
		return "", err
	}
	pr := data.Repository.PullRequest
	if pr == nil {
		return "", fmt.Errorf("%s/%s#%d: pull request not found", owner, name, number)
	}
	switch {
	case !strings.EqualFold(pr.State, "OPEN"):
		return DraftFirstNotOpen, nil
	case !pr.IsDraft:
		return DraftFirstNotDraft, nil
	case pr.TimelineItems.TotalCount > 0:
		return DraftFirstPersonToggle, nil
	case strings.TrimSpace(expectHead) != "" && !SameCommit(pr.HeadRefOid, expectHead):
		return DraftFirstHeadMoved, nil
	}
	if err := c.MarkPRReadyForReview(ctx, pr.ID); err != nil {
		return "", err
	}
	return DraftFirstReadied, nil
}

// SameCommit reports whether two commit ids name the same commit, allowing
// either to be abbreviated.
func SameCommit(a, b string) bool {
	a, b = strings.ToLower(strings.TrimSpace(a)), strings.ToLower(strings.TrimSpace(b))
	if a == "" || b == "" {
		return false
	}
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

// noteDraftFirstRow records one draft-first row seen while enumerating repo.
// Enumeration's per-repo fetch keeps its signature; the aggregate collects
// the rows with takeDraftFirstRows right after it.
func (c *Client) noteDraftFirstRow(repo string, pr PullRequest) {
	if c == nil {
		return
	}
	c.draftFirstMu.Lock()
	defer c.draftFirstMu.Unlock()
	if c.draftFirstRows == nil {
		c.draftFirstRows = map[string][]PullRequest{}
	}
	c.draftFirstRows[repo] = append(c.draftFirstRows[repo], pr)
}

// takeDraftFirstRows returns and forgets the rows noted for repo.
func (c *Client) takeDraftFirstRows(repo string) []PullRequest {
	if c == nil {
		return nil
	}
	c.draftFirstMu.Lock()
	defer c.draftFirstMu.Unlock()
	rows := c.draftFirstRows[repo]
	delete(c.draftFirstRows, repo)
	return rows
}

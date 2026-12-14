package github

import (
	"context"
	"fmt"
	"strings"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/crux/logscrub"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/issueshape"
	"github.com/hivecommons/hive/pkg/spekmarker"
)

const spekRFCLookupMaxPages = 50

// SpekRFCState describes an open Spek RFC issue found by artifact_id, along
// with whether any child issues have already been filed for it.
type SpekRFCState struct {
	Number           int
	URL              string
	ID               int64
	Title            string
	Body             string
	HasFiledChildren bool
}

// FindSpekRFCByArtifactID searches open issues in repo for an umbrella Spek
// RFC matching artifactID (<!-- spek:publish ... artifact_id=<id> --> without
// task=). When found, it checks both native sub-issues and open child markers
// so callers know whether children have already been filed.
func (c *Client) FindSpekRFCByArtifactID(ctx context.Context, repo, artifactID string) (SpekRFCState, bool, error) {
	if c == nil || c.client == nil {
		return SpekRFCState{}, false, ErrNoGitHubClient
	}
	artifactID = strings.TrimSpace(artifactID)
	if artifactID == "" {
		return SpekRFCState{}, false, nil
	}
	owner, repoName := c.splitRepo(repo)
	if err := validateRepoRef(owner, repoName); err != nil {
		return SpekRFCState{}, false, fmt.Errorf("FindSpekRFCByArtifactID: %w", err)
	}
	opts := &gh.IssueListByRepoOptions{
		State:       "open",
		Sort:        "created",
		Direction:   "desc",
		ListOptions: gh.ListOptions{PerPage: 100},
	}
	var rfc *gh.Issue
	var hasChildMarker bool
	for page := 1; page <= spekRFCLookupMaxPages; page++ {
		opts.ListOptions.Page = page
		issues, resp, err := c.client.Issues.ListByRepo(ctx, owner, repoName, opts)
		if err != nil {
			return SpekRFCState{}, false, fmt.Errorf("listing open issues in %s/%s: %w", owner, repoName, err)
		}
		for _, is := range issues {
			if is == nil || is.IsPullRequest() {
				continue
			}
			m, ok := spekmarker.Parse(is.GetBody())
			if !ok || m.ArtifactID != artifactID {
				continue
			}
			if m.IsUmbrella() {
				rfc = is
			} else if m.IsChild() {
				hasChildMarker = true
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
	}
	if rfc == nil {
		return SpekRFCState{}, false, nil
	}
	subs, err := c.listSubIssues(ctx, owner, repoName, rfc.GetNumber())
	if err != nil {
		return SpekRFCState{}, false, fmt.Errorf("listing sub-issues of %s/%s#%d: %w", owner, repoName, rfc.GetNumber(), err)
	}
	return SpekRFCState{
		Number:           rfc.GetNumber(),
		URL:              rfc.GetHTMLURL(),
		ID:               rfc.GetID(),
		Title:            rfc.GetTitle(),
		Body:             rfc.GetBody(),
		HasFiledChildren: hasChildMarker || len(subs) > 0,
	}, true, nil
}

// EditSessionPublishRFC updates an existing dashboard-published RFC issue's
// title and body before any children have been filed, applying the same title
// tagging, template guard, canary check and scrubbing as CreateIssue.
func (c *Client) EditSessionPublishRFC(ctx context.Context, repo string, number int, title, body string) error {
	if c == nil || c.client == nil {
		return ErrNoGitHubClient
	}
	if number <= 0 {
		return fmt.Errorf("EditSessionPublishRFC: issue number is required")
	}
	owner, repoName := c.splitRepo(repo)
	if err := validateRepoRef(owner, repoName); err != nil {
		return fmt.Errorf("EditSessionPublishRFC: %w", err)
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return fmt.Errorf("EditSessionPublishRFC: title is required")
	}
	title = issueshape.AgentIssueTitle(CreateIssueRequest{Origin: config.OriginSourceDashboard}.TitleFiler(), title)
	if err := validateIssueTemplateFilled(title, body); err != nil {
		return fmt.Errorf("EditSessionPublishRFC: %w", err)
	}
	if leak, ok := c.scanCanaryText(title+"\n"+body, "hive-open-issue:"+repo); ok {
		if c.canaryFailClosed {
			return fmt.Errorf("ioscan canary leak detected: agent=%s source=%s", leak.Agent, leak.Source)
		}
	}
	title = logscrub.ScrubString(title)
	body = logscrub.ScrubString(body)

	_, resp, err := c.client.Issues.Edit(ctx, owner, repoName, number, &gh.IssueRequest{Title: gh.Ptr(title), Body: gh.Ptr(body)}) // writeback:solicited the session creator asked to re-publish the updated RFC before any children were filed
	c.noteWritebackOutcome(repo, resp, err)
	if err != nil {
		return fmt.Errorf("editing %s/%s#%d: %w", owner, repoName, number, err)
	}
	return nil
}

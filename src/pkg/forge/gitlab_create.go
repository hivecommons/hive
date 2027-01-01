package forge

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// CreateIssue files an issue via POST /projects/:id/issues
// (hivecommons/hive#28900). GitLab takes the labels with the create and makes
// the ones the project does not have yet. Like the other seams, every issue
// carries exactly one origin/<source> label: the caller's, else origin/forge.
func (f *gitLabForge) CreateIssue(ctx context.Context, repo, title, body string, labels []string) (IssueRef, error) {
	slug := f.projectSlug(repo)
	if strings.TrimSpace(title) == "" {
		return IssueRef{}, fmt.Errorf("gitlab: create issue in %q: a title is required", slug)
	}
	payload := map[string]string{
		"title":       title,
		"description": body,
		"labels":      strings.Join(config.WithOriginLabel(labels, config.OriginSourceForge), ","),
	}
	var out struct {
		IID    int    `json:"iid"`
		WebURL string `json:"web_url"`
	}
	endpoint := fmt.Sprintf("/projects/%s/issues", url.PathEscape(slug))
	if err := f.doWriteJSON(ctx, http.MethodPost, endpoint, payload, &out); err != nil {
		return IssueRef{}, fmt.Errorf("gitlab: create issue in %q: %w", slug, err)
	}
	return IssueRef{Number: out.IID, URL: out.WebURL}, nil
}

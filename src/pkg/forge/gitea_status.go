package forge

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// CombinedStatus reads GET /repos/{owner}/{repo}/commits/{sha}/status, which
// Gitea and Forgejo both serve, so the Forgejo adapter inherits it.
func (f *giteaForge) CombinedStatus(ctx context.Context, repo, sha string) (string, int, error) {
	if strings.TrimSpace(sha) == "" {
		return "", 0, fmt.Errorf("%s: combined status: sha is required", f.label)
	}
	owner, name := f.ownerRepo(repo)
	var out struct {
		State      string `json:"state"`
		TotalCount int    `json:"total_count"`
	}
	endpoint := fmt.Sprintf("/repos/%s/%s/commits/%s/status", url.PathEscape(owner), url.PathEscape(name), url.PathEscape(sha))
	if err := f.getJSON(ctx, endpoint, nil, &out); err != nil {
		return "", 0, fmt.Errorf("%s: combined status %s@%s: %w", f.label, repo, sha, err)
	}
	return out.State, out.TotalCount, nil
}

var (
	_ CommitStatusReader = (*giteaForge)(nil)
	_ CommitStatusReader = (*forgejoForge)(nil)
)

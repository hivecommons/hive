package forge

import (
	"context"
	"fmt"
	"net/url"
)

// ItemLabels reads the current labels on an issue or pull request, including closed items.
func (f *giteaForge) ItemLabels(ctx context.Context, repo string, number int) ([]string, error) {
	owner, name := f.ownerRepo(repo)
	endpoint := fmt.Sprintf("/repos/%s/%s/issues/%d", url.PathEscape(owner), url.PathEscape(name), number)
	var issue gtIssue
	if err := f.getJSON(ctx, endpoint, nil, &issue); err != nil {
		return nil, fmt.Errorf("%s: read labels for %s/%s#%d: %w", f.label, owner, name, number, err)
	}
	return labelNames(issue.Labels), nil
}

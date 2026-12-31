package forge

import (
	"context"

	"github.com/hivecommons/hive/pkg/github"
)

// ChangedPathsReader is the OPTIONAL seam a caller reads the files a change
// request changed through, open or merged. Hive News uses it to tell which
// folders a merge touched (hivecommons/hive#28897). Only the GitHub adapter
// implements it today; a caller without one goes on without file paths, the
// way the other optional seams are used.
type ChangedPathsReader interface {
	// ChangedPaths returns the paths change request `number` in `repo`
	// changed, the old side of a rename included, in no set order.
	ChangedPaths(ctx context.Context, repo string, number int) ([]string, error)
}

type gitHubChangedPaths struct{ client *github.Client }

// NewGitHubChangedPathsReader reads changed paths through the hive's own
// GitHub client. It returns nil without one.
func NewGitHubChangedPathsReader(client *github.Client) ChangedPathsReader {
	if client == nil {
		return nil
	}
	return gitHubChangedPaths{client: client}
}

func (f gitHubChangedPaths) ChangedPaths(ctx context.Context, repo string, number int) ([]string, error) {
	return f.client.PullRequestChangedPaths(ctx, repo, number)
}

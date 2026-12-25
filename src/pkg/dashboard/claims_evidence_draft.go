package dashboard

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// draftCommitRESTCaller tags the one commit read of draftCommitAt.
const draftCommitRESTCaller = "hive:contribute_draft_commit"

// draftCommitAt is when the holder of c made the newest commit on the open
// draft pull request that covers the issue, or the zero time when there is no
// such commit (hivecommons/hive#26962). A draft does not lift the
// no-evidence rule, and a push to it leaves no event on the issue's timeline,
// so this is the only place that push can be seen. The commit's own login is
// compared, not the pull request's author: a worker may be finishing a draft
// that an earlier worker opened. It makes at most one forge read. A commit
// that no longer exists is no sign of work; any other failed read is an error.
func (h *ContributeWSHub) draftCommitAt(ctx context.Context, c claims.Claim) (time.Time, error) {
	if c.Kind != claims.KindContributor || c.Holder == "" ||
		h.server == nil || h.server.deps == nil || h.server.deps.IssueClaimed == nil || h.server.deps.GHClient == nil {
		return time.Time{}, nil
	}
	pr, ok := h.server.deps.IssueClaimed(c.Repo, c.Issue)
	if !ok {
		pr, ok = h.server.deps.IssueClaimed(repoNameOnly(c.Repo), c.Issue)
	}
	if !ok || !pr.NeverMerges || pr.MergedPR || pr.PRHead == "" || !sameRepoSpelling(coveringPRRepo(pr), c.Repo) {
		return time.Time{}, nil
	}
	owner, name, ok := strings.Cut(c.Repo, "/")
	client := h.server.deps.GHClient.GoGitHub()
	if !ok || client == nil {
		return time.Time{}, nil
	}
	commit, resp, err := client.Repositories.GetCommit(ghpkg.WithRESTCaller(ctx, draftCommitRESTCaller), owner, name, pr.PRHead, nil)
	if err != nil {
		if resp != nil && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnprocessableEntity) {
			return time.Time{}, nil
		}
		return time.Time{}, err
	}
	if !strings.EqualFold(commit.GetCommitter().GetLogin(), c.Holder) && !strings.EqualFold(commit.GetAuthor().GetLogin(), c.Holder) {
		return time.Time{}, nil
	}
	return commit.GetCommit().GetCommitter().GetDate().Time, nil
}

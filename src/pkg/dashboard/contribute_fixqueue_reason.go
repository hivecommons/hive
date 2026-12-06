package dashboard

import (
	"context"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
)

// fixReasonStale re-checks, right before a fix-pr dispatch, that the
// conflict reason it was queued on ("conflicting", "label:needs-rebase", ...)
// still holds for the PR as it reads now, and says why not ("head-moved" or
// "conflict-cleared"). A fix queued on a stale needs-rebase label once went
// to the relay 68 seconds after the label was gone, for a PR the rebase had
// already fixed (hivecommons/hive#21903). Dropping it is safe: a later pass
// that finds a real reason queues it again.
//
// "" means the reason holds, is not a conflict reason (which this check does
// not re-judge), or the PR could not be read; the dispatch then goes on as
// before.
func (h *ContributeWSHub) fixReasonStale(ctx context.Context, it fixqueue.Item) string {
	if _, ok := automerge.ConflictReasonHolds(it.Cause.Signature, "", nil); !ok {
		return ""
	}
	pr, err := h.fixPRRead(ctx, it.Repo, it.Number)
	if err != nil {
		h.logger.Warn("[contribute-ws] fix queue: could not re-check the queued reason; dispatching", "pr", it.Key(), "reason", it.Cause.Signature, "error", err)
		return ""
	}
	if pr == nil {
		return ""
	}
	if holds, _ := automerge.ConflictReasonHolds(it.Cause.Signature, it.HeadSHA, pr); holds {
		return ""
	}
	if head := strings.TrimSpace(pr.GetHead().GetSHA()); head != "" && strings.TrimSpace(it.HeadSHA) != "" && !strings.EqualFold(head, strings.TrimSpace(it.HeadSHA)) {
		return "head-moved"
	}
	return "conflict-cleared"
}

// fixPRRead reads repo#number for fixReasonStale. Nil without a client.
func (h *ContributeWSHub) fixPRRead(ctx context.Context, repo string, number int) (*gh.PullRequest, error) {
	repo = h.canonicalRepoKey(repo)
	if h.fixPRReadHook != nil {
		return h.fixPRReadHook(ctx, repo, number)
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return nil, nil
	}
	owner, name, ok := strings.Cut(strings.TrimSpace(repo), "/")
	if !ok || owner == "" || name == "" || number <= 0 {
		return nil, nil
	}
	client := h.server.deps.GHClient.GoGitHub()
	if client == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(github.WithRESTCaller(ctx, fixPRStateRESTCaller), fixPRStateTimeout)
	defer cancel()
	pr, _, err := client.PullRequests.Get(ctx, owner, name, number)
	return pr, err
}

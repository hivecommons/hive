package dashboard

import (
	"context"
	"fmt"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
)

// fixStaleHeadMoved is the word fixReasonStale returns when the PR's head
// moved under the queued reason. A released item dropped for it records the
// same word as its QueueRelease.Why (releaseDroppedHeadMoved), so the row's
// wording cannot drift between two spellings of it.
const fixStaleHeadMoved = "head-moved"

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
		return fixStaleHeadMoved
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

// fixPRBaseRef is the branch repo#number targets, for the fix-pr prompt's
// queue-gated note (hivecommons/hive#22647): from the forge-state cache when
// it holds the PR, else with one PR read. "" when it cannot be read, which
// the prompt treats as not queue-gated.
func (h *ContributeWSHub) fixPRBaseRef(ctx context.Context, repo string, number int) string {
	repo = h.canonicalRepoKey(repo)
	if h.fixPRReadHook == nil && h.server != nil && h.server.deps != nil && h.server.deps.GHClient != nil {
		if view := h.server.deps.GHClient.ForgeStateView(); view != nil {
			if snap, ok := view.Snapshot(repo); ok {
				if item, ok := snap.PRs[number]; ok && strings.TrimSpace(item.BaseRef) != "" {
					return strings.TrimSpace(item.BaseRef)
				}
			}
		}
	}
	pr, err := h.fixPRRead(ctx, repo, number)
	if err != nil {
		h.logger.Warn("[contribute-ws] fix queue: could not read the PR's base; the prompt treats it as not queue-gated", "pr", fmt.Sprintf("%s#%d", repo, number), "error", err)
		return ""
	}
	if pr == nil {
		return ""
	}
	return strings.TrimSpace(pr.GetBase().GetRef())
}

// fixPRMeta is repo#number's title, web URL and current head SHA, for a
// fix-pr task whose queued item lacks them (hivecommons/hive#22742): from
// the forge-state cache when it holds the PR, else with one PR read. Empty
// strings when it cannot be read; the task then goes out as before.
func (h *ContributeWSHub) fixPRMeta(ctx context.Context, repo string, number int) (title, url, head string) {
	repo = h.canonicalRepoKey(repo)
	if h.fixPRReadHook == nil && h.server != nil && h.server.deps != nil && h.server.deps.GHClient != nil {
		if view := h.server.deps.GHClient.ForgeStateView(); view != nil {
			if snap, ok := view.Snapshot(repo); ok {
				if item, ok := snap.PRs[number]; ok && strings.TrimSpace(item.HeadSHA) != "" {
					return strings.TrimSpace(item.Title), strings.TrimSpace(item.HTMLURL), strings.TrimSpace(item.HeadSHA)
				}
			}
		}
	}
	pr, err := h.fixPRRead(ctx, repo, number)
	if err != nil {
		h.logger.Warn("[contribute-ws] fix queue: could not read the PR's title, URL and head for the fix-pr task", "pr", fmt.Sprintf("%s#%d", repo, number), "error", err)
		return "", "", ""
	}
	if pr == nil {
		return "", "", ""
	}
	return strings.TrimSpace(pr.GetTitle()), strings.TrimSpace(pr.GetHTMLURL()), strings.TrimSpace(pr.GetHead().GetSHA())
}

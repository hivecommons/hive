package dashboard

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
)

// fixPRReadDeferred reports whether a fix-queue PR read failed only for
// want of time or GitHub API budget: the read's context ran out, the pacing
// transport shed the request or the critical reserve refused it
// (github.ErrPacingShed, which ErrAPIBudgetReserve matches), or GitHub
// answered with a rate limit. Below the critical floor the transport
// refuses every one of these reads until the reset, and the dispatch and
// requeue loops keep asking, so a WARN per pass fed the repeated-error
// self-reporter 1968 times in ten minutes on the reporting hive
// (hivecommons/hive#26465) — the same stand-down the verify-close sweep
// (hivecommons/hive#26290) and the open-PR guard (hivecommons/hive#26393)
// already log at Debug. The condition is self-limiting: nothing is spent on
// a refused read and every caller retries on its next pass.
func fixPRReadDeferred(err error) bool {
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		return true
	case errors.Is(err, github.ErrPacingShed):
		return true
	}
	_, limited := github.RateLimitRetryDelay(err, time.Now())
	return limited
}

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
// before. The hive's own stale draft (finishDraftReason) is stale too once it
// moved or is no longer a draft (hivecommons/hive#27329).
func (h *ContributeWSHub) fixReasonStale(ctx context.Context, it fixqueue.Item) string {
	finishDraft := it.Cause.Signature == finishDraftReason
	if _, ok := automerge.ConflictReasonHolds(it.Cause.Signature, "", nil); !ok && !finishDraft {
		return ""
	}
	pr, err := h.fixPRRead(ctx, it.Repo, it.Number)
	if err != nil {
		if fixPRReadDeferred(err) {
			h.logger.Debug("[contribute-ws] fix queue: queued-reason recheck deferred by api pacing; dispatching", "pr", it.Key(), "reason", it.Cause.Signature, "error", err)
		} else {
			h.logger.Warn("[contribute-ws] fix queue: could not re-check the queued reason; dispatching", "pr", it.Key(), "reason", it.Cause.Signature, "error", err)
		}
		return ""
	}
	if pr == nil {
		return ""
	}
	if finishDraft {
		switch {
		case !strings.EqualFold(pr.GetHead().GetSHA(), it.HeadSHA):
			return fixStaleHeadMoved
		case !pr.GetDraft():
			return "draft-finished"
		}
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
		if fixPRReadDeferred(err) {
			h.logger.Debug("[contribute-ws] fix queue: PR base read deferred by api pacing; the prompt treats it as not queue-gated", "pr", fmt.Sprintf("%s#%d", repo, number), "error", err)
		} else {
			h.logger.Warn("[contribute-ws] fix queue: could not read the PR's base; the prompt treats it as not queue-gated", "pr", fmt.Sprintf("%s#%d", repo, number), "error", err)
		}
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
		if fixPRReadDeferred(err) {
			h.logger.Debug("[contribute-ws] fix queue: PR title, URL and head read deferred by api pacing; the task goes out without them", "pr", fmt.Sprintf("%s#%d", repo, number), "error", err)
		} else {
			h.logger.Warn("[contribute-ws] fix queue: could not read the PR's title, URL and head for the fix-pr task", "pr", fmt.Sprintf("%s#%d", repo, number), "error", err)
		}
		return "", "", ""
	}
	if pr == nil {
		return "", "", ""
	}
	return strings.TrimSpace(pr.GetTitle()), strings.TrimSpace(pr.GetHTMLURL()), strings.TrimSpace(pr.GetHead().GetSHA())
}

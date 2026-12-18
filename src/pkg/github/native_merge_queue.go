package github

import (
	"context"
	"fmt"
	"time"
)

// NativeMergeQueueEntry is GitHub's current queue position and provenance.
type NativeMergeQueueEntry struct {
	ID       string
	Position int
	State    string
	Enqueuer struct {
		Typename string `json:"__typename"`
		Login    string
	}
}

// NativeMergeQueueRemoval is a RemovedFromMergeQueueEvent: who took the PR
// out of its queue. The merge queue itself acts as the github-merge-queue
// Bot (a failed group, a conflict); the App withdrawing its own entry acts
// as the App's Bot; a person acts as a User. CreatedAt is when GitHub
// recorded the removal: it orders two removals, so nothing depends on the
// order the timeline returns them in. BeforeCommit is the PR head the
// removed entry held: it tells whether a removal of an entry someone else
// queued was a rejection of the head the hive is about to queue
// (hivecommons/hive#21529). Its Oid is empty when GitHub reports none.
type NativeMergeQueueRemoval struct {
	ID        string
	Reason    string
	CreatedAt time.Time
	Actor     struct {
		Typename string `json:"__typename"`
		Login    string
	}
	BeforeCommit struct{ Oid string }
}

// NativeMergeQueueState describes the queue on a PR's target branch.
type NativeMergeQueueState struct {
	ID         string
	HeadRefOid string
	// ReviewDecision is GitHub's verdict on the reviews the base requires:
	// REVIEW_REQUIRED, CHANGES_REQUESTED or APPROVED, and empty when GitHub
	// reports none (a base that requires no review).
	ReviewDecision      string
	IsMergeQueueEnabled bool
	IsInMergeQueue      bool
	MergeQueueEntry     *NativeMergeQueueEntry
	// TimelineItems holds the PR's last two removals from the queue, if
	// any. The latest one ended the PR's last queue entry; the ID of the one
	// before it names the cycle that entry was made in, which is how a
	// restarted hive finds its own enqueue in the mutation journal.
	TimelineItems struct{ Nodes []NativeMergeQueueRemoval }
}

// NativeMergeQueueAvailable excludes static tokens, notably workflow tokens:
// only App installation events reliably start merge_group workflows.
func (c *Client) NativeMergeQueueAvailable() bool { return c != nil && c.appAuth != nil }

func (c *Client) ReadNativeMergeQueue(ctx context.Context, id string) (NativeMergeQueueState, error) {
	var out struct{ Node *NativeMergeQueueState }
	err := c.graphQL(ctx, `query($id: ID!) { node(id: $id) { ... on PullRequest {
 id headRefOid reviewDecision isMergeQueueEnabled isInMergeQueue
 mergeQueueEntry { id position state enqueuer { __typename login } }
 timelineItems(last: 2, itemTypes: [REMOVED_FROM_MERGE_QUEUE_EVENT]) { nodes { ... on RemovedFromMergeQueueEvent { id reason createdAt actor { __typename login } beforeCommit { oid } } } }
 } } }`, map[string]any{"id": id}, &out)
	if err != nil {
		return NativeMergeQueueState{}, err
	}
	if out.Node == nil || out.Node.ID == "" {
		return NativeMergeQueueState{}, fmt.Errorf("merge queue: pull request %s unavailable", id)
	}
	return *out.Node, nil
}

// EnqueueNativePullRequest pins the exact head that passed Hive's gates.
func (c *Client) EnqueueNativePullRequest(ctx context.Context, id, head string) (*NativeMergeQueueEntry, error) {
	if !c.NativeMergeQueueAvailable() {
		return nil, fmt.Errorf("native merge queue requires App installation authentication")
	}
	var out struct {
		EnqueuePullRequest struct{ MergeQueueEntry *NativeMergeQueueEntry }
	}
	err := c.graphQL(ctx, `mutation($input: EnqueuePullRequestInput!) {
 enqueuePullRequest(input: $input) { mergeQueueEntry { id position state enqueuer { __typename login } } }
 }`, map[string]any{"input": map[string]any{"pullRequestId": id, "expectedHeadOid": head}}, &out)
	if err != nil {
		return nil, err
	}
	if out.EnqueuePullRequest.MergeQueueEntry == nil {
		return nil, fmt.Errorf("enqueue returned no merge queue entry")
	}
	return out.EnqueuePullRequest.MergeQueueEntry, nil
}

// DequeueNativePullRequest withdraws a queued pull request. Unlike
// EnqueuePullRequestInput, DequeuePullRequestInput names the pull request's
// node ID `id`, and GitHub rejects `pullRequestId` there as an undefined field.
func (c *Client) DequeueNativePullRequest(ctx context.Context, id string) error {
	if !c.NativeMergeQueueAvailable() {
		return fmt.Errorf("native merge queue requires App installation authentication")
	}
	return c.graphQL(ctx, `mutation($input: DequeuePullRequestInput!) {
 dequeuePullRequest(input: $input) { clientMutationId }
 }`, map[string]any{"input": map[string]any{"id": id}}, nil)
}

// NativeMergeQueueMethod reads the branch-wide merge method: enqueue has no
// per-PR method override, so mixed-authorship PRs must verify this first.
func (c *Client) NativeMergeQueueMethod(ctx context.Context, id, branch string) (string, error) {
	var out struct {
		Node struct {
			Repository struct {
				MergeQueue *struct{ Configuration struct{ MergeMethod string } }
			}
		}
	}
	err := c.graphQL(ctx, `query($id: ID!, $branch: String!) { node(id: $id) {
 ... on PullRequest { repository { mergeQueue(branch: $branch) { configuration { mergeMethod } } } }
 } }`, map[string]any{"id": id, "branch": branch}, &out)
	if err != nil {
		return "", err
	}
	if out.Node.Repository.MergeQueue == nil {
		return "", fmt.Errorf("merge queue configuration unavailable")
	}
	return out.Node.Repository.MergeQueue.Configuration.MergeMethod, nil
}

package forge

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// QueueForge is the narrow contract a merge queue needs from a git host: read
// the admitted change requests, build a temporary branch of batched heads, read
// CI on it, and fast-forward the base. It deliberately uses no forge-specific
// concept (no merge_group, no pull_request_target), so GitHub, GitLab, Gitea
// and Forgejo all implement it over plain REST.
//
// The contract and its conformance suite come from hivecommons/buzzsaw
// (internal/mergeq/forge and internal/mergeq/forgetest). The suite is copied
// under testdata/buzzsaw, pinned to the commit in testdata/buzzsaw/PIN.md, and
// run against every adapter in queue_conformance_test.go; see
// docs/design-merge-queue.md section 3 in buzzsaw for the decision.
//
// Method names follow Merger, CommitStatusReader and IssueWriter: RefStatus is
// the commit status read, Comment and Dequeue are the issue writes.
type QueueForge interface {
	Kind() string
	// ListQueued returns open change requests admitted to the queue for base,
	// in no particular order. Admission is a label set by a human, bot or Hive.
	ListQueued(ctx context.Context, base string) ([]QueuePR, error)
	BaseTip(ctx context.Context, base string) (string, error)
	// CreateTempRef creates branch name at parent, then merges each member head
	// in order and returns the resulting tip. On a conflict it deletes the
	// branch and returns *QueueConflictError.
	CreateTempRef(ctx context.Context, name, parent string, members []QueuePR) (string, error)
	// RefStatus aggregates every required CI signal for sha. A commit with no
	// signal yet is QueuePending.
	RefStatus(ctx context.Context, name, sha string) (QueueStatus, error)
	// FastForward moves base to sha without force. ErrQueueBaseMoved if not a
	// fast-forward.
	FastForward(ctx context.Context, base, sha string) error
	// DeleteRef removes a branch; deleting an absent branch is not an error.
	DeleteRef(ctx context.Context, name string) error
	Comment(ctx context.Context, number int, body string) error
	// Dequeue removes admission and marks the change request failed so it is
	// not re-admitted until a human re-queues it.
	Dequeue(ctx context.Context, number int, reason string) error
	// ListRefs returns branch names that start with prefix, so a restarted
	// queue can delete temporary branches a crashed run left behind.
	ListRefs(ctx context.Context, prefix string) ([]string, error)
}

// QueueState is the aggregate CI state of one commit.
type QueueState int

const (
	QueuePending QueueState = iota
	QueueSuccess
	QueueFailure
)

// QueueStatus is CI's verdict for a temporary ref.
type QueueStatus struct {
	State  QueueState
	Detail string
}

// QueuePR is one admitted change request. HeadSHA is the exact commit
// admitted; the queue tests that commit, never a moving branch name.
type QueuePR struct {
	Number     int
	HeadSHA    string
	Priority   int
	Hold       bool
	EnqueuedAt time.Time
	// Files lists the paths changed. Nil means unknown.
	Files []string
}

// ErrQueueBaseMoved means the base branch was not an ancestor of the commit
// being landed (someone else pushed). The queue rebuilds.
var ErrQueueBaseMoved = errors.New("forge: base moved")

// QueueConflictError reports the change request whose head could not be merged
// onto the batch.
type QueueConflictError struct{ PR int }

func (e *QueueConflictError) Error() string {
	return fmt.Sprintf("forge: merge conflict for change request #%d", e.PR)
}

// Queue label defaults.
const (
	DefaultQueueLabel  = "queue"
	DefaultQueueFailed = "queue/failed"
	DefaultQueueHold   = "hold"
)

// defaultQueueExcludeBranchPrefixes are forward-merge branches: they must stay
// merge commits, not be batched.
var defaultQueueExcludeBranchPrefixes = []string{"sync/", "topup/"}

// QueueOptions configures which labels carry queue policy.
type QueueOptions struct {
	// Queue is the admission label (default "queue").
	Queue string
	// Failed marks a dequeued change request (default "queue/failed").
	Failed string
	// Hold labels keep an admitted change request out of batches (default "hold").
	Hold []string
	// Priority maps a label to a priority; the highest present wins.
	Priority map[string]int
	// AdmitAll, when set, replaces Queue: all of these labels must be present.
	AdmitAll []string
	// RequiredChecks must all be reported and green before a commit is a success.
	RequiredChecks []string
	// ExcludeBranchPrefixes (GitHub) lists head branch prefixes that never
	// enter the queue. Nil means sync/ and topup/; an empty slice disables.
	ExcludeBranchPrefixes []string
	// AllowForks (GitHub) admits change requests from other repositories.
	AllowForks bool
}

func (o QueueOptions) withDefaults() QueueOptions {
	if o.Queue == "" {
		o.Queue = DefaultQueueLabel
	}
	if o.Failed == "" {
		o.Failed = DefaultQueueFailed
	}
	if len(o.Hold) == 0 {
		o.Hold = []string{DefaultQueueHold}
	}
	if o.ExcludeBranchPrefixes == nil {
		o.ExcludeBranchPrefixes = defaultQueueExcludeBranchPrefixes
	}
	return o
}

// admit applies the label policy. draft marks a draft or WIP change request,
// which is always held.
func (o QueueOptions) admit(number int, headSHA string, names []string, draft bool) (QueuePR, bool) {
	have := map[string]bool{}
	pr := QueuePR{Number: number, HeadSHA: headSHA, Hold: draft}
	for _, n := range names {
		have[n] = true
		for _, h := range o.Hold {
			pr.Hold = pr.Hold || n == h
		}
		if p, ok := o.Priority[n]; ok && p > pr.Priority {
			pr.Priority = p
		}
	}
	queued := have[o.Queue]
	if len(o.AdmitAll) > 0 {
		queued = true
		for _, a := range o.AdmitAll {
			queued = queued && have[a]
		}
	}
	return pr, queued && !have[o.Failed]
}

// excludedBranch reports whether a head branch must stay out of the queue.
func (o QueueOptions) excludedBranch(headRef string) bool {
	for _, p := range o.ExcludeBranchPrefixes {
		if p != "" && strings.HasPrefix(headRef, p) {
			return true
		}
	}
	return false
}

// NewQueueForge builds the QueueForge for kind over repo (owner/name; GitLab:
// group/subgroup/project). token, opts and kind behave as in NewForge.
func NewQueueForge(kind Kind, token string, opts Options, repo string, qopts QueueOptions) (QueueForge, error) {
	if repo == "" {
		return nil, errors.New("forge: queue repo is required")
	}
	f, err := NewForge(kind, token, opts)
	if err != nil {
		return nil, err
	}
	return AsQueueForge(f, repo, qopts)
}

// AsQueueForge returns the QueueForge view of an existing Forge, reusing its
// base URL, credentials and HTTP client.
func AsQueueForge(f Forge, repo string, qopts QueueOptions) (QueueForge, error) {
	qopts = qopts.withDefaults()
	switch v := f.(type) {
	case *gitHubForge:
		return newQueueGitHub(v, repo, qopts), nil
	case *forgejoForge:
		return newQueueGitea(v.giteaForge, string(KindForgejo), repo, qopts), nil
	case *giteaForge:
		return newQueueGitea(v, string(KindGitea), repo, qopts), nil
	case *gitLabForge:
		return newQueueGitLab(v, repo, qopts), nil
	}
	return nil, fmt.Errorf("forge: %T does not support the merge queue", f)
}

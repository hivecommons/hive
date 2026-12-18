// Package forge is the narrow contract the merge queue needs from a git host.
// It deliberately uses no forge-specific concept (no merge_group, no
// pull_request_target): the queue builds temporary branches, reads CI status of
// a commit, and fast-forwards the base. Any host that can do those three things
// can host a queue, including GitHub Enterprise Server, Forgejo, Gitea, GitLab
// and a plain git remote.
//
// Alignment with Hive's src/pkg/forge: method names and semantics follow its
// Merger (merge), CommitStatusReader (CombinedStatus) and IssueWriter
// (comment, labels) so one adapter can implement both. The queue-only methods
// (CreateTempRef, FastForward, DeleteRef) are the proposed QueueForge
// extension upstream; see docs/design-merge-queue.md.
package forge

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// State is the aggregate CI state of one commit.
type State int

const (
	Pending State = iota
	Success
	Failure
)

func (s State) String() string {
	switch s {
	case Success:
		return "success"
	case Failure:
		return "failure"
	default:
		return "pending"
	}
}

// Status is CI's verdict for a temporary ref.
type Status struct {
	State  State
	Detail string
}

// PR is one admitted change request. HeadSHA is the exact commit admitted; the
// queue tests that commit, never a moving branch name.
type PR struct {
	Number     int
	HeadSHA    string
	Priority   int
	Hold       bool
	EnqueuedAt time.Time
	// Files lists the paths the PR changes. Optional: nil means unknown, and a
	// path router then sends the PR to its fallback lane.
	Files []string
}

// ErrBaseMoved means the base branch was not a fast-forward ancestor of the
// commit being landed (someone else pushed). The queue rebuilds.
var ErrBaseMoved = errors.New("forge: base moved")

// ConflictError reports the PR whose head could not be merged onto the batch.
type ConflictError struct{ PR int }

func (e *ConflictError) Error() string { return fmt.Sprintf("forge: merge conflict for PR #%d", e.PR) }

// Forge is implemented once per host.
type Forge interface {
	Kind() string
	// ListQueued returns open PRs admitted to the queue for base, in no
	// particular order. Admission is a label (or equivalent) set by a human,
	// bot or Hive; the queue never decides policy.
	ListQueued(ctx context.Context, base string) ([]PR, error)
	BaseTip(ctx context.Context, base string) (string, error)
	// CreateTempRef creates branch name at parent, then merges each member head
	// in order. It returns the resulting tip. On a conflict it deletes the
	// branch and returns *ConflictError.
	CreateTempRef(ctx context.Context, name, parent string, members []PR) (string, error)
	// RefStatus aggregates every required CI signal for sha. A commit with no
	// signal yet is Pending.
	RefStatus(ctx context.Context, name, sha string) (Status, error)
	// FastForward moves base to sha without force. ErrBaseMoved if not a
	// fast-forward.
	FastForward(ctx context.Context, base, sha string) error
	DeleteRef(ctx context.Context, name string) error
	Comment(ctx context.Context, number int, body string) error
	// Dequeue removes admission and marks the PR failed so it is not re-admitted
	// until a human re-queues it.
	Dequeue(ctx context.Context, number int, reason string) error
}

// Notifier is optional: a forge with webhooks can wake the queue early. The
// queue still polls, so a lost event costs latency, never correctness.
type Notifier interface {
	Wake() <-chan struct{}
}

// RefLister is optional: a forge that can list branches lets the queue delete
// temporary branches left by a crashed run on start.
type RefLister interface {
	// ListRefs returns branch names that start with prefix.
	ListRefs(ctx context.Context, prefix string) ([]string, error)
}

// FileLister is optional: a forge that can list the files a PR changes lets
// path and CODEOWNERS routers place PRs in lanes.
type FileLister interface {
	// ListFiles returns the paths changed by PR number.
	ListFiles(ctx context.Context, number int) ([]string, error)
}

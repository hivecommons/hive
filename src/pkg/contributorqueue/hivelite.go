package contributorqueue

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/hivecommons/hive/pkg/hivelitequeue"
)

// HiveLiteSpoke is the lease side of a repository a hive-lite spoke (reef,
// school) serves: the relay calls of hivelitequeue.Client for one
// contributor on one spoke. *hivelitequeue.Client satisfies it.
//
// On a spoke repository the stage labels alone cannot keep hive-lite's own
// workers off an item: they honour only hive-lite's lease, and taking
// `hive-lite/actionable` off instead makes hive-lite record the item as
// closed and restart it about ten minutes after the label returns
// (#25290). So a claim there takes the lease first and leaves the pool
// label alone; heartbeat, submit and release carry the lease along, and
// submit reports the PR so hive-lite adopts it into its review and merge
// lanes.
type HiveLiteSpoke interface {
	Claim(ctx context.Context, want hivelitequeue.Ref) (*hivelitequeue.Lease, error)
	Heartbeat(ctx context.Context, lease *hivelitequeue.Lease, note string) error
	Submit(ctx context.Context, lease *hivelitequeue.Lease, prURL, summary string) error
	Release(ctx context.Context, lease *hivelitequeue.Lease, reason string, noWorkNeeded bool) error
	Fail(ctx context.Context, lease *hivelitequeue.Lease, kind, reason string) error
}

var _ HiveLiteSpoke = (*hivelitequeue.Client)(nil)

// HiveLiteResolver names the spoke that serves repo for agent. It returns
// (nil, nil) for a repository no hive-lite spoke serves, and an error when
// a spoke serves it but agent cannot take its lease (no registration token
// on that spoke): such a repository is refused, never worked through the
// stage labels alone, because hive-lite's workers would not see the claim.
type HiveLiteResolver func(agent Agent, repo string) (HiveLiteSpoke, error)

// ErrSpokeExcluded is an issue a hive-lite spoke would not lease, as
// hivelitequeue.Offerable reads it: not in hive-lite's pool, held, parked,
// or claimed by someone hive-lite honours.
type ErrSpokeExcluded struct {
	Ref    Ref
	Reason string
	Detail string
}

func (e *ErrSpokeExcluded) Error() string {
	msg := fmt.Sprintf("%s is not offered by its hive-lite spoke (%s", e.Ref, e.Reason)
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	return msg + ")"
}

// errNoLease is a spoke claim this writer holds no lease for: it was rebuilt
// from the ledger after a restart, and the relay needs the lease's task ID
// to resume it.
var errNoLease = &hivelitequeue.ErrLeaseLost{Reason: "this writer holds no hive-lite lease for the claim (restarted since the claim)"}

// spokeFor resolves the spoke serving repo for agent, or nil.
func (s *Service) spokeFor(agent Agent, repo string) (HiveLiteSpoke, error) {
	if s.opts.HiveLite == nil {
		return nil, nil
	}
	return s.opts.HiveLite(agent, repo)
}

// spokeIssue is is as hivelitequeue reads it: the body and comments are the
// bodies its claim markers live in.
func spokeIssue(is Issue) hivelitequeue.Issue {
	bodies := make([]string, 0, len(is.Comments)+1)
	bodies = append(bodies, is.Body)
	for _, c := range is.Comments {
		bodies = append(bodies, c.Body)
	}
	return hivelitequeue.Issue{Repo: is.Repo, Number: is.Number, Title: is.Title, URL: is.URL,
		Labels: is.Labels, Assignees: is.Assignees, Bodies: bodies, UpdatedAt: is.UpdatedAt}
}

// spokeOfferable returns why the spoke would not lease is, or nil.
func spokeOfferable(is Issue, now time.Time) error {
	q := hivelitequeue.Offerable([]hivelitequeue.Issue{spokeIssue(is)}, now)
	if len(q.Exclusions) > 0 {
		x := q.Exclusions[0]
		return &ErrSpokeExcluded{Ref: is.Ref, Reason: x.Reason, Detail: x.Detail}
	}
	return nil
}

// leaseGone reports whether err means the spoke no longer holds the lease.
func leaseGone(err error) bool {
	return errors.As(err, new(*hivelitequeue.ErrLeaseLost))
}

// spokeLease returns the claim's lease, or errNoLease. Caller holds mu.
func spokeLease(c *Claim) (*hivelitequeue.Lease, error) {
	if c.lease == nil {
		return nil, errNoLease
	}
	return c.lease, nil
}

// loseLease ends a spoke claim whose lease is gone: hive-lite has the item
// back in its pool and may hand it to one of its own workers, so the stage
// claim must not outlive the lease. The issue returns to
// stage/010-actionable. Caller holds mu.
func (s *Service) loseLease(ctx context.Context, agent Agent, ref Ref, cause error) error {
	s.record(agent.ID, ref, "hive-lite-lease-lost", cause.Error())
	endErr := s.end(ctx, agent, ref, StageActionable, statusReleased, "hive-lite lease lost: "+cause.Error(), nil, false)
	return errors.Join(cause, endErr)
}

// releaseLease gives a lease back as declined: after a release or a
// non-human block has moved the stage, or on the way out of a claim that did
// not land. The error is recorded, not returned: the stage side is already
// settled, and an unreleased lease lapses on its own after
// hivelitequeue.ClaimTTL. Caller holds mu.
func (s *Service) releaseLease(ctx context.Context, spoke HiveLiteSpoke, lease *hivelitequeue.Lease, agent string, ref Ref, why string) {
	if spoke == nil || lease == nil {
		return
	}
	if err := spoke.Release(ctx, lease, why, false); err != nil && !leaseGone(err) {
		s.record(agent, ref, "hive-lite-release-failed", err.Error())
	}
}

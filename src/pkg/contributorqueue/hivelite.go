package contributorqueue

import (
	"context"
	"errors"
	"time"

	"github.com/hivecommons/hive/pkg/hivelitequeue"
)

// LeaseClient is the hive-lite side of a claim on a spoke repository: the
// relay lease hive-lite's own workers honour (hivecommons/hive#25290).
// *hivelitequeue.Client implements it.
type LeaseClient interface {
	Claim(ctx context.Context, want hivelitequeue.Ref) (*hivelitequeue.Lease, error)
	Heartbeat(ctx context.Context, lease *hivelitequeue.Lease, note string) error
	Submit(ctx context.Context, lease *hivelitequeue.Lease, prURL, summary string) error
	Release(ctx context.Context, lease *hivelitequeue.Lease, reason string, noWorkNeeded bool) error
	Fail(ctx context.Context, lease *hivelitequeue.Lease, kind, reason string) error
}

// HiveLiteFunc returns the lease client for agent on repo, or nil when repo
// is not a hive-lite spoke. The client carries the agent's hive-lite
// registration token, so it is built server-side from the enrollment record.
type HiveLiteFunc func(agent Agent, repo string) LeaseClient

// leaseClient is the hive-lite client for agent on repo, or nil.
func (s *Service) leaseClient(agent Agent, repo string) LeaseClient {
	if s.opts.HiveLite == nil {
		return nil
	}
	return s.opts.HiveLite(agent, repo)
}

// hiveLiteOfferable narrows a spoke repository's issues to the ones
// hive-lite would lease (hivelitequeue.Offerable): an item outside its pool
// cannot be claimed there, because the lease is the only claim hive-lite's
// workers honour.
func hiveLiteOfferable(issues []Issue, now time.Time) map[Ref]bool {
	in := make([]hivelitequeue.Issue, 0, len(issues))
	for _, is := range issues {
		bodies := []string{is.Body}
		for _, c := range is.Comments {
			bodies = append(bodies, c.Body)
		}
		in = append(in, hivelitequeue.Issue{
			Repo: is.Repo, Number: is.Number, Title: is.Title, URL: is.URL,
			Labels: is.Labels, Assignees: is.Assignees, Bodies: bodies, UpdatedAt: is.UpdatedAt,
		})
	}
	ok := map[Ref]bool{}
	for _, t := range hivelitequeue.Offerable(in, now).Tasks {
		ok[Ref{Repo: t.Repo, Number: t.Number}] = true
	}
	return ok
}

// leaseGone reports whether err says hive-lite no longer holds the lease,
// so there is nothing left on its side to give back.
func leaseGone(err error) bool {
	var lost *hivelitequeue.ErrLeaseLost
	return errors.As(err, &lost)
}
